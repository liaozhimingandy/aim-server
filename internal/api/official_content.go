package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"aim/aim-server/pkg/common/idgen"
	"aim/aim-server/pkg/common/servererrs"
	oa "aim/aim-server/pkg/officialaccount"

	pbofficial "github.com/aim-im/aim-protocol/official"
	"github.com/aim-im/aim-tools/apiresp"
	"github.com/aim-im/aim-tools/log"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

// 本文件覆盖 P2：官方动态/文章、广播任务与投递、用户端信息流、举报。

const officialPostColumns = `post_id, official_account_id, author_user_id, title, summary, body,
	content_type, media, visibility, status, publish_at, created_at, updated_at, moderation_status`

func scanPost(row pgx.Row) (*pbofficial.Post, error) {
	p := &pbofficial.Post{}
	var mediaRaw []byte
	var publishAt *time.Time
	var created, updated time.Time
	if err := row.Scan(&p.PostID, &p.OfficialAccountID, &p.AuthorUserID, &p.Title, &p.Summary, &p.Body,
		&p.ContentType, &mediaRaw, &p.Visibility, &p.Status, &publishAt, &created, &updated, &p.ModerationStatus); err != nil {
		return nil, err
	}
	_ = json.Unmarshal(mediaRaw, &p.Media)
	if p.Media == nil {
		p.Media = []pbofficial.MediaRef{}
	}
	if publishAt != nil {
		p.PublishAt = publishAt.UnixMilli()
	}
	p.CreatedAt = created.UnixMilli()
	p.UpdatedAt = updated.UnixMilli()
	return p, nil
}

func validContentType(in string) (string, error) {
	ct := strings.ToUpper(strings.TrimSpace(in))
	switch ct {
	case "TEXT", "IMAGE", "VIDEO", "ARTICLE", "ANNOUNCEMENT", "ACTIVITY":
		return ct, nil
	case "":
		return "TEXT", nil
	}
	return "", errors.New("unsupported content_type")
}

func validVisibility(in string) string {
	v := strings.ToUpper(strings.TrimSpace(in))
	if v == "FOLLOWERS" {
		return v
	}
	return "PUBLIC"
}

// ---------- 内容 ----------

func (s *OfficialAccountApi) CreatePost(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.CreatePostReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg(err.Error()))
		return
	}
	ct, err := validContentType(req.ContentType)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg(err.Error()))
		return
	}
	if strings.TrimSpace(req.Title) == "" || len([]rune(req.Title)) > 200 {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("title is required (<=200 chars)"))
		return
	}
	if len([]rune(req.Body)) > 40000 {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("body is too long"))
		return
	}
	acc, role, err := s.requirePermission(c.Request.Context(), req.OfficialAccountID, uid, oa.PermPostWrite)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	if req.Publish {
		if err := oa.Authorize(oa.AccountStatus(acc.AccountStatus), role, true, acc.capabilitySet(), oa.PermPostPublish); err != nil {
			respondDomainErr(c, err)
			return
		}
	}
	if !s.checkRate(c, oa.ScopePostCreate, acc.ID+"|"+uid) {
		return
	}
	ctx := c.Request.Context()
	media, _ := json.Marshal(req.Media)
	postID := idgen.NewWithPrefix("p_")
	status := "DRAFT"
	moderation := oa.ModerationNone
	var publishAt *time.Time
	needReview := false
	if req.Publish {
		status, moderation, needReview = oa.PublishDecision(acc.RequireContentReview, oa.ModerationNone)
		if status == "PUBLISHED" {
			now := time.Now()
			publishAt = &now
		}
	}
	if _, err := s.db.Pool.Exec(ctx,
		`insert into im_official_account_post
		 (post_id, official_account_id, author_user_id, title, summary, body, content_type, media,
		  visibility, status, publish_at, moderation_status)
		 values ($1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9,$10,$11,$12)`,
		postID, acc.ID, uid, strings.TrimSpace(req.Title), strings.TrimSpace(req.Summary),
		req.Body, ct, string(media), validVisibility(req.Visibility), status, publishAt, moderation); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	if status == "PUBLISHED" {
		s.refreshPostCounter(ctx, acc.ID)
	}
	s.writeAudit(ctx, c, acc.ID, uid, role, "POST_CREATE", "post", postID,
		map[string]string{"status": status, "content_type": ct, "moderation": moderation})
	if needReview {
		// 内容已入库但未对外可见：明确告知客户端进入待审，不是发布成功。
		apiresp.GinSuccess(c, gin.H{"post_id": postID, "status": status, "moderation_status": moderation, "need_review": true})
		return
	}
	apiresp.GinSuccess(c, gin.H{"post_id": postID, "status": status, "moderation_status": moderation})
}

func (s *OfficialAccountApi) refreshPostCounter(ctx context.Context, accountID string) {
	_, _ = s.db.Pool.Exec(ctx,
		`update im_official_account a
		    set post_count = (select count(*) from im_official_account_post p
		                       where p.official_account_id = a.official_account_id
		                         and p.status = 'PUBLISHED'),
		        updated_at = now()
		  where a.official_account_id = $1`, accountID)
}

// loadPostForMember 校验「帖子属于该账号」并且调用者是成员，防 IDOR。
func (s *OfficialAccountApi) loadPostForMember(c *gin.Context, postID, userID string, perm oa.Permission) (*pbofficial.Post, *officialAccountRow, oa.Role, error) {
	post, err := scanPost(s.db.Pool.QueryRow(c.Request.Context(),
		`select `+officialPostColumns+` from im_official_account_post where post_id=$1`, postID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, "", oa.ErrInvalidAccount()
		}
		return nil, nil, "", err
	}
	acc, role, err := s.requirePermission(c.Request.Context(), post.OfficialAccountID, userID, perm)
	if err != nil {
		return nil, nil, "", err
	}
	return post, acc, role, nil
}

func (s *OfficialAccountApi) UpdatePost(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.UpdatePostReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.PostID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("post_id is required"))
		return
	}
	post, acc, role, err := s.loadPostForMember(c, req.PostID, uid, oa.PermPostWrite)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	if post.Status == "PUBLISHED" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("withdraw the post before editing"))
		return
	}
	ct := post.ContentType
	if strings.TrimSpace(req.ContentType) != "" {
		parsed, err := validContentType(req.ContentType)
		if err != nil {
			apiresp.GinError(c, servererrs.ErrArgs.WrapMsg(err.Error()))
			return
		}
		ct = parsed
	}
	media := post.Media
	if req.Media != nil {
		media = req.Media
	}
	mediaRaw, _ := json.Marshal(media)
	if _, err := s.db.Pool.Exec(c.Request.Context(),
		`update im_official_account_post
		    set title=$2, summary=$3, body=$4, content_type=$5, media=$6::jsonb, visibility=$7, updated_at=now()
		  where post_id=$1`,
		post.PostID, strings.TrimSpace(req.Title), strings.TrimSpace(req.Summary), req.Body, ct,
		string(mediaRaw), validVisibility(req.Visibility)); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	s.writeAudit(c.Request.Context(), c, acc.ID, uid, role, "POST_UPDATE", "post", post.PostID, nil)
	apiresp.GinSuccess(c, gin.H{"updated": true})
}

func (s *OfficialAccountApi) PublishPost(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.PostActionReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.PostID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("post_id is required"))
		return
	}
	post, acc, role, err := s.loadPostForMember(c, req.PostID, uid, oa.PermPostPublish)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	if post.Status == "PUBLISHED" {
		apiresp.GinSuccess(c, gin.H{"status": "PUBLISHED", "idempotent": true})
		return
	}
	if post.Status == "DELETED" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("post is deleted"))
		return
	}
	if !s.checkRate(c, oa.ScopePostPublish, acc.ID+"|"+uid) {
		return
	}
	// 审核闸门：需要预审的账号在未通过审核前，发布只会进入待审，不会对外可见。
	newStatus, moderation, needReview := oa.PublishDecision(acc.RequireContentReview, post.ModerationStatus)
	if needReview {
		if _, err := s.db.Pool.Exec(c.Request.Context(),
			`update im_official_account_post
			    set status='DRAFT', moderation_status='PENDING', moderation_note='', updated_at=now()
			  where post_id=$1`, post.PostID); err != nil {
			apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
			return
		}
		s.writeAudit(c.Request.Context(), c, acc.ID, uid, role, "POST_SUBMIT_REVIEW", "post", post.PostID, nil)
		apiresp.GinSuccess(c, gin.H{"status": "DRAFT", "moderation_status": moderation, "need_review": true})
		return
	}
	if _, err := s.db.Pool.Exec(c.Request.Context(),
		`update im_official_account_post
		    set status='PUBLISHED', publish_at=now(), moderation_status=$2, updated_at=now()
		  where post_id=$1`, post.PostID, moderation); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	s.refreshPostCounter(c.Request.Context(), acc.ID)
	s.writeAudit(c.Request.Context(), c, acc.ID, uid, role, "POST_PUBLISH", "post", post.PostID, nil)
	apiresp.GinSuccess(c, gin.H{"status": newStatus, "moderation_status": moderation})
}

// SchedulePost 创建或修改定时发布。调度状态持久化在内容行上（SCHEDULED + publish_at），
// 由 cron 任务按 publish_at 收敛，因此服务重启不会丢任务，也不依赖任何进程内 Timer。
// 校验：成员具备 post.publish → 内容未发布/未删除 → 时间在未来 → 需要预审的账号必须先过审。
func (s *OfficialAccountApi) SchedulePost(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.SchedulePostReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.PostID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("post_id is required"))
		return
	}
	if req.PublishAt <= 0 {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("publish_at is required (ms timestamp)"))
		return
	}
	at := time.UnixMilli(req.PublishAt)
	if !at.After(time.Now().Add(5 * time.Second)) {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("publish_at must be in the future"))
		return
	}
	post, acc, role, err := s.loadPostForMember(c, req.PostID, uid, oa.PermPostPublish)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	switch post.Status {
	case "PUBLISHED", "DELETED":
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("post is already published or deleted"))
		return
	}
	if !s.checkRate(c, oa.ScopePostPublish, acc.ID+"|"+uid) {
		return
	}
	// 需要预审的账号只能「排期已过审的内容」，避免绕过审核闸门。
	if acc.RequireContentReview && post.ModerationStatus != oa.ModerationApproved {
		apiresp.GinError(c, servererrs.ErrOfficialModeration.WrapMsg("content must be approved before scheduling"))
		return
	}
	if _, err := s.db.Pool.Exec(c.Request.Context(),
		`update im_official_account_post
		    set status='SCHEDULED', publish_at=$2, updated_at=now()
		  where post_id=$1`, post.PostID, at); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	s.writeAudit(c.Request.Context(), c, acc.ID, uid, role, "POST_SCHEDULE", "post", post.PostID,
		map[string]string{"publish_at": at.UTC().Format(time.RFC3339)})
	apiresp.GinSuccess(c, gin.H{"status": "SCHEDULED", "publish_at": at.UnixMilli()})
}

// CancelScheduledPost 取消定时发布，内容回到草稿（可继续修改或重新排期）。
func (s *OfficialAccountApi) CancelScheduledPost(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.PostActionReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.PostID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("post_id is required"))
		return
	}
	post, acc, role, err := s.loadPostForMember(c, req.PostID, uid, oa.PermPostPublish)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	if post.Status != "SCHEDULED" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("post is not scheduled"))
		return
	}
	if _, err := s.db.Pool.Exec(c.Request.Context(),
		`update im_official_account_post set status='DRAFT', publish_at=null, updated_at=now()
		  where post_id=$1`, post.PostID); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	s.writeAudit(c.Request.Context(), c, acc.ID, uid, role, "POST_CANCEL_SCHEDULE", "post", post.PostID, nil)
	apiresp.GinSuccess(c, gin.H{"status": "DRAFT"})
}

func (s *OfficialAccountApi) WithdrawPost(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.PostActionReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.PostID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("post_id is required"))
		return
	}
	post, acc, role, err := s.loadPostForMember(c, req.PostID, uid, oa.PermPostPublish)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	if _, err := s.db.Pool.Exec(c.Request.Context(),
		`update im_official_account_post set status='WITHDRAWN', updated_at=now() where post_id=$1`,
		post.PostID); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	s.refreshPostCounter(c.Request.Context(), acc.ID)
	s.writeAudit(c.Request.Context(), c, acc.ID, uid, role, "POST_WITHDRAW", "post", post.PostID, nil)
	apiresp.GinSuccess(c, gin.H{"status": "WITHDRAWN"})
}

func (s *OfficialAccountApi) DeletePost(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.PostActionReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.PostID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("post_id is required"))
		return
	}
	post, acc, role, err := s.loadPostForMember(c, req.PostID, uid, oa.PermPostWrite)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	if _, err := s.db.Pool.Exec(c.Request.Context(),
		`update im_official_account_post set status='DELETED', updated_at=now() where post_id=$1`,
		post.PostID); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	s.refreshPostCounter(c.Request.Context(), acc.ID)
	s.writeAudit(c.Request.Context(), c, acc.ID, uid, role, "POST_DELETE", "post", post.PostID, nil)
	apiresp.GinSuccess(c, gin.H{"status": "DELETED"})
}

func (s *OfficialAccountApi) ListPosts(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.ListPostsReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.OfficialAccountID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("official_account_id is required"))
		return
	}
	ctx := c.Request.Context()
	acc, _, err := scanOfficialAccount(s.db.Pool.QueryRow(ctx,
		`select `+officialAccountColumns+` from im_official_account a where a.official_account_id=$1`,
		req.OfficialAccountID), false)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrRecordNotFound.WrapMsg("official account not found"))
		return
	}
	role, active, _ := s.memberOf(ctx, acc.ID, uid)
	isMember := role != "" && active
	includeDrafts := req.IncludeDrafts && isMember && oa.RoleHas(role, oa.PermPostWrite)
	page, size := oa.NormalizePagination(req.Page, req.PageSize)

	where := []string{"official_account_id = $1"}
	args := []any{acc.ID}
	if includeDrafts {
		where = append(where, "status in ('DRAFT','PUBLISHED','WITHDRAWN','SCHEDULED')")
	} else {
		if acc.AccountStatus != string(oa.StatusActive) {
			apiresp.GinError(c, servererrs.ErrNoPermission.WrapMsg("official account is not active"))
			return
		}
		where = append(where, "status = 'PUBLISHED'", "(publish_at is null or publish_at <= now())")
	}
	whereSQL := strings.Join(where, " and ")
	var total int64
	_ = s.db.Pool.QueryRow(ctx, `select count(*) from im_official_account_post where `+whereSQL, args...).Scan(&total)
	args = append(args, size, (page-1)*size)
	rows, err := s.db.Pool.Query(ctx,
		`select `+officialPostColumns+` from im_official_account_post where `+whereSQL+`
		  order by coalesce(publish_at, created_at) desc limit $`+fmt.Sprint(len(args)-1)+` offset $`+fmt.Sprint(len(args)), args...)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer rows.Close()
	out := []pbofficial.Post{}
	for rows.Next() {
		p, err := scanPost(rows)
		if err != nil {
			apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
			return
		}
		sum := acc.summary()
		p.Account = &sum
		out = append(out, *p)
	}
	apiresp.GinSuccess(c, pbofficial.ListPostsResp{Total: total, Posts: out, Page: page, PageSize: size})
}

func (s *OfficialAccountApi) PostDetail(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.GetPostReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.PostID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("post_id is required"))
		return
	}
	ctx := c.Request.Context()
	post, err := scanPost(s.db.Pool.QueryRow(ctx,
		`select `+officialPostColumns+` from im_official_account_post where post_id=$1`, req.PostID))
	if err != nil {
		apiresp.GinError(c, servererrs.ErrRecordNotFound.WrapMsg("post not found"))
		return
	}
	acc, _, err := scanOfficialAccount(s.db.Pool.QueryRow(ctx,
		`select `+officialAccountColumns+` from im_official_account a where a.official_account_id=$1`,
		post.OfficialAccountID), false)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrRecordNotFound.WrapMsg("official account not found"))
		return
	}
	role, active, _ := s.memberOf(ctx, acc.ID, uid)
	isMember := role != "" && active
	if !isMember {
		if acc.AccountStatus != string(oa.StatusActive) || post.Status != "PUBLISHED" {
			apiresp.GinError(c, servererrs.ErrRecordNotFound.WrapMsg("post not found"))
			return
		}
		if post.Visibility == "FOLLOWERS" {
			var followed bool
			_ = s.db.Pool.QueryRow(ctx,
				`select exists(select 1 from im_official_account_follower where official_account_id=$1 and user_id=$2)`,
				acc.ID, uid).Scan(&followed)
			if !followed {
				apiresp.GinError(c, servererrs.ErrNoPermission.WrapMsg("follow the account to read this post"))
				return
			}
		}
	}
	sum := acc.summary()
	post.Account = &sum
	apiresp.GinSuccess(c, post)
}

// Feed 是用户端「官方账号动态」信息流：只聚合已关注且已发布的动态。
func (s *OfficialAccountApi) Feed(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.ListFollowedReq
	_ = c.ShouldBindJSON(&req)
	page, size := oa.NormalizePagination(req.Page, req.PageSize)
	ctx := c.Request.Context()
	rows, err := s.db.Pool.Query(ctx,
		`select p.post_id, p.official_account_id, p.author_user_id, p.title, p.summary, p.body,
		        p.content_type, p.media, p.visibility, p.status, p.publish_at, p.created_at, p.updated_at,
		        a.username, a.name, a.avatar_url, a.description, a.category, a.verification_status,
		        a.account_status, a.follower_count, a.post_count, a.recommended, a.im_user_id
		   from im_official_account_post p
		   join im_official_account a on a.official_account_id = p.official_account_id
		   join im_official_account_follower f on f.official_account_id = a.official_account_id
		  where f.user_id = $1
		    and p.status = 'PUBLISHED'
		    and a.account_status = 'ACTIVE'
		    and (p.publish_at is null or p.publish_at <= now())
		    and (p.visibility = 'PUBLIC' or true)
		  order by coalesce(p.publish_at, p.created_at) desc
		  limit $2 offset $3`, uid, size, (page-1)*size)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer rows.Close()
	out := []pbofficial.Post{}
	for rows.Next() {
		p := pbofficial.Post{}
		var mediaRaw []byte
		var publishAt *time.Time
		var created, updated time.Time
		sum := pbofficial.AccountSummary{}
		if err := rows.Scan(&p.PostID, &p.OfficialAccountID, &p.AuthorUserID, &p.Title, &p.Summary, &p.Body,
			&p.ContentType, &mediaRaw, &p.Visibility, &p.Status, &publishAt, &created, &updated,
			&sum.Username, &sum.Name, &sum.AvatarURL, &sum.Description, &sum.Category,
			&sum.VerificationStatus, &sum.AccountStatus, &sum.FollowerCount, &sum.PostCount,
			&sum.Recommended, &sum.IMUserID); err != nil {
			apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
			return
		}
		_ = json.Unmarshal(mediaRaw, &p.Media)
		if p.Media == nil {
			p.Media = []pbofficial.MediaRef{}
		}
		if publishAt != nil {
			p.PublishAt = publishAt.UnixMilli()
		}
		p.CreatedAt = created.UnixMilli()
		p.UpdatedAt = updated.UnixMilli()
		sum.OfficialAccountID = p.OfficialAccountID
		sum.Followed = true
		p.Account = &sum
		out = append(out, p)
	}
	apiresp.GinSuccess(c, pbofficial.ListPostsResp{Posts: out, Page: page, PageSize: size})
}

// ---------- 举报 ----------

func (s *OfficialAccountApi) ReportPost(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.ReportReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.PostID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("post_id is required"))
		return
	}
	if strings.TrimSpace(req.Reason) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("reason is required"))
		return
	}
	ctx := c.Request.Context()
	var accountID string
	if err := s.db.Pool.QueryRow(ctx,
		`select official_account_id from im_official_account_post where post_id=$1 and status='PUBLISHED'`,
		req.PostID).Scan(&accountID); err != nil {
		apiresp.GinError(c, servererrs.ErrRecordNotFound.WrapMsg("post not found"))
		return
	}
	if _, err := s.db.Pool.Exec(ctx,
		`insert into im_official_account_report
		 (report_id, official_account_id, post_id, reporter_user_id, reason, detail)
		 values ($1,$2,$3,$4,$5,$6)
		 on conflict (reporter_user_id, post_id) do nothing`,
		idgen.New(), accountID, req.PostID, uid, strings.TrimSpace(req.Reason), strings.TrimSpace(req.Detail)); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	apiresp.GinSuccess(c, gin.H{"reported": true})
}

// ---------- 广播 ----------

func (s *OfficialAccountApi) CreateBroadcast(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.CreateBroadcastReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.PostID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("post_id is required"))
		return
	}
	post, acc, role, err := s.loadPostForMember(c, req.PostID, uid, oa.PermBroadcastWrite)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	if post.Status != "PUBLISHED" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("only published posts can be broadcast"))
		return
	}
	if !s.checkRate(c, oa.ScopeBroadcastNew, acc.ID+"|"+uid) {
		return
	}
	ctx := c.Request.Context()
	broadcastID := idgen.NewWithPrefix("bc_")
	filter, _ := json.Marshal(map[string]string{"notify_key": oa.BroadcastNotifyKey(post.ContentType)})
	if _, err := s.db.Pool.Exec(ctx,
		`insert into im_official_account_broadcast
		 (broadcast_id, official_account_id, post_id, created_by, audience_filter, status)
		 values ($1,$2,$3,$4,$5::jsonb,'DRAFT')`,
		broadcastID, acc.ID, post.PostID, uid, string(filter)); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	s.writeAudit(ctx, c, acc.ID, uid, role, "BROADCAST_CREATE", "broadcast", broadcastID, nil)
	apiresp.GinSuccess(c, gin.H{"broadcast_id": broadcastID, "status": "DRAFT"})
}

// broadcastTargetSQL 是受众计算：关注关系 + 用户通知偏好 + 账号状态 + 可选推送渠道。
// 关键点：announcement 永远不被营销开关屏蔽（oa.ShouldNotify 的同一语义在 SQL 里表达）。
const broadcastTargetSQL = `
	from im_official_account_follower f
	join im_official_account a on a.official_account_id = f.official_account_id
	join im_user u on u.user_id = f.user_id
   where f.official_account_id = $1
     and a.account_status = 'ACTIVE'
     and ($2 = 'announcement'
          or coalesce((f.notify_policy ->> $2)::boolean, $2 = 'post'))`

func (s *OfficialAccountApi) PreviewBroadcast(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.BroadcastActionReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.BroadcastID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("broadcast_id is required"))
		return
	}
	ctx := c.Request.Context()
	var accountID, postID, notifyKey string
	if err := s.db.Pool.QueryRow(ctx,
		`select official_account_id, post_id, coalesce(audience_filter->>'notify_key','post')
		   from im_official_account_broadcast where broadcast_id=$1`, req.BroadcastID).Scan(&accountID, &postID, &notifyKey); err != nil {
		apiresp.GinError(c, servererrs.ErrRecordNotFound.WrapMsg("broadcast not found"))
		return
	}
	if _, _, err := s.requirePermission(ctx, accountID, uid, oa.PermBroadcastWrite); err != nil {
		respondDomainErr(c, err)
		return
	}
	var total int64
	if err := s.db.Pool.QueryRow(ctx, `select count(*) `+broadcastTargetSQL, accountID, notifyKey).Scan(&total); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	// 样本只返回脱敏 ID（前 6 位），运营能核对量级但拿不到完整名单。
	rows, err := s.db.Pool.Query(ctx,
		`select left(f.user_id, 6) || '***' `+broadcastTargetSQL+` limit 10`, accountID, notifyKey)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer rows.Close()
	sample := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err == nil {
			sample = append(sample, s)
		}
	}
	apiresp.GinSuccess(c, pbofficial.PreviewBroadcastResp{TotalTargets: total, Sample: sample})
}

func (s *OfficialAccountApi) StartBroadcast(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.BroadcastActionReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.BroadcastID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("broadcast_id is required"))
		return
	}
	ctx := c.Request.Context()
	var accountID, status, notifyKey string
	if err := s.db.Pool.QueryRow(ctx,
		`select official_account_id, status, coalesce(audience_filter->>'notify_key','post')
		   from im_official_account_broadcast where broadcast_id=$1`, req.BroadcastID).Scan(&accountID, &status, &notifyKey); err != nil {
		apiresp.GinError(c, servererrs.ErrRecordNotFound.WrapMsg("broadcast not found"))
		return
	}
	_, role, err := s.requirePermission(ctx, accountID, uid, oa.PermBroadcastSend)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	if !s.checkRate(c, oa.ScopeBroadcastSend, accountID+"|"+uid) {
		return
	}
	if status == oa.BroadcastDone || status == oa.BroadcastCanceled {
		// 幂等：重复点击只回读当前结果，不重复投递（投递表主键 + 状态机双重兜底）。
		res, derr := oa.DrainBroadcast(ctx, s.db, req.BroadcastID, oa.DrainOptions{
			Notifier: s.notifier, Limiter: s.limiter, RateLimits: s.rateLimits,
		})
		if derr != nil {
			respondDomainErr(c, derr)
			return
		}
		apiresp.GinSuccess(c, gin.H{
			"status": res.Status, "idempotent": true, "delivered": res.Delivered,
			"failed": res.Failed, "skipped": res.Skipped, "notify_key": notifyKey,
		})
		return
	}
	// 1) 明确「待投递」：只落投递台账，绝不向关注者写普通 IM 消息。
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx,
		`update im_official_account_broadcast
		    set status='RUNNING', started_at=now(), last_error=''
		  where broadcast_id=$1 and status in ('DRAFT','RUNNING','FAILED')`,
		req.BroadcastID); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	if err := tx.Commit(ctx); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	queued, err := oa.StartBroadcastDeliveries(ctx, s.db, req.BroadcastID, accountID, notifyKey)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	if _, err := s.db.Pool.Exec(ctx,
		`update im_official_account_broadcast set total_targets=$2 where broadcast_id=$1`,
		req.BroadcastID, queued); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	// 2) 立即尝试收敛一次（有推送通道时会真的推送）。没有通道时保持 PENDING，由 cron 继续。
	res, derr := oa.DrainBroadcast(ctx, s.db, req.BroadcastID, oa.DrainOptions{
		Notifier: s.notifier, Limiter: s.limiter, RateLimits: s.rateLimits,
	})
	if derr != nil {
		// 台账已落库，这里不把请求判为失败：交给 cron 重试，并把错误写进审计。
		log.ZWarn(ctx, "official broadcast inline dispatch failed", derr, "broadcast", req.BroadcastID)
	}
	s.writeAudit(ctx, c, accountID, uid, role, "BROADCAST_START", "broadcast", req.BroadcastID,
		map[string]string{"queued": fmt.Sprint(queued), "delivered": fmt.Sprint(res.Delivered), "status": res.Status})
	apiresp.GinSuccess(c, gin.H{
		"status": res.Status, "queued": queued, "delivered": res.Delivered,
		"failed": res.Failed, "skipped": res.Skipped, "notify_key": notifyKey,
		"push_enabled": s.notifier != nil,
	})
}

func (s *OfficialAccountApi) CancelBroadcast(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.BroadcastActionReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.BroadcastID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("broadcast_id is required"))
		return
	}
	ctx := c.Request.Context()
	var accountID string
	if err := s.db.Pool.QueryRow(ctx,
		`select official_account_id from im_official_account_broadcast where broadcast_id=$1`,
		req.BroadcastID).Scan(&accountID); err != nil {
		apiresp.GinError(c, servererrs.ErrRecordNotFound.WrapMsg("broadcast not found"))
		return
	}
	_, role, err := s.requirePermission(ctx, accountID, uid, oa.PermBroadcastWrite)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	tag, err := s.db.Pool.Exec(ctx,
		`update im_official_account_broadcast set status='CANCELED', finished_at=now()
		  where broadcast_id=$1 and status in ('DRAFT','RUNNING')`, req.BroadcastID)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	if tag.RowsAffected() == 0 {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("broadcast cannot be canceled in its current state"))
		return
	}
	// 取消后剩余待投递必须立刻作废，避免 cron 继续推送。
	if _, err := s.db.Pool.Exec(ctx,
		`update im_official_account_broadcast_delivery
		    set status='SKIPPED', last_error='broadcast_canceled'
		  where broadcast_id=$1 and status='PENDING'`, req.BroadcastID); err != nil {
		log.ZWarn(ctx, "official broadcast cancel: skip pending deliveries failed", err)
	}
	s.writeAudit(ctx, c, accountID, uid, role, "BROADCAST_CANCEL", "broadcast", req.BroadcastID, nil)
	apiresp.GinSuccess(c, gin.H{"status": "CANCELED"})
}

func (s *OfficialAccountApi) ListBroadcasts(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.GetAccountReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.OfficialAccountID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("official_account_id is required"))
		return
	}
	if _, _, err := s.requirePermission(c.Request.Context(), req.OfficialAccountID, uid, oa.PermAccountRead); err != nil {
		respondDomainErr(c, err)
		return
	}
	rows, err := s.db.Pool.Query(c.Request.Context(),
		`select broadcast_id, official_account_id, post_id, status, total_targets, delivered_count,
		        failed_count, skipped_count, last_error, created_at, started_at, finished_at
		   from im_official_account_broadcast where official_account_id=$1
		  order by created_at desc limit 100`, req.OfficialAccountID)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer rows.Close()
	out := []pbofficial.Broadcast{}
	for rows.Next() {
		var b pbofficial.Broadcast
		var created time.Time
		var started, finished *time.Time
		if err := rows.Scan(&b.BroadcastID, &b.OfficialAccountID, &b.PostID, &b.Status, &b.TotalTargets,
			&b.DeliveredCount, &b.FailedCount, &b.SkippedCount, &b.LastError, &created, &started, &finished); err != nil {
			apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
			return
		}
		b.CreatedAt = created.UnixMilli()
		if started != nil {
			b.StartedAt = started.UnixMilli()
		}
		if finished != nil {
			b.FinishedAt = finished.UnixMilli()
		}
		out = append(out, b)
	}
	apiresp.GinSuccess(c, pbofficial.ListBroadcastsResp{Broadcasts: out})
}

