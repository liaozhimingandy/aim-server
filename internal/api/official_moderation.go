package api

// 本文件是 P2 验收补齐的「平台人工审核」闭环：
//   - 待审队列：/official/admin/posts
//   - 审核动作：/official/admin/post/review（APPROVE / REJECT / TAKEDOWN）
//   - 举报联动：/admin/report/handle 的 TAKEDOWN 分支会直接下架内容
//
// 定位：人工审核，不伪造自动审核能力。所有动作都写审计（官方账号 + 实际操作人）。

import (
	"strings"

	"aim/aim-server/pkg/common/servererrs"
	oa "aim/aim-server/pkg/officialaccount"

	pbofficial "github.com/aim-im/aim-protocol/official"
	"github.com/aim-im/aim-tools/apiresp"
	"github.com/aim-im/aim-tools/mcontext"
	"github.com/gin-gonic/gin"
)

// AdminListPosts 返回待审/已驳回的内容队列（平台管理员）。
func (s *OfficialAccountApi) AdminListPosts(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	if err := s.requirePlatformAdmin(c); err != nil {
		return
	}
	req := pbofficial.ListModerationPostsReq{}
	_ = c.ShouldBindJSON(&req)
	status := strings.ToUpper(strings.TrimSpace(req.ModerationStatus))
	if status == "" {
		status = oa.ModerationPending
	}
	switch status {
	case oa.ModerationPending, oa.ModerationApproved, oa.ModerationRejected, oa.ModerationNone:
	default:
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("invalid moderation_status"))
		return
	}
	page, size := oa.NormalizePagination(req.Page, req.PageSize)
	offset := (page - 1) * size
	ctx := c.Request.Context()

	var total int64
	if err := s.db.Pool.QueryRow(ctx,
		`select count(*) from im_official_account_post where moderation_status=$1`, status).Scan(&total); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	rows, err := s.db.Pool.Query(ctx,
		`select `+officialPostColumns+` from im_official_account_post
		  where moderation_status=$1 order by created_at asc limit $2 offset $3`, status, size, offset)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer rows.Close()
	posts := []pbofficial.Post{}
	for rows.Next() {
		p, perr := scanPost(rows)
		if perr != nil {
			apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(perr.Error()))
			return
		}
		posts = append(posts, *p)
	}
	apiresp.GinSuccess(c, gin.H{"total": total, "posts": posts, "page": page, "page_size": size})
}

// AdminReviewPost 平台审核内容：APPROVE / REJECT / TAKEDOWN。
func (s *OfficialAccountApi) AdminReviewPost(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	if err := s.requirePlatformAdmin(c); err != nil {
		return
	}
	adminID := mcontext.GetOpUserID(c)
	var req pbofficial.ModerationReviewReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.PostID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("post_id is required"))
		return
	}
	action := strings.ToUpper(strings.TrimSpace(req.Action))
	if !oa.ValidModerationAction(action) {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("action must be APPROVE, REJECT or TAKEDOWN"))
		return
	}
	ctx := c.Request.Context()
	var accountID, postStatus string
	if err := s.db.Pool.QueryRow(ctx,
		`select official_account_id, status from im_official_account_post where post_id=$1`,
		req.PostID).Scan(&accountID, &postStatus); err != nil {
		apiresp.GinError(c, servererrs.ErrRecordNotFound.WrapMsg("post not found"))
		return
	}

	var (
		newStatus     = postStatus
		moderation    string
		auditAction   string
	)
	switch action {
	case "APPROVE":
		moderation = oa.ModerationApproved
		auditAction = "ADMIN_POST_APPROVE"
		if postStatus == "DRAFT" {
			newStatus = "PUBLISHED"
		}
	case "REJECT":
		moderation = oa.ModerationRejected
		auditAction = "ADMIN_POST_REJECT"
		// 驳回后内容回到草稿，运营可见原因、可修改后重新提交。
		newStatus = "DRAFT"
	case "TAKEDOWN":
		moderation = oa.ModerationRejected
		auditAction = "ADMIN_POST_TAKEDOWN"
		newStatus = "WITHDRAWN"
	}

	if _, err := s.db.Pool.Exec(ctx,
		`update im_official_account_post
		    set status=$2, moderation_status=$3, moderation_note=$4, moderated_by=$5, moderated_at=now(),
		        updated_at=now(),
		        publish_at = case when $2 = 'PUBLISHED' and publish_at is null then now() else publish_at end
		  where post_id=$1`,
		req.PostID, newStatus, moderation, strings.TrimSpace(req.Note), adminID); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	s.refreshPostCounter(ctx, accountID)
	s.writeAudit(ctx, c, accountID, adminID, "", auditAction, "post", req.PostID,
		map[string]string{"note": req.Note, "status": newStatus, "moderation": moderation})
	apiresp.GinSuccess(c, gin.H{"status": newStatus, "moderation_status": moderation})
}

// adminTakedownPost 供举报处理复用：下架被举报内容（不改变已存在的审核动作语义）。
func (s *OfficialAccountApi) adminTakedownPost(c *gin.Context, postID, adminID, note string) error {
	ctx := c.Request.Context()
	var accountID string
	if err := s.db.Pool.QueryRow(ctx,
		`update im_official_account_post
		    set status='WITHDRAWN', moderation_status='REJECTED', moderation_note=$2,
		        moderated_by=$3, moderated_at=now(), updated_at=now()
		  where post_id=$1
		  returning official_account_id`, postID, note, adminID).Scan(&accountID); err != nil {
		return err
	}
	s.refreshPostCounter(ctx, accountID)
	s.writeAudit(ctx, c, accountID, adminID, "", "ADMIN_POST_TAKEDOWN", "post", postID,
		map[string]string{"note": note, "via": "report"})
	return nil
}