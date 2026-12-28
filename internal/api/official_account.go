package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"aim/aim-server/internal/officialpush"
	"aim/aim-server/internal/push/offlinepush"
	cacheredis "aim/aim-server/pkg/common/storage/cache/redis"

	"aim/aim-server/pkg/common/idgen"
	"aim/aim-server/pkg/common/servererrs"
	"aim/aim-server/pkg/common/storage/database/pg"
	"aim/aim-server/pkg/msgprocessor"
	oa "aim/aim-server/pkg/officialaccount"

	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-protocol/conversation"
	"github.com/aim-im/aim-protocol/msg"
	pbofficial "github.com/aim-im/aim-protocol/official"
	"github.com/aim-im/aim-protocol/sdkws"
	"github.com/aim-im/aim-tools/apiresp"
	"github.com/aim-im/aim-tools/db/redisutil"
	"github.com/aim-im/aim-tools/discovery"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/utils/jsonutil"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

// OfficialAccountApi 是官方账号平台（Official Accounts）的 HTTP 入口。
//
// 职责边界：
//   - 官方账号身份、认证、成员、关注、内容、广播全部由本 API 维护；
//   - 私聊不新造消息体系：服务端以官方账号的「消息传输身份」调用既有 msg.SendMsg，
//     持久化 / seq / 未读 / 离线同步 / Push 全部沿用现有链路；
//   - 判权统一走 pkg/officialaccount.Authorize（角色 + 能力 + 账号状态），
//     任何角色/能力字段都不从请求体采信。
type OfficialAccountApi struct {
	db         *pg.DB
	msgClient  msg.MsgClient
	convClient conversation.ConversationClient
	imAdminIDs []string
	// limiter 是官方账号平台的频率限制（Redis 固定窗口）。为 nil 时不做限制。
	limiter oa.Limiter
	// rateLimits 支持环境变量覆盖，代码里只保留默认值。
	rateLimits oa.RateLimits
	// notifier 是广播提醒的推送通道（复用 AIM 离线推送）。为 nil 时投递保持 PENDING，
	// 由 cron 任务在配置可用后继续收敛。
	notifier oa.Notifier
}

const officialAccountColumns = `a.official_account_id, a.username, a.name, a.avatar_url, a.description,
	a.category, a.verification_status, a.account_status, a.owner_type, a.owner_id, a.owner_name,
	a.im_user_id, a.capabilities, a.follower_count, a.post_count, a.recommended,
	a.verified_at, a.verification_expires_at, a.created_at, a.require_content_review`

type officialAccountRow struct {
	ID                 string
	Username           string
	Name               string
	AvatarURL          string
	Description        string
	Category           string
	VerificationStatus string
	AccountStatus      string
	OwnerType          string
	OwnerID            string
	OwnerName          string
	IMUserID           string
	Capabilities       map[string]bool
	FollowerCount      int64
	PostCount          int64
	Recommended        bool
	VerifiedAt         *time.Time
	VerifyExpiresAt    *time.Time
	CreatedAt          time.Time
	// RequireContentReview 由平台管理员按账号设置，开启后发布必须先过人工审核。
	RequireContentReview bool
}

func NewOfficialAccountApi(ctx context.Context, cfg *Config, client discovery.SvcDiscoveryRegistry) *OfficialAccountApi {
	api := &OfficialAccountApi{rateLimits: oa.RateLimitsFromEnv()}
	if cfg != nil {
		api.imAdminIDs = cfg.Share.IMAdminUserID
		db, err := pg.OpenShared(ctx, cfg.Postgres)
		if err != nil {
			log.ZWarn(ctx, "official account api: postgres unavailable", err)
		} else {
			api.db = db
		}
		// 限流与推送都依赖 Redis（限流计数 / 厂商 token 缓存）；不可用时各自降级。
		rdb, rerr := redisutil.NewRedisClient(ctx, cfg.Redis.Build())
		if rerr != nil {
			log.ZWarn(ctx, "official account api: redis unavailable", rerr)
		} else {
			api.limiter = oa.NewRedisLimiter(rdb)
		}
		switch {
		case rerr != nil:
			log.ZWarn(ctx, "official account api: offline push skipped (no redis)", rerr)
		default:
			if pusher, err := offlinepush.NewOfflinePusher(&cfg.Push, cacheredis.NewThirdCache(rdb), cfg.FcmConfigPath); err != nil {
				log.ZWarn(ctx, "official account api: offline push unavailable", err)
			} else {
				api.notifier = officialpush.New(pusher)
			}
		}
		if client != nil {
			if conn, err := client.GetConn(ctx, cfg.Share.RpcRegisterName.Msg); err == nil {
				api.msgClient = msg.NewMsgClient(conn)
			} else {
				log.ZWarn(ctx, "official account api: msg rpc unavailable", err)
			}
			if conn, err := client.GetConn(ctx, cfg.Share.RpcRegisterName.Conversation); err == nil {
				api.convClient = conversation.NewConversationClient(conn)
			} else {
				log.ZWarn(ctx, "official account api: conversation rpc unavailable", err)
			}
		}
	}
	return api
}

func (s *OfficialAccountApi) ready(c *gin.Context) bool {
	if s == nil || s.db == nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg("official account storage unavailable"))
		return false
	}
	return true
}

// respondDomainErr 把领域错误映射成统一错误码，避免每个 handler 重复翻译。
func respondDomainErr(c *gin.Context, err error) {
	if de, ok := oa.AsError(err); ok {
		switch de.Code {
		case oa.CodeInvalidArgument, oa.CodeRoleUnknown, oa.CodeIllegalTransit:
			apiresp.GinError(c, servererrs.ErrOfficialInvalidArgument.WrapMsg(de.Msg))
		case oa.CodeRateLimited:
			apiresp.GinError(c, servererrs.ErrOfficialRateLimited.WrapMsg(de.Msg))
		default:
			apiresp.GinError(c, servererrs.ErrNoPermission.WrapMsg(de.Msg))
		}
		return
	}
	apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
}

// checkRate 是 handler 内的统一限流入口；limit 为空时不做限制。
func (s *OfficialAccountApi) checkRate(c *gin.Context, scope, subject string) bool {
	if s.limiter == nil || subject == "" {
		return true
	}
	if err := oa.CheckRate(c.Request.Context(), s.limiter, s.rateLimits, scope, subject); err != nil {
		respondDomainErr(c, err)
		return false
	}
	return true
}

func scanOfficialAccount(row pgx.Row, withFollowed bool) (*officialAccountRow, bool, error) {
	acc := &officialAccountRow{}
	var capsRaw []byte
	var followed bool
	dest := []any{&acc.ID, &acc.Username, &acc.Name, &acc.AvatarURL, &acc.Description,
		&acc.Category, &acc.VerificationStatus, &acc.AccountStatus, &acc.OwnerType, &acc.OwnerID,
		&acc.OwnerName, &acc.IMUserID, &capsRaw, &acc.FollowerCount, &acc.PostCount,
		&acc.Recommended, &acc.VerifiedAt, &acc.VerifyExpiresAt, &acc.CreatedAt, &acc.RequireContentReview}
	if withFollowed {
		dest = append(dest, &followed)
	}
	if err := row.Scan(dest...); err != nil {
		return nil, false, err
	}
	acc.Capabilities = map[string]bool{}
	if len(capsRaw) > 0 {
		_ = json.Unmarshal(capsRaw, &acc.Capabilities)
	}
	return acc, followed, nil
}

func (acc *officialAccountRow) summary() pbofficial.AccountSummary {
	return pbofficial.AccountSummary{
		OfficialAccountID:  acc.ID,
		Username:           acc.Username,
		Name:               acc.Name,
		AvatarURL:          acc.AvatarURL,
		Description:        acc.Description,
		Category:           acc.Category,
		VerificationStatus: acc.VerificationStatus,
		AccountStatus:      acc.AccountStatus,
		FollowerCount:      acc.FollowerCount,
		PostCount:          acc.PostCount,
		Recommended:        acc.Recommended,
		IMUserID:           acc.IMUserID,
	}
}

func (acc *officialAccountRow) capabilitySet() oa.Capabilities {
	return oa.NormalizeCapabilities(acc.Capabilities)
}

// memberOf 返回当前用户在该账号内的角色与成员是否有效。
// 非成员返回 ("", false, nil)，交由调用方决定是拒绝还是按普通用户处理。
func (s *OfficialAccountApi) memberOf(ctx context.Context, accountID, userID string) (oa.Role, bool, error) {
	var role string
	var status string
	err := s.db.Pool.QueryRow(ctx,
		`select role, status from im_official_account_member where official_account_id=$1 and user_id=$2`,
		accountID, userID).Scan(&role, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return oa.Role(role), status == "ACTIVE", nil
}

// requirePermission 是运营类接口的统一守卫：加载账号 → 校验身份 → Authorize。
func (s *OfficialAccountApi) requirePermission(ctx context.Context, accountID, userID string, perm oa.Permission) (*officialAccountRow, oa.Role, error) {
	acc, _, err := scanOfficialAccount(s.db.Pool.QueryRow(ctx,
		`select `+officialAccountColumns+` from im_official_account a where a.official_account_id=$1`, accountID), false)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, "", oa.ErrInvalidAccount()
		}
		return nil, "", err
	}
	role, active, err := s.memberOf(ctx, accountID, userID)
	if err != nil {
		return nil, "", err
	}
	if role == "" {
		return nil, "", oa.ErrNotMember()
	}
	if err := oa.Authorize(oa.AccountStatus(acc.AccountStatus), role, active, acc.capabilitySet(), perm); err != nil {
		return nil, "", err
	}
	return acc, role, nil
}

// writeAudit 追加一条审计日志。审计是「官方账号 + 实际操作人」双主体记录，
// 只记录账号 ID 会丢失离职/多人协作场景下的责任归属，因此 actor 必填。
func (s *OfficialAccountApi) writeAudit(ctx context.Context, c *gin.Context, accountID, actorID string, role oa.Role,
	action, targetType, targetID string, detail map[string]string) {
	if s.db == nil {
		return
	}
	if detail == nil {
		detail = map[string]string{}
	}
	raw, _ := json.Marshal(detail)
	source := ""
	ip := ""
	ua := ""
	if c != nil {
		source = c.GetHeader("X-AIM-Source")
		if source == "" {
			source = "api"
		}
		ip = c.ClientIP()
		ua = c.GetHeader("User-Agent")
	}
	_, err := s.db.Pool.Exec(ctx,
		`insert into im_official_account_audit_log
		 (log_id, official_account_id, actor_user_id, actor_role, action, target_type, target_id, detail, source, ip, user_agent)
		 values ($1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9,$10,$11)`,
		idgen.New(), accountID, actorID, string(role), action, targetType, targetID, string(raw), source, ip, ua)
	if err != nil {
		log.ZWarn(ctx, "official account audit write failed", err, "action", action, "account", accountID)
	}
}

// ---------- 发现 / 搜索 / 详情 ----------

func (s *OfficialAccountApi) ListAccounts(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.ListAccountsReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg(err.Error()))
		return
	}
	if cat := strings.TrimSpace(req.Category); cat != "" {
		if _, err := oa.ValidateCategory(cat); err != nil {
			respondDomainErr(c, err)
			return
		}
	}
	page, size := oa.NormalizePagination(req.Page, req.PageSize)

	// 过滤条件按「起始占位符下标」渲染：count 查询从 $1 开始，列表查询把 $1 留给
	// 关注态的 exists 子查询、过滤条件从 $2 开始。这样两条 SQL 都不会带未使用的参数
	// （PostgreSQL 会因此报 "could not determine data type of parameter"）。
	buildWhere := func(start int) (string, []any) {
		parts := []string{"a.account_status = 'ACTIVE'"}
		args := make([]any, 0, 4)
		ph := func(v any) string {
			args = append(args, v)
			return fmt.Sprintf("$%d", start+len(args)-1)
		}
		if kw := strings.TrimSpace(req.Keyword); kw != "" {
			like := ph("%" + strings.ToLower(kw) + "%")
			parts = append(parts, fmt.Sprintf(
				"(lower(a.name) like %s or lower(a.username) like %s or lower(a.description) like %s)",
				like, like, like))
		}
		if cat := strings.TrimSpace(req.Category); cat != "" {
			parts = append(parts, "a.category = "+ph(strings.ToUpper(cat)))
		}
		if req.VerifiedOnly {
			parts = append(parts, "a.verification_status = 'VERIFIED'")
		}
		if req.Recommended {
			parts = append(parts, "a.recommended = true")
		}
		return strings.Join(parts, " and "), args
	}

	countWhere, countArgs := buildWhere(1)
	var total int64
	if err := s.db.Pool.QueryRow(c.Request.Context(),
		`select count(*) from im_official_account a where `+countWhere, countArgs...).Scan(&total); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}

	listWhere, filterArgs := buildWhere(2)
	args := append([]any{uid}, filterArgs...)
	args = append(args, size, (page-1)*size)
	rows, err := s.db.Pool.Query(c.Request.Context(),
		`select `+officialAccountColumns+`,
		        exists(select 1 from im_official_account_follower f
		                where f.official_account_id = a.official_account_id and f.user_id = $1) as followed
		   from im_official_account a
		  where `+listWhere+`
		  order by a.recommended desc, a.sort_weight desc, a.follower_count desc, a.official_account_id
		  limit $`+fmt.Sprint(len(filterArgs)+2)+` offset $`+fmt.Sprint(len(filterArgs)+3), args...)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer rows.Close()
	out := make([]pbofficial.AccountSummary, 0, size)
	for rows.Next() {
		acc, followed, err := scanOfficialAccount(rows, true)
		if err != nil {
			apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
			return
		}
		sum := acc.summary()
		sum.Followed = followed
		out = append(out, sum)
	}
	apiresp.GinSuccess(c, pbofficial.ListAccountsResp{Total: total, Accounts: out, Page: page, PageSize: size})
}

func (s *OfficialAccountApi) AccountDetail(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.GetAccountReq
	_ = c.ShouldBindJSON(&req)
	cond := ""
	arg := ""
	switch {
	case strings.TrimSpace(req.OfficialAccountID) != "":
		cond, arg = "a.official_account_id = $2", strings.TrimSpace(req.OfficialAccountID)
	case strings.TrimSpace(req.Username) != "":
		cond, arg = "lower(a.username) = $2", strings.ToLower(strings.TrimSpace(req.Username))
	case strings.TrimSpace(req.IMUserID) != "":
		cond, arg = "a.im_user_id = $2", strings.TrimSpace(req.IMUserID)
	default:
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("official_account_id / username / im_user_id is required"))
		return
	}
	acc, followed, err := scanOfficialAccount(s.db.Pool.QueryRow(c.Request.Context(),
		`select `+officialAccountColumns+`,
		        exists(select 1 from im_official_account_follower f
		                where f.official_account_id = a.official_account_id and f.user_id = $1) as followed
		   from im_official_account a where `+cond, uid, arg), true)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			apiresp.GinError(c, servererrs.ErrRecordNotFound.WrapMsg("official account not found"))
			return
		}
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	detail := pbofficial.AccountDetail{
		AccountSummary: acc.summary(),
		OwnerType:      acc.OwnerType,
		OwnerName:      acc.OwnerName,
		Capabilities:   acc.Capabilities,
		CreatedAt:      acc.CreatedAt.UnixMilli(),
	}
	detail.Followed = followed
	if acc.VerifiedAt != nil {
		detail.VerifiedAt = acc.VerifiedAt.UnixMilli()
	}
	if acc.VerifyExpiresAt != nil {
		detail.VerificationExpiresAt = acc.VerifyExpiresAt.UnixMilli()
	}
	if role, active, err := s.memberOf(c.Request.Context(), acc.ID, uid); err == nil && role != "" && active {
		detail.MyRole = string(role)
		detail.MyPermissions = oa.PermissionsOf(role)
	}
	if followed {
		var policyRaw []byte
		if err := s.db.Pool.QueryRow(c.Request.Context(),
			`select notify_policy from im_official_account_follower where official_account_id=$1 and user_id=$2`,
			acc.ID, uid).Scan(&policyRaw); err == nil {
			policy := map[string]bool{}
			_ = json.Unmarshal(policyRaw, &policy)
			detail.NotifyPolicy = policy
		}
	}
	apiresp.GinSuccess(c, detail)
}

// ResolveIdentity 让客户端把聊天里的 sendID 解析回官方账号身份（用于气泡与会话头部标识）。
func (s *OfficialAccountApi) ResolveIdentity(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	var req pbofficial.GetAccountReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.IMUserID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("im_user_id is required"))
		return
	}
	acc, _, err := scanOfficialAccount(s.db.Pool.QueryRow(c.Request.Context(),
		`select `+officialAccountColumns+` from im_official_account a where a.im_user_id=$1`,
		strings.TrimSpace(req.IMUserID)), false)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			apiresp.GinError(c, servererrs.ErrRecordNotFound.WrapMsg("not an official account identity"))
			return
		}
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	apiresp.GinSuccess(c, acc.summary())
}

// ---------- 创建 / 更新 ----------

func (s *OfficialAccountApi) CreateAccount(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	if uid == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	var req pbofficial.CreateAccountReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg(err.Error()))
		return
	}
	username, err := oa.ValidateUsername(req.Username)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	cat, err := oa.ValidateCategory(req.Category)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || len([]rune(name)) > 64 {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("name is required (<=64 chars)"))
		return
	}
	ownerType := strings.ToUpper(strings.TrimSpace(req.OwnerType))
	if ownerType == "" {
		ownerType = "BUSINESS"
	}
	switch ownerType {
	case "PLATFORM":
		if err := s.requirePlatformAdmin(c); err != nil {
			return
		}
	case "BUSINESS", "ORGANIZATION", "BRAND":
		// 普通用户/企业代表都可以发起申请，认证另行审核。
	default:
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("owner_type must be PLATFORM/BUSINESS/ORGANIZATION/BRAND"))
		return
	}

	ctx := c.Request.Context()
	accountID := idgen.NewWithPrefix("oa_")
	// 消息传输身份：一个不可登录的 im_user（没有 account_id / 凭据），只承担消息链路。
	// 官方身份仍然以 official_account_id 为准，客户端展示由 /official 接口解析。
	imUserID := idgen.NewWithPrefix("u_")
	caps := oa.DefaultCapabilities(cat)
	capsRaw, _ := json.Marshal(caps)

	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`insert into im_user (user_id, nickname, face_url, ex, app_manager_level)
		 values ($1, $2, $3, $4, 0)`,
		imUserID, name, strings.TrimSpace(req.AvatarURL),
		`{"official_transport":`+strconvQuote(accountID)+`}`); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg("provision transport identity: "+err.Error()))
		return
	}
	if _, err := tx.Exec(ctx,
		`insert into im_official_account
		 (official_account_id, username, name, avatar_url, description, category, verification_status,
		  account_status, owner_type, owner_id, owner_name, im_user_id, capabilities, created_by)
		 values ($1,$2,$3,$4,$5,$6,'UNVERIFIED','ACTIVE',$7,$8,$9,$10,$11::jsonb,$12)`,
		accountID, username, name, strings.TrimSpace(req.AvatarURL), strings.TrimSpace(req.Description),
		string(cat), ownerType, strings.TrimSpace(req.OwnerID), strings.TrimSpace(req.OwnerName),
		imUserID, string(capsRaw), uid); err != nil {
		if strings.Contains(err.Error(), "uk_im_official_account_username") {
			apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("username already taken"))
			return
		}
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	if _, err := tx.Exec(ctx,
		`insert into im_official_account_member (official_account_id, user_id, role, status, invited_by)
		 values ($1,$2,'OWNER','ACTIVE',$2)`, accountID, uid); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	if err := tx.Commit(ctx); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	s.writeAudit(ctx, c, accountID, uid, oa.RoleOwner, "ACCOUNT_CREATE", "official_account", accountID,
		map[string]string{"username": username, "owner_type": ownerType})
	apiresp.GinSuccess(c, gin.H{"official_account_id": accountID, "username": username, "im_user_id": imUserID})
}

func (s *OfficialAccountApi) UpdateAccount(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.UpdateAccountReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg(err.Error()))
		return
	}
	acc, role, err := s.requirePermission(c.Request.Context(), req.OfficialAccountID, uid, oa.PermAccountUpdate)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = acc.Name
	}
	desc := req.Description
	avatar := req.AvatarURL
	cat := acc.Category
	if strings.TrimSpace(req.Category) != "" {
		parsed, err := oa.ValidateCategory(req.Category)
		if err != nil {
			respondDomainErr(c, err)
			return
		}
		cat = string(parsed)
	}
	if _, err := s.db.Pool.Exec(c.Request.Context(),
		`update im_official_account set name=$2, avatar_url=$3, description=$4, category=$5, updated_at=now()
		  where official_account_id=$1`, acc.ID, name, strings.TrimSpace(avatar), strings.TrimSpace(desc), cat); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	s.writeAudit(c.Request.Context(), c, acc.ID, uid, role, "ACCOUNT_UPDATE", "official_account", acc.ID, nil)
	apiresp.GinSuccess(c, gin.H{"updated": true})
}

// ---------- 关注 ----------

func (s *OfficialAccountApi) Follow(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	if uid == "" {
		apiresp.GinError(c, servererrs.ErrTokenInvalid.Wrap())
		return
	}
	var req pbofficial.FollowReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.OfficialAccountID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("official_account_id is required"))
		return
	}
	if !s.checkRate(c, oa.ScopeFollow, uid) {
		return
	}
	ctx := c.Request.Context()
	var status string
	if err := s.db.Pool.QueryRow(ctx,
		`select account_status from im_official_account where official_account_id=$1`,
		req.OfficialAccountID).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			apiresp.GinError(c, servererrs.ErrRecordNotFound.WrapMsg("official account not found"))
			return
		}
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	if status != string(oa.StatusActive) {
		apiresp.GinError(c, servererrs.ErrNoPermission.WrapMsg("official account is not active"))
		return
	}
	// 幂等：重复关注不报错、不重复计数。
	if _, err := s.db.Pool.Exec(ctx,
		`insert into im_official_account_follower (official_account_id, user_id, source)
		 values ($1,$2,'api') on conflict (official_account_id, user_id) do nothing`,
		req.OfficialAccountID, uid); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	count := s.refreshFollowerCount(ctx, req.OfficialAccountID)
	s.writeAudit(ctx, c, req.OfficialAccountID, uid, "", "FOLLOW", "official_account", req.OfficialAccountID, nil)
	apiresp.GinSuccess(c, pbofficial.FollowResp{Following: true, FollowerCount: count})
}

func (s *OfficialAccountApi) Unfollow(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.FollowReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.OfficialAccountID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("official_account_id is required"))
		return
	}
	if !s.checkRate(c, oa.ScopeFollow, uid) {
		return
	}
	ctx := c.Request.Context()
	tag, err := s.db.Pool.Exec(ctx,
		`delete from im_official_account_follower where official_account_id=$1 and user_id=$2`,
		req.OfficialAccountID, uid)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	// 取关即停：已排队但还没推出去的普通运营广播必须立刻放弃这条投递。
	// 否则用户看到「已取消关注」却仍然收到上一条广播的通知，属于明显的体验与合规问题。
	// 这里只掐 PENDING；已 DELIVERED 的历史记录保留，用于对账。
	var canceledDeliveries int64
	if tag.RowsAffected() > 0 {
		if dt, derr := s.db.Pool.Exec(ctx,
			`update im_official_account_broadcast_delivery d
			    set status='SKIPPED', last_error='unfollowed'
			  where d.official_account_id=$1 and d.user_id=$2 and d.status='PENDING'`,
			req.OfficialAccountID, uid); derr != nil {
			log.ZWarn(ctx, "official unfollow: skip pending deliveries failed", derr, "account", req.OfficialAccountID, "user", uid)
		} else {
			canceledDeliveries = dt.RowsAffected()
		}
	}
	count := s.refreshFollowerCount(ctx, req.OfficialAccountID)
	s.writeAudit(ctx, c, req.OfficialAccountID, uid, "", "UNFOLLOW", "official_account", req.OfficialAccountID, nil)
	if canceledDeliveries > 0 {
		log.ZInfo(ctx, "official unfollow: pending deliveries skipped", "account", req.OfficialAccountID,
			"user", uid, "skipped", canceledDeliveries)
	}
	apiresp.GinSuccess(c, pbofficial.FollowResp{Following: false, FollowerCount: count})
}

func (s *OfficialAccountApi) refreshFollowerCount(ctx context.Context, accountID string) int64 {
	var count int64
	_ = s.db.Pool.QueryRow(ctx,
		`update im_official_account a
		    set follower_count = (select count(*) from im_official_account_follower f
		                           where f.official_account_id = a.official_account_id),
		        updated_at = now()
		  where a.official_account_id = $1
		  returning a.follower_count`, accountID).Scan(&count)
	return count
}

func (s *OfficialAccountApi) UpdateNotifyPolicy(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.UpdateNotifyPolicyReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.OfficialAccountID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("official_account_id is required"))
		return
	}
	policy := oa.NormalizeNotifyPolicy(req.Policy)
	raw, _ := json.Marshal(policy)
	tag, err := s.db.Pool.Exec(c.Request.Context(),
		`update im_official_account_follower set notify_policy=$3::jsonb, updated_at=now()
		  where official_account_id=$1 and user_id=$2`, req.OfficialAccountID, uid, string(raw))
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	if tag.RowsAffected() == 0 {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("follow the account before setting notify policy"))
		return
	}
	apiresp.GinSuccess(c, gin.H{"policy": policy})
}

func (s *OfficialAccountApi) ListFollowed(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.ListFollowedReq
	_ = c.ShouldBindJSON(&req)
	page, size := oa.NormalizePagination(req.Page, req.PageSize)
	rows, err := s.db.Pool.Query(c.Request.Context(),
		`select `+officialAccountColumns+`
		   from im_official_account a
		   join im_official_account_follower f on f.official_account_id = a.official_account_id
		  where f.user_id = $1
		  order by f.followed_at desc
		  limit $2 offset $3`, uid, size, (page-1)*size)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer rows.Close()
	out := make([]pbofficial.AccountSummary, 0, size)
	for rows.Next() {
		acc, _, err := scanOfficialAccount(rows, false)
		if err != nil {
			apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
			return
		}
		sum := acc.summary()
		sum.Followed = true
		out = append(out, sum)
	}
	apiresp.GinSuccess(c, pinofficialList(out, page, size))
}

func pinofficialList(accounts []pbofficial.AccountSummary, page, size int) pbofficial.ListAccountsResp {
	return pbofficial.ListAccountsResp{Total: int64(len(accounts)), Accounts: accounts, Page: page, PageSize: size}
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// requirePlatformAdmin 只允许平台管理员执行。
func (s *OfficialAccountApi) requirePlatformAdmin(c *gin.Context) error {
	if err := checkPlatformAdmin(c, s.imAdminIDs); err != nil {
		apiresp.GinError(c, err)
		return err
	}
	return nil
}

// ---------- 私聊 ----------

func (s *OfficialAccountApi) OpenConversation(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.OpenConversationReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.OfficialAccountID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("official_account_id is required"))
		return
	}
	ctx := c.Request.Context()
	var imUserID, status string
	var capsRaw []byte
	if err := s.db.Pool.QueryRow(ctx,
		`select im_user_id, account_status, capabilities from im_official_account where official_account_id=$1`,
		req.OfficialAccountID).Scan(&imUserID, &status, &capsRaw); err != nil {
		apiresp.GinError(c, servererrs.ErrRecordNotFound.WrapMsg("official account not found"))
		return
	}
	if status != string(oa.StatusActive) || strings.TrimSpace(imUserID) == "" {
		apiresp.GinError(c, servererrs.ErrNoPermission.WrapMsg("official account cannot receive messages"))
		return
	}
	caps := map[string]bool{}
	_ = json.Unmarshal(capsRaw, &caps)
	if !caps[oa.CapDirectMessage] {
		apiresp.GinError(c, servererrs.ErrNoPermission.WrapMsg("direct message capability is disabled"))
		return
	}
	convID := msgprocessor.GetConversationIDBySessionType(constant.SingleChatType, imUserID, uid)
	if s.convClient != nil {
		if _, err := s.convClient.CreateSingleChatConversations(ctx, &conversation.CreateSingleChatConversationsReq{
			RecvID: uid, SendID: imUserID, ConversationID: convID, ConversationType: constant.SingleChatType,
		}); err != nil {
			log.ZWarn(ctx, "official account open conversation failed", err)
		}
	}
	apiresp.GinSuccess(c, pbofficial.OpenConversationResp{
		OfficialAccountID: req.OfficialAccountID, IMUserID: imUserID, ConversationID: convID,
	})
}

func (s *OfficialAccountApi) SendOfficialMessage(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.SendOfficialMessageReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg(err.Error()))
		return
	}
	text := strings.TrimSpace(req.Text)
	if text == "" || len([]rune(text)) > 4000 {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("text is required (<=4000 chars)"))
		return
	}
	if strings.TrimSpace(req.ToUserID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("to_user_id is required"))
		return
	}
	acc, role, err := s.requirePermission(c.Request.Context(), req.OfficialAccountID, uid, oa.PermMessageReply)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	// 限流维度用「账号 + 操作人」，避免单个运营成员刷爆一个官方账号的对外发言。
	if !s.checkRate(c, oa.ScopeOfficialMsg, acc.ID+"|"+uid) {
		return
	}
	if strings.TrimSpace(acc.IMUserID) == "" {
		apiresp.GinError(c, servererrs.ErrNoPermission.WrapMsg("official account has no transport identity"))
		return
	}
	ctx := c.Request.Context()
	// 防滥用：官方账号只能联系关注者或已有会话的用户，避免变成群发私信工具。
	var allowed bool
	_ = s.db.Pool.QueryRow(ctx,
		`select exists(select 1 from im_official_account_follower where official_account_id=$1 and user_id=$2)`,
		acc.ID, req.ToUserID).Scan(&allowed)
	if !allowed {
		convID := msgprocessor.GetConversationIDBySessionType(constant.SingleChatType, acc.IMUserID, req.ToUserID)
		_ = s.db.Pool.QueryRow(ctx,
			`select exists(select 1 from im_conversation where conversation_id=$1)`, convID).Scan(&allowed)
	}
	if !allowed {
		apiresp.GinError(c, servererrs.ErrNoPermission.WrapMsg("user has not followed the account and has no conversation"))
		return
	}
	if s.msgClient == nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg("message service unavailable"))
		return
	}
	convID := msgprocessor.GetConversationIDBySessionType(constant.SingleChatType, acc.IMUserID, req.ToUserID)
	if s.convClient != nil {
		_, _ = s.convClient.CreateSingleChatConversations(ctx, &conversation.CreateSingleChatConversationsReq{
			RecvID: req.ToUserID, SendID: acc.IMUserID, ConversationID: convID, ConversationType: constant.SingleChatType,
		})
	}
	clientMsgID := idgen.New()
	ex, _ := json.Marshal(map[string]string{
		"official_account_id": acc.ID,
		"sender_type":         "OFFICIAL_ACCOUNT",
		"operator_user_id":    uid,
		"account_name":        acc.Name,
	})
	md := &sdkws.MsgData{
		SendID:         acc.IMUserID,
		RecvID:         req.ToUserID,
		ClientMsgID:    clientMsgID,
		SenderNickname: acc.Name,
		SenderFaceURL:  acc.AvatarURL,
		SessionType:    constant.SingleChatType,
		MsgFrom:        constant.SysMsgType, // 服务端代发，客户端无法伪造官方身份
		ContentType:    constant.Text,
		Content:        []byte(jsonutil.StructToJsonString(map[string]string{"content": text})),
		Ex:             string(ex),
		CreateTime:     time.Now().UnixMilli(),
		Options:        accountNotifyOptions(),
		OfflinePushInfo: &sdkws.OfflinePushInfo{
			Title: acc.Name,
			Desc:  text,
		},
	}
	if _, err := s.msgClient.SendMsg(ctx, &msg.SendMsgReq{MsgData: md}); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	s.writeAudit(ctx, c, acc.ID, uid, role, "MESSAGE_SEND", "user", req.ToUserID,
		map[string]string{"client_msg_id": clientMsgID})
	apiresp.GinSuccess(c, pbofficial.SendOfficialMessageResp{
		ClientMsgID: clientMsgID, ConversationID: convID, SentAt: time.Now().UnixMilli(),
	})
}