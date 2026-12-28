package officialaccount

// 本文件是官方账号平台的「服务端收尾」执行层：广播推送投递、定时发布、认证过期。
//
// 设计原则（与架构审计一致）：
//  1. 一切都落 PostgreSQL，不依赖内存 Timer：进程重启后由 cron 继续收敛。
//  2. 领取行使用 `for update skip locked`，多实例/并发重试安全。
//  3. 投递幂等靠「先领取（attempts+1）再推送再落状态」，同一行不会被并发推送两次。
//  4. 推送只是提醒：正文永远在 im_official_account_post，不进 Push 载荷。

import (
	"context"
	"errors"
	"strings"

	"aim/aim-server/pkg/common/idgen"
	"aim/aim-server/pkg/common/storage/database/pg"

	"github.com/jackc/pgx/v5"
)

// 投递状态（与 0036 的 check 约束一致）。
const (
	DeliveryPending   = "PENDING"
	DeliverySending   = "SENDING" // 已被某个 worker 领取、推送进行中
	DeliveryDelivered = "DELIVERED"
	DeliveryFailed    = "FAILED"
	DeliverySkipped   = "SKIPPED"
)

// dispatchLease 是在途租约：SENDING 行超过该时长仍未落状态，视为推送进程崩溃，可被重新领取。
const dispatchLease = "10 minutes"

// 广播状态。
const (
	BroadcastDraft    = "DRAFT"
	BroadcastRunning  = "RUNNING"
	BroadcastDone     = "DONE"
	BroadcastCanceled = "CANCELED"
	BroadcastFailed   = "FAILED"
)

// Notifier 是推送提醒的最小抽象。生产实现复用 AIM 既有 OfflinePusher。
// 返回 error 表示「这一批用户推送失败」，会被记为可重试失败。
type Notifier interface {
	NotifyUsers(ctx context.Context, userIDs []string, title, content string) error
}

// DrainOptions 控制一次投递收敛的行为。
type DrainOptions struct {
	Notifier    Notifier
	Limiter     Limiter
	RateLimits  RateLimits
	Batch       int // 单批领取条数，默认 200
	MaxAttempts int // 单条投递最大尝试次数，默认 3
}

func (o DrainOptions) batch() int {
	if o.Batch <= 0 {
		return 200
	}
	return o.Batch
}

func (o DrainOptions) maxAttempts() int {
	if o.MaxAttempts <= 0 {
		return 3
	}
	return o.MaxAttempts
}

// DispatchResult 是一次收敛的结果，便于 API/日志/测试断言。
type DispatchResult struct {
	BroadcastID string
	Status      string
	Delivered   int64
	Failed      int64
	Skipped     int64
	Pending     int64
}

// StartBroadcastDeliveries 把「当前受众」固化成待投递台账（不写任何 IM 消息）。
//
// 幂等：复合主键 + on conflict do nothing，重复启动不会新增行。
// 返回本次新增的待投递条数。
func StartBroadcastDeliveries(ctx context.Context, db *pg.DB, broadcastID, accountID, notifyKey string) (int64, error) {
	if notifyKey == "" {
		notifyKey = "post"
	}
	tag, err := db.Pool.Exec(ctx,
		`insert into im_official_account_broadcast_delivery (broadcast_id, official_account_id, user_id, status)
		 select $3, $1, f.user_id, 'PENDING'
		   from im_official_account_follower f
		  where f.official_account_id = $1
		    and coalesce((f.notify_policy ->> $2)::boolean, true) = true
		 on conflict (broadcast_id, user_id) do nothing`,
		accountID, notifyKey, broadcastID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// DrainBroadcast 推送某个广播的所有待投递记录，直到没有 PENDING 或达到上限。
//
// 安全阀：
//   - 账号不是 ACTIVE 或内容不是 PUBLISHED → 剩余待投递全部 SKIPPED，广播置 CANCELED；
//   - Notifier 为空 → 不做任何投递，保持 PENDING（避免「没配推送却标记已送达」）；
//   - 同一用户重复命中限流 → SKIPPED（rate_limited），不阻塞其他用户。
func DrainBroadcast(ctx context.Context, db *pg.DB, broadcastID string, opts DrainOptions) (DispatchResult, error) {
	res := DispatchResult{BroadcastID: broadcastID}
	var (
		accountID, bcStatus, postID string
		accStatus, accName          string
		postStatus, title, summary  string
		body                        string
	)
	err := db.Pool.QueryRow(ctx,
		`select b.official_account_id, b.status, b.post_id,
		        a.account_status, a.name,
		        p.status, p.title, p.summary, p.body
		   from im_official_account_broadcast b
		   join im_official_account a on a.official_account_id = b.official_account_id
		   join im_official_account_post p on p.post_id = b.post_id
		  where b.broadcast_id = $1`, broadcastID).
		Scan(&accountID, &bcStatus, &postID, &accStatus, &accName, &postStatus, &title, &summary, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return res, ErrInvalidBroadcast()
	}
	if err != nil {
		return res, err
	}
	res.Status = bcStatus

	// 终态：直接回读计数，不重复投递。
	if bcStatus == BroadcastDone || bcStatus == BroadcastCanceled {
		return readDispatchResult(ctx, db, res)
	}

	// 账号/内容失效：撤掉剩余待投递。
	if accStatus != "ACTIVE" || postStatus != "PUBLISHED" {
		reason := "account_inactive"
		if postStatus != "PUBLISHED" {
			reason = "post_not_published"
		}
		if err := cancelRemainingDeliveries(ctx, db, broadcastID, reason); err != nil {
			return res, err
		}
		return readDispatchResult(ctx, db, res)
	}

	if opts.Notifier == nil {
		// 没有可用通知通道：保持 PENDING，等 cron 配好推送后再收敛。
		return readDispatchResult(ctx, db, res)
	}

	pushTitle := strings.TrimSpace(accName)
	pushContent := pushPreview(title, summary, body)

	for {
		users, err := claimDeliveryBatch(ctx, db, broadcastID, opts.batch(), opts.maxAttempts())
		if err != nil {
			return res, err
		}
		if len(users) == 0 {
			break
		}
		toBePushed := users
		if opts.Limiter != nil {
			toBePushed = filterByNotifyBudget(ctx, opts, users)
			if len(toBePushed) < len(users) {
				skipped := diffUsers(users, toBePushed)
				if _, err := db.Pool.Exec(ctx,
					`update im_official_account_broadcast_delivery
					    set status='SKIPPED', last_error='rate_limited', updated_at=now()
					  where broadcast_id=$1 and user_id = any($2) and status='SENDING'`,
					broadcastID, skipped); err != nil {
					return res, err
				}
			}
		}
		if len(toBePushed) == 0 {
			continue
		}
		if err := opts.Notifier.NotifyUsers(ctx, toBePushed, pushTitle, pushContent); err != nil {
			if _, uerr := db.Pool.Exec(ctx,
				`update im_official_account_broadcast_delivery
				    set status = case when attempts >= $3 then 'FAILED' else 'PENDING' end,
				        last_error = $2, updated_at = now()
				  where broadcast_id=$1 and user_id = any($4) and status='SENDING'`,
				broadcastID, truncate(err.Error(), 300), opts.maxAttempts(), toBePushed); uerr != nil {
				return res, uerr
			}
			continue
		}
		if _, err := db.Pool.Exec(ctx,
			`update im_official_account_broadcast_delivery
			    set status='DELIVERED', delivered_at=now(), last_error='', updated_at=now()
			  where broadcast_id=$1 and user_id = any($2) and status='SENDING'`,
			broadcastID, toBePushed); err != nil {
			return res, err
		}
	}

	res, err = readDispatchResult(ctx, db, res)
	if err != nil {
		return res, err
	}
	// 没有待投递即收敛为终态：全部失败视为 FAILED，否则 DONE。
	if res.Pending == 0 && res.Status == BroadcastRunning {
		final := BroadcastDone
		if res.Delivered == 0 && res.Failed > 0 {
			final = BroadcastFailed
		}
		if _, err := db.Pool.Exec(ctx,
			`update im_official_account_broadcast
			    set status=$2, delivered_count=$3, failed_count=$4, skipped_count=$5, finished_at=now()
			  where broadcast_id=$1`, broadcastID, final, res.Delivered, res.Failed, res.Skipped); err != nil {
			return res, err
		}
		res.Status = final
	} else if res.Pending > 0 {
		if _, err := db.Pool.Exec(ctx,
			`update im_official_account_broadcast
			    set delivered_count=$2, failed_count=$3, skipped_count=$4
			  where broadcast_id=$1`, broadcastID, res.Delivered, res.Failed, res.Skipped); err != nil {
			return res, err
		}
	}
	return res, nil
}

// DrainPendingBroadcasts 供 cron 调用：批量收敛所有 RUNNING/DRAFT 且有 PENDING 的广播。
func DrainPendingBroadcasts(ctx context.Context, db *pg.DB, opts DrainOptions, limit int) ([]DispatchResult, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := db.Pool.Query(ctx,
		`select b.broadcast_id
		   from im_official_account_broadcast b
		  where b.status in ('RUNNING','DRAFT','FAILED')
		    and exists (select 1 from im_official_account_broadcast_delivery d
		                 where d.broadcast_id = b.broadcast_id
		                   and d.status in ('PENDING','SENDING'))
		  order by b.created_at
		  limit $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]string, 0, limit)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]DispatchResult, 0, len(ids))
	for _, id := range ids {
		res, err := DrainBroadcast(ctx, db, id, opts)
		if err != nil {
			return out, err
		}
		out = append(out, res)
	}
	return out, nil
}

// CancelAccountDeliveries 在账号被停用/认证撤销时，立刻掐掉未执行的投递。
// 返回被取消的待投递条数。
func CancelAccountDeliveries(ctx context.Context, db *pg.DB, accountID, reason string) (int64, error) {
	tag, err := db.Pool.Exec(ctx,
		`update im_official_account_broadcast_delivery d
		    set status='SKIPPED', last_error=$2
		   from im_official_account_broadcast b
		  where d.broadcast_id = b.broadcast_id
		    and d.official_account_id = $1
		    and d.status = 'PENDING'
		    and b.status in ('DRAFT','RUNNING','FAILED')`, accountID, truncate(reason, 300))
	if err != nil {
		return 0, err
	}
	skipped := tag.RowsAffected()
	// skipped_count 按台账重算，而不是 +1：一条广播可能取消掉 N 条投递，
	// 原实现 `skipped_count = skipped_count + 1` 会把运营看到的数字记错。
	if _, err := db.Pool.Exec(ctx,
		`update im_official_account_broadcast b
		    set status='CANCELED', finished_at=now(), last_error=$2,
		        skipped_count = (select count(*) from im_official_account_broadcast_delivery d
		                          where d.broadcast_id = b.broadcast_id and d.status = 'SKIPPED')
		  where b.official_account_id = $1
		    and b.status in ('DRAFT','RUNNING','FAILED')
		    and not exists (select 1 from im_official_account_broadcast_delivery d
		                     where d.broadcast_id = b.broadcast_id
		                       and d.status in ('PENDING','SENDING'))`,
		accountID, truncate(reason, 300)); err != nil {
		return skipped, err
	}
	return skipped, nil
}

// PublishScheduledPosts 把到点的 SCHEDULED 内容转为 PUBLISHED。
//
// 多重校验（不信任创建时的判断）：
//   - 账号 ACTIVE；
//   - 账号仍有 post 能力；
//   - 若账号开启人工审核，必须 moderation_status = APPROVED。
func PublishScheduledPosts(ctx context.Context, db *pg.DB, limit int) (int64, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := db.Pool.Query(ctx,
		`with c as (
		    select p.post_id
		      from im_official_account_post p
		      join im_official_account a on a.official_account_id = p.official_account_id
		     where p.status = 'SCHEDULED'
		       and p.publish_at is not null
		       and p.publish_at <= now()
		       and a.account_status = 'ACTIVE'
		       and coalesce((a.capabilities ->> 'post')::boolean, false) = true
		       and (a.require_content_review = false or p.moderation_status = 'APPROVED')
		     order by p.publish_at
		     limit $1
		     for update of p skip locked
		 )
		 update im_official_account_post p
		    set status = 'PUBLISHED', updated_at = now()
		   from c
		  where p.post_id = c.post_id
		  returning p.post_id, p.official_account_id`, limit)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var (
		count    int64
		accounts = map[string]struct{}{}
	)
	for rows.Next() {
		var postID, accountID string
		if err := rows.Scan(&postID, &accountID); err != nil {
			return count, err
		}
		count++
		accounts[accountID] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return count, err
	}
	for accountID := range accounts {
		if err := refreshPublishedPostCount(ctx, db, accountID); err != nil {
			return count, err
		}
	}
	return count, nil
}

// ExpireVerifications 把到期的认证收敛为 EXPIRED，并写流水、收回广播能力、掐掉待投递。
func ExpireVerifications(ctx context.Context, db *pg.DB, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 100
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx,
		`with c as (
		    select official_account_id
		      from im_official_account
		     where verification_status = 'VERIFIED'
		       and verification_expires_at is not null
		       and verification_expires_at <= now()
		     order by verification_expires_at
		     limit $1
		     for update skip locked
		 )
		 update im_official_account a
		    set verification_status = 'EXPIRED',
		        capabilities = a.capabilities || '{"broadcast":false}'::jsonb,
		        updated_at = now()
		   from c
		  where a.official_account_id = c.official_account_id
		  returning a.official_account_id`, limit)
	if err != nil {
		return nil, err
	}
	expired := make([]string, 0, limit)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			expired = append(expired, id)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	for _, id := range expired {
		if _, err := tx.Exec(ctx,
			`insert into im_official_account_verification_record
			    (record_id, official_account_id, verification_id, action, from_status, to_status, operator_id, reason)
			 values ($1, $2, '', 'EXPIRE', 'VERIFIED', 'EXPIRED', 'system', 'verification expired')`,
			newID("vr_"), id); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	// 事务外再掐投递（投递表更新量大，不放在同一事务里）。
	for _, id := range expired {
		if _, err := CancelAccountDeliveries(ctx, db, id, "verification_expired"); err != nil {
			return expired, err
		}
	}
	return expired, nil
}

func claimDeliveryBatch(ctx context.Context, db *pg.DB, broadcastID string, batch, maxAttempts int) ([]string, error) {
	// 领取即置 SENDING：只有 PENDING（或租约超时的 SENDING）可被领走，
	// 这样两个并发 worker 不会拿到同一批用户，避免同一条广播通知被推送两次。
	rows, err := db.Pool.Query(ctx,
		`with c as (
		    select d.broadcast_id, d.user_id
		      from im_official_account_broadcast_delivery d
		     where d.broadcast_id = $1
		       and d.attempts < $3
		       and (d.status = 'PENDING'
		            or (d.status = 'SENDING' and d.updated_at < now() - $4::interval))
		     order by d.created_at
		     limit $2
		     for update skip locked
		 )
		 update im_official_account_broadcast_delivery d
		    set status = 'SENDING', attempts = d.attempts + 1, updated_at = now()
		   from c
		  where d.broadcast_id = c.broadcast_id and d.user_id = c.user_id
		  returning d.user_id`, broadcastID, batch, maxAttempts, dispatchLease)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	users := make([]string, 0, batch)
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err == nil {
			users = append(users, uid)
		}
	}
	return users, rows.Err()
}

// readDispatchResult 回读计数。SENDING 计入 Pending：在途行还没落终态，
// 不能因为「此刻没有 PENDING」就把广播提前判成 DONE。
func readDispatchResult(ctx context.Context, db *pg.DB, res DispatchResult) (DispatchResult, error) {
	var (
		delivered, failed, skipped, pending int64
	)
	if err := db.Pool.QueryRow(ctx,
		`select coalesce(sum(case when status='DELIVERED' then 1 else 0 end),0),
		        coalesce(sum(case when status='FAILED' then 1 else 0 end),0),
		        coalesce(sum(case when status='SKIPPED' then 1 else 0 end),0),
		        coalesce(sum(case when status in ('PENDING','SENDING') then 1 else 0 end),0)
		   from im_official_account_broadcast_delivery where broadcast_id=$1`,
		res.BroadcastID).Scan(&delivered, &failed, &skipped, &pending); err != nil {
		return res, err
	}
	res.Delivered, res.Failed, res.Skipped, res.Pending = delivered, failed, skipped, pending
	if err := db.Pool.QueryRow(ctx,
		`select status from im_official_account_broadcast where broadcast_id=$1`,
		res.BroadcastID).Scan(&res.Status); err != nil {
		return res, err
	}
	return res, nil
}

func cancelRemainingDeliveries(ctx context.Context, db *pg.DB, broadcastID, reason string) error {
	if _, err := db.Pool.Exec(ctx,
		`update im_official_account_broadcast_delivery
		    set status='SKIPPED', last_error=$2
		  where broadcast_id=$1 and status='PENDING'`, broadcastID, truncate(reason, 300)); err != nil {
		return err
	}
	_, err := db.Pool.Exec(ctx,
		`update im_official_account_broadcast
		    set status='CANCELED', finished_at=now(), last_error=$2,
		        skipped_count = (select count(*) from im_official_account_broadcast_delivery
		                          where broadcast_id=$1 and status='SKIPPED')
		  where broadcast_id=$1 and status in ('DRAFT','RUNNING','FAILED')`, broadcastID, truncate(reason, 300))
	return err
}

func refreshPublishedPostCount(ctx context.Context, db *pg.DB, accountID string) error {
	_, err := db.Pool.Exec(ctx,
		`update im_official_account a
		    set post_count = (select count(*) from im_official_account_post p
		                       where p.official_account_id = a.official_account_id and p.status = 'PUBLISHED'),
		        updated_at = now()
		  where a.official_account_id = $1`, accountID)
	return err
}

func filterByNotifyBudget(ctx context.Context, opts DrainOptions, users []string) []string {
	limits := opts.RateLimits.normalized()
	out := make([]string, 0, len(users))
	for _, uid := range users {
		ok, err := opts.Limiter.AllowN(ctx, ScopeNotify, uid, limits.NotifyPerUser.Limit, limits.NotifyPerUser.Window)
		if err != nil {
			// 限流器故障时不阻塞业务投递，按策略放行并保持原有投递语义。
			out = append(out, uid)
			continue
		}
		if ok {
			out = append(out, uid)
		}
	}
	return out
}

func diffUsers(all, keep []string) []string {
	set := make(map[string]struct{}, len(keep))
	for _, u := range keep {
		set[u] = struct{}{}
	}
	out := make([]string, 0, len(all)-len(keep))
	for _, u := range all {
		if _, ok := set[u]; !ok {
			out = append(out, u)
		}
	}
	return out
}

func pushPreview(title, summary, body string) string {
	for _, candidate := range []string{title, summary, body} {
		if v := strings.TrimSpace(candidate); v != "" {
			return truncate(v, 60)
		}
	}
	return "有新内容"
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// ErrInvalidBroadcast 表示广播不存在。
func ErrInvalidBroadcast() *Error {
	return newError(CodeInvalidArgument, "broadcast not found")
}

// newID 走统一的 ID 生成（UUIDv7 + 业务前缀），避免各表自定义 ID 形态。
func newID(prefix string) string {
	return idgen.NewWithPrefix(prefix)
}