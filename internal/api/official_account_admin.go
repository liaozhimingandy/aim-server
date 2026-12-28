package api

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"aim/aim-server/pkg/authverify"
	"aim/aim-server/pkg/common/idgen"
	"aim/aim-server/pkg/common/servererrs"
	oa "aim/aim-server/pkg/officialaccount"

	pbofficial "github.com/aim-im/aim-protocol/official"
	"github.com/aim-im/aim-tools/apiresp"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/mcontext"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

// 本文件覆盖：认证申请与审核、成员管理、审计日志、平台管理动作、举报处理。

// checkPlatformAdmin 复用既有管理员白名单（share.imAdminUserID）。
func checkPlatformAdmin(c *gin.Context, imAdminIDs []string) error {
	return authverify.CheckAdmin(c, imAdminIDs)
}

// ---------- 认证 ----------

func (s *OfficialAccountApi) ApplyVerification(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.ApplyVerificationReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg(err.Error()))
		return
	}
	if strings.TrimSpace(req.LegalName) == "" || strings.TrimSpace(req.ContactName) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("legal_name and contact_name are required"))
		return
	}
	acc, role, err := s.requirePermission(c.Request.Context(), req.OfficialAccountID, uid, oa.PermVerifySubmit)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	if err := oa.CheckTransitionVerify(oa.VerifyStatus(acc.VerificationStatus), oa.VerifyPending); err != nil {
		respondDomainErr(c, err)
		return
	}
	ctx := c.Request.Context()
	docs, _ := json.Marshal(req.Documents)
	verificationID := idgen.NewWithPrefix("v_")
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var attempt int
	_ = tx.QueryRow(ctx,
		`select count(*)+1 from im_official_account_verification where official_account_id=$1`, acc.ID).Scan(&attempt)
	if _, err := tx.Exec(ctx,
		`insert into im_official_account_verification
		 (verification_id, official_account_id, status, attempt_no, legal_name, contact_name,
		  contact_phone, contact_email, documents, submitted_by)
		 values ($1,$2,'PENDING',$3,$4,$5,$6,$7,$8::jsonb,$9)`,
		verificationID, acc.ID, attempt, strings.TrimSpace(req.LegalName), strings.TrimSpace(req.ContactName),
		strings.TrimSpace(req.ContactPhone), strings.TrimSpace(req.ContactEmail), string(docs), uid); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	if _, err := tx.Exec(ctx,
		`update im_official_account set verification_status='PENDING', updated_at=now()
		  where official_account_id=$1`, acc.ID); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	if _, err := tx.Exec(ctx,
		`insert into im_official_account_verification_record
		 (record_id, official_account_id, verification_id, action, from_status, to_status, operator_id, reason)
		 values ($1,$2,$3,'SUBMIT',$4,'PENDING',$5,$6)`,
		idgen.New(), acc.ID, verificationID, acc.VerificationStatus, uid, ""); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	if err := tx.Commit(ctx); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	s.writeAudit(ctx, c, acc.ID, uid, role, "VERIFICATION_SUBMIT", "verification", verificationID, nil)
	apiresp.GinSuccess(c, gin.H{"verification_id": verificationID, "status": "PENDING"})
}

func scanVerification(row pgx.Row) (*pbofficial.VerificationInfo, error) {
	info := &pbofficial.VerificationInfo{}
	var docs []byte
	var submittedAt time.Time
	var reviewedAt, validUntil *time.Time
	if err := row.Scan(&info.VerificationID, &info.OfficialAccountID, &info.Status, &info.AttemptNo,
		&info.LegalName, &info.ContactName, &info.ContactPhone, &info.ContactEmail, &docs,
		&info.Reason, &info.SubmittedBy, &submittedAt, &info.ReviewedBy, &reviewedAt, &validUntil); err != nil {
		return nil, err
	}
	info.SubmittedAt = submittedAt.UnixMilli()
	if reviewedAt != nil {
		info.ReviewedAt = reviewedAt.UnixMilli()
	}
	if validUntil != nil {
		info.ValidUntil = validUntil.UnixMilli()
	}
	_ = json.Unmarshal(docs, &info.Documents)
	if info.Documents == nil {
		info.Documents = []string{}
	}
	return info, nil
}

const verificationColumns = `verification_id, official_account_id, status, attempt_no, legal_name,
	contact_name, contact_phone, contact_email, documents, reason, submitted_by, submitted_at,
	reviewed_by, reviewed_at, valid_until`

func (s *OfficialAccountApi) VerificationInfo(c *gin.Context) {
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
	info, err := scanVerification(s.db.Pool.QueryRow(c.Request.Context(),
		`select `+verificationColumns+` from im_official_account_verification
		  where official_account_id=$1 order by submitted_at desc limit 1`, req.OfficialAccountID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			apiresp.GinSuccess(c, gin.H{"status": "UNVERIFIED"})
			return
		}
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	apiresp.GinSuccess(c, info)
}

func (s *OfficialAccountApi) VerificationHistory(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.VerificationHistoryReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.OfficialAccountID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("official_account_id is required"))
		return
	}
	if _, _, err := s.requirePermission(c.Request.Context(), req.OfficialAccountID, uid, oa.PermAccountRead); err != nil {
		respondDomainErr(c, err)
		return
	}
	rows, err := s.db.Pool.Query(c.Request.Context(),
		`select record_id, official_account_id, verification_id, action, from_status, to_status,
		        operator_id, reason, created_at
		   from im_official_account_verification_record
		  where official_account_id=$1 order by created_at desc limit 100`, req.OfficialAccountID)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer rows.Close()
	out := []pbofficial.VerificationRecord{}
	for rows.Next() {
		var r pbofficial.VerificationRecord
		var created time.Time
		if err := rows.Scan(&r.RecordID, &r.OfficialAccountID, &r.VerificationID, &r.Action,
			&r.FromStatus, &r.ToStatus, &r.OperatorID, &r.Reason, &created); err != nil {
			apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
			return
		}
		r.CreatedAt = created.UnixMilli()
		out = append(out, r)
	}
	apiresp.GinSuccess(c, pbofficial.VerificationHistoryResp{Records: out})
}

// ---------- 成员 ----------

func (s *OfficialAccountApi) ListMembers(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.GetAccountReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.OfficialAccountID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("official_account_id is required"))
		return
	}
	if _, _, err := s.requirePermission(c.Request.Context(), req.OfficialAccountID, uid, oa.PermMemberRead); err != nil {
		respondDomainErr(c, err)
		return
	}
	rows, err := s.db.Pool.Query(c.Request.Context(),
		`select m.user_id, coalesce(u.nickname,''), coalesce(u.face_url,''), m.role, m.status,
		        m.invited_by, m.created_at
		   from im_official_account_member m
		   left join im_user u on u.user_id = m.user_id
		  where m.official_account_id=$1
		  order by case m.role when 'OWNER' then 0 when 'ADMIN' then 1 when 'EDITOR' then 2
		                       when 'OPERATOR' then 3 else 4 end, m.created_at`, req.OfficialAccountID)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer rows.Close()
	out := []pbofficial.Member{}
	for rows.Next() {
		var m pbofficial.Member
		var created time.Time
		if err := rows.Scan(&m.UserID, &m.Nickname, &m.FaceURL, &m.Role, &m.Status, &m.InvitedBy, &created); err != nil {
			apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
			return
		}
		m.CreatedAt = created.UnixMilli()
		out = append(out, m)
	}
	apiresp.GinSuccess(c, pbofficial.ListMembersResp{Members: out})
}

func (s *OfficialAccountApi) AddMember(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.AddMemberReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg(err.Error()))
		return
	}
	role, err := oa.ValidateRole(req.Role)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	if role == oa.RoleOwner {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("use owner transfer to change the owner"))
		return
	}
	acc, actorRole, err := s.requirePermission(c.Request.Context(), req.OfficialAccountID, uid, oa.PermMemberManage)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	ctx := c.Request.Context()
	var exists bool
	if err := s.db.Pool.QueryRow(ctx, `select exists(select 1 from im_user where user_id=$1)`, req.UserID).Scan(&exists); err != nil || !exists {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("target user does not exist"))
		return
	}
	// 只有 Owner 可以任命 Admin：管理员不能自我复制权限。
	if role == oa.RoleAdmin && actorRole != oa.RoleOwner {
		apiresp.GinError(c, servererrs.ErrNoPermission.WrapMsg("only the owner can appoint admins"))
		return
	}
	if _, err := s.db.Pool.Exec(ctx,
		`insert into im_official_account_member (official_account_id, user_id, role, status, invited_by)
		 values ($1,$2,$3,'ACTIVE',$4)
		 on conflict (official_account_id, user_id) do update
		   set role = excluded.role, status='ACTIVE', invited_by=excluded.invited_by, updated_at=now()`,
		acc.ID, req.UserID, string(role), uid); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	s.writeAudit(ctx, c, acc.ID, uid, actorRole, "MEMBER_ADD", "user", req.UserID, map[string]string{"role": string(role)})
	apiresp.GinSuccess(c, gin.H{"added": true, "role": string(role)})
}

func (s *OfficialAccountApi) UpdateMember(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.UpdateMemberReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg(err.Error()))
		return
	}
	role, err := oa.ValidateRole(req.Role)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	if role == oa.RoleOwner {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("use owner transfer to change the owner"))
		return
	}
	acc, actorRole, err := s.requirePermission(c.Request.Context(), req.OfficialAccountID, uid, oa.PermMemberManage)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	ctx := c.Request.Context()
	var current string
	if err := s.db.Pool.QueryRow(ctx,
		`select role from im_official_account_member where official_account_id=$1 and user_id=$2`,
		acc.ID, req.UserID).Scan(&current); err != nil {
		apiresp.GinError(c, servererrs.ErrRecordNotFound.WrapMsg("member not found"))
		return
	}
	if current == string(oa.RoleOwner) {
		apiresp.GinError(c, servererrs.ErrNoPermission.WrapMsg("owner role cannot be changed here"))
		return
	}
	if (role == oa.RoleAdmin || oa.Role(current) == oa.RoleAdmin) && actorRole != oa.RoleOwner {
		apiresp.GinError(c, servererrs.ErrNoPermission.WrapMsg("only the owner can change admin roles"))
		return
	}
	if _, err := s.db.Pool.Exec(ctx,
		`update im_official_account_member set role=$3, updated_at=now()
		  where official_account_id=$1 and user_id=$2`, acc.ID, req.UserID, string(role)); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	s.writeAudit(ctx, c, acc.ID, uid, actorRole, "MEMBER_UPDATE", "user", req.UserID,
		map[string]string{"from": current, "to": string(role)})
	apiresp.GinSuccess(c, gin.H{"updated": true})
}

func (s *OfficialAccountApi) RemoveMember(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.RemoveMemberReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg(err.Error()))
		return
	}
	acc, actorRole, err := s.requirePermission(c.Request.Context(), req.OfficialAccountID, uid, oa.PermMemberManage)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	ctx := c.Request.Context()
	var current string
	if err := s.db.Pool.QueryRow(ctx,
		`select role from im_official_account_member where official_account_id=$1 and user_id=$2`,
		acc.ID, req.UserID).Scan(&current); err != nil {
		apiresp.GinError(c, servererrs.ErrRecordNotFound.WrapMsg("member not found"))
		return
	}
	if current == string(oa.RoleOwner) {
		apiresp.GinError(c, servererrs.ErrNoPermission.WrapMsg("owner must be transferred before removal"))
		return
	}
	if oa.Role(current) == oa.RoleAdmin && actorRole != oa.RoleOwner {
		apiresp.GinError(c, servererrs.ErrNoPermission.WrapMsg("only the owner can remove admins"))
		return
	}
	// 撤销而非删除：保留成员历史便于审计追溯；status=REVOKED 立即失去全部权限。
	if _, err := s.db.Pool.Exec(ctx,
		`update im_official_account_member set status='REVOKED', updated_at=now()
		  where official_account_id=$1 and user_id=$2`, acc.ID, req.UserID); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	s.writeAudit(ctx, c, acc.ID, uid, actorRole, "MEMBER_REVOKE", "user", req.UserID,
		map[string]string{"previous_role": current})
	apiresp.GinSuccess(c, gin.H{"removed": true})
}

func (s *OfficialAccountApi) TransferOwner(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.TransferOwnerReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.NewOwnerUserID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("new_owner_user_id is required"))
		return
	}
	acc, role, err := s.requirePermission(c.Request.Context(), req.OfficialAccountID, uid, oa.PermOwnerTransfer)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	if role != oa.RoleOwner {
		apiresp.GinError(c, servererrs.ErrNoPermission.WrapMsg("only the owner can transfer ownership"))
		return
	}
	ctx := c.Request.Context()
	var targetRole, targetStatus string
	if err := s.db.Pool.QueryRow(ctx,
		`select role, status from im_official_account_member where official_account_id=$1 and user_id=$2`,
		acc.ID, req.NewOwnerUserID).Scan(&targetRole, &targetStatus); err != nil {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("new owner must already be an active member"))
		return
	}
	if targetStatus != "ACTIVE" || targetRole == string(oa.RoleOwner) {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("new owner must be an active non-owner member"))
		return
	}
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx,
		`update im_official_account_member set role='ADMIN', updated_at=now()
		  where official_account_id=$1 and user_id=$2`, acc.ID, uid); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	if _, err := tx.Exec(ctx,
		`update im_official_account_member set role='OWNER', status='ACTIVE', updated_at=now()
		  where official_account_id=$1 and user_id=$2`, acc.ID, req.NewOwnerUserID); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	if err := tx.Commit(ctx); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	s.writeAudit(ctx, c, acc.ID, uid, role, "OWNER_TRANSFER", "user", req.NewOwnerUserID,
		map[string]string{"previous_owner": uid})
	apiresp.GinSuccess(c, gin.H{"transferred": true})
}

// ---------- 审计 ----------

func (s *OfficialAccountApi) ListAuditLogs(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	uid := userID(c)
	var req pbofficial.ListAuditLogsReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.OfficialAccountID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("official_account_id is required"))
		return
	}
	acc, role, err := s.requirePermission(c.Request.Context(), req.OfficialAccountID, uid, oa.PermAccountRead)
	if err != nil {
		respondDomainErr(c, err)
		return
	}
	if role != oa.RoleOwner && role != oa.RoleAdmin {
		apiresp.GinError(c, servererrs.ErrNoPermission.WrapMsg("only owner/admin can read audit logs"))
		return
	}
	page, size := oa.NormalizePagination(req.Page, req.PageSize)
	var total int64
	_ = s.db.Pool.QueryRow(c.Request.Context(),
		`select count(*) from im_official_account_audit_log where official_account_id=$1`, acc.ID).Scan(&total)
	rows, err := s.db.Pool.Query(c.Request.Context(),
		`select log_id, official_account_id, actor_user_id, actor_role, action, target_type, target_id,
		        detail, source, created_at
		   from im_official_account_audit_log
		  where official_account_id=$1
		  order by created_at desc limit $2 offset $3`, acc.ID, size, (page-1)*size)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer rows.Close()
	out := []pbofficial.AuditLog{}
	for rows.Next() {
		var l pbofficial.AuditLog
		var detail []byte
		var created time.Time
		if err := rows.Scan(&l.LogID, &l.OfficialAccountID, &l.ActorUserID, &l.ActorRole, &l.Action,
			&l.TargetType, &l.TargetID, &detail, &l.Source, &created); err != nil {
			apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
			return
		}
		l.CreatedAt = created.UnixMilli()
		l.Detail = map[string]string{}
		_ = json.Unmarshal(detail, &l.Detail)
		out = append(out, l)
	}
	apiresp.GinSuccess(c, pbofficial.ListAuditLogsResp{Total: total, Logs: out})
}

// ---------- 平台管理 ----------

func (s *OfficialAccountApi) AdminListVerifications(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	if err := s.requirePlatformAdmin(c); err != nil {
		return
	}
	rows, err := s.db.Pool.Query(c.Request.Context(),
		`select `+verificationColumns+` from im_official_account_verification
		  where status='PENDING' order by submitted_at asc limit 200`)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer rows.Close()
	out := []pbofficial.VerificationInfo{}
	for rows.Next() {
		info, err := scanVerification(rows)
		if err != nil {
			apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
			return
		}
		out = append(out, *info)
	}
	apiresp.GinSuccess(c, pbofficial.AdminListPendingResp{Verifications: out})
}

func (s *OfficialAccountApi) AdminReviewVerification(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	if err := s.requirePlatformAdmin(c); err != nil {
		return
	}
	adminID := mcontext.GetOpUserID(c)
	var req pbofficial.AdminReviewVerificationReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.VerificationID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("verification_id is required"))
		return
	}
	if !req.Approve && strings.TrimSpace(req.Reason) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("reason is required when rejecting"))
		return
	}
	ctx := c.Request.Context()
	info, err := scanVerification(s.db.Pool.QueryRow(ctx,
		`select `+verificationColumns+` from im_official_account_verification where verification_id=$1`,
		req.VerificationID))
	if err != nil {
		apiresp.GinError(c, servererrs.ErrRecordNotFound.WrapMsg("verification not found"))
		return
	}
	target := oa.VerifyRejected
	action := "REJECT"
	if req.Approve {
		target = oa.VerifyVerified
		action = "APPROVE"
	}
	if err := oa.CheckTransitionVerify(oa.VerifyStatus(info.Status), target); err != nil {
		respondDomainErr(c, err)
		return
	}
	var validUntil *time.Time
	if req.Approve && req.ValidDays > 0 {
		t := time.Now().AddDate(0, 0, req.ValidDays)
		validUntil = &t
	}
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx,
		`update im_official_account_verification
		    set status=$2, reviewed_by=$3, reviewed_at=now(), reason=$4, valid_until=$5
		  where verification_id=$1`, info.VerificationID, string(target), adminID, req.Reason, validUntil); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	if _, err := tx.Exec(ctx,
		`update im_official_account
		    set verification_status=$2,
		        verified_at=case when $2='VERIFIED' then now() else verified_at end,
		        verification_expires_at=$3,
		        updated_at=now()
		  where official_account_id=$1`, info.OfficialAccountID, string(target), validUntil); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	if _, err := tx.Exec(ctx,
		`insert into im_official_account_verification_record
		 (record_id, official_account_id, verification_id, action, from_status, to_status, operator_id, reason)
		 values ($1,$2,$3,$4,$5,$6,$7,$8)`,
		idgen.New(), info.OfficialAccountID, info.VerificationID, action, info.Status, string(target), adminID, req.Reason); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	if err := tx.Commit(ctx); err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	s.writeAudit(ctx, c, info.OfficialAccountID, adminID, "", "VERIFICATION_"+action, "verification",
		info.VerificationID, map[string]string{"reason": req.Reason})
	apiresp.GinSuccess(c, gin.H{"status": string(target)})
}

func (s *OfficialAccountApi) AdminAccountAction(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	if err := s.requirePlatformAdmin(c); err != nil {
		return
	}
	adminID := mcontext.GetOpUserID(c)
	var req pbofficial.AdminAccountActionReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.OfficialAccountID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("official_account_id is required"))
		return
	}
	ctx := c.Request.Context()
	action := strings.ToUpper(strings.TrimSpace(req.Action))
	var err error
	switch action {
	case "DISABLE":
		_, err = s.db.Pool.Exec(ctx, `update im_official_account set account_status='DISABLED', updated_at=now() where official_account_id=$1`, req.OfficialAccountID)
	case "ENABLE":
		_, err = s.db.Pool.Exec(ctx, `update im_official_account set account_status='ACTIVE', updated_at=now() where official_account_id=$1`, req.OfficialAccountID)
	case "RECOMMEND":
		_, err = s.db.Pool.Exec(ctx, `update im_official_account set recommended=true, updated_at=now() where official_account_id=$1`, req.OfficialAccountID)
	case "UNRECOMMEND":
		_, err = s.db.Pool.Exec(ctx, `update im_official_account set recommended=false, updated_at=now() where official_account_id=$1`, req.OfficialAccountID)
	case "SET_CAPABILITIES":
		caps := oa.NormalizeCapabilities(req.Capabilities)
		raw, _ := json.Marshal(caps)
		_, err = s.db.Pool.Exec(ctx, `update im_official_account set capabilities=$2::jsonb, updated_at=now() where official_account_id=$1`, req.OfficialAccountID, string(raw))
	case "SET_REVIEW_POLICY":
		// 人工预审开关：平台按账号开启，不按 category 硬编码。
		_, err = s.db.Pool.Exec(ctx,
			`update im_official_account set require_content_review=$2, updated_at=now() where official_account_id=$1`,
			req.OfficialAccountID, req.RequireContentReview)
	case "REVOKE_VERIFICATION":
		_, err = s.db.Pool.Exec(ctx,
			`update im_official_account set verification_status='REVOKED', updated_at=now() where official_account_id=$1`, req.OfficialAccountID)
		if err == nil {
			_, err = s.db.Pool.Exec(ctx,
				`insert into im_official_account_verification_record
				 (record_id, official_account_id, verification_id, action, from_status, to_status, operator_id, reason)
				 select $1,$2,verification_id,'REVOKE',status,'REVOKED',$3,$4
				   from im_official_account_verification where official_account_id=$2 order by submitted_at desc limit 1`,
				idgen.New(), req.OfficialAccountID, adminID, req.Reason)
		}
	default:
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("unsupported action"))
		return
	}
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	// 停用 / 撤销认证后，必须立刻掐掉该账号还没执行的广播投递，避免「已失权仍在触达用户」。
	if action == "DISABLE" || action == "REVOKE_VERIFICATION" {
		if skipped, cerr := oa.CancelAccountDeliveries(ctx, s.db, req.OfficialAccountID, "account_"+strings.ToLower(action)); cerr != nil {
			log.ZWarn(ctx, "official admin action: cancel pending deliveries failed", cerr)
		} else if skipped > 0 {
			log.ZInfo(ctx, "official admin action: pending deliveries canceled", "account", req.OfficialAccountID, "skipped", skipped)
		}
	}
	s.writeAudit(ctx, c, req.OfficialAccountID, adminID, "", "ADMIN_"+action, "official_account",
		req.OfficialAccountID, map[string]string{"reason": req.Reason})
	apiresp.GinSuccess(c, gin.H{"action": action, "done": true})
}

func (s *OfficialAccountApi) AdminListReports(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	if err := s.requirePlatformAdmin(c); err != nil {
		return
	}
	rows, err := s.db.Pool.Query(c.Request.Context(),
		`select report_id, official_account_id, post_id, reporter_user_id, reason, detail, status, created_at
		   from im_official_account_report where status='PENDING' order by created_at asc limit 200`)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	defer rows.Close()
	out := []pbofficial.ReportItem{}
	for rows.Next() {
		var r pbofficial.ReportItem
		var created time.Time
		if err := rows.Scan(&r.ReportID, &r.OfficialAccountID, &r.PostID, &r.ReporterUserID, &r.Reason,
			&r.Detail, &r.Status, &created); err != nil {
			apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
			return
		}
		r.CreatedAt = created.UnixMilli()
		out = append(out, r)
	}
	apiresp.GinSuccess(c, gin.H{"reports": out})
}

func (s *OfficialAccountApi) AdminHandleReport(c *gin.Context) {
	if !s.ready(c) {
		return
	}
	if err := s.requirePlatformAdmin(c); err != nil {
		return
	}
	adminID := mcontext.GetOpUserID(c)
	var req pbofficial.AdminReportActionReq
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.ReportID) == "" {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("report_id is required"))
		return
	}
	status := "RESOLVED"
	if strings.EqualFold(req.Action, "REJECT") {
		status = "REJECTED"
	} else if !strings.EqualFold(req.Action, "RESOLVE") && !strings.EqualFold(req.Action, "TAKEDOWN") {
		apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("action must be RESOLVE, REJECT or TAKEDOWN"))
		return
	}
	tag, err := s.db.Pool.Exec(c.Request.Context(),
		`update im_official_account_report
		    set status=$2, handled_by=$3, handled_at=now(), handle_note=$4
		  where report_id=$1 and status in ('PENDING','REVIEWING')`,
		req.ReportID, status, adminID, req.Note)
	if err != nil {
		apiresp.GinError(c, servererrs.ErrInternalServer.WrapMsg(err.Error()))
		return
	}
	if tag.RowsAffected() == 0 {
		apiresp.GinError(c, servererrs.ErrRecordNotFound.WrapMsg("report not found or already handled"))
		return
	}
	// TAKEDOWN：处理举报时直接下架被举报内容（人工审核闭环的一部分）。
	if strings.EqualFold(req.Action, "TAKEDOWN") {
		var postID string
		if err := s.db.Pool.QueryRow(c.Request.Context(),
			`select post_id from im_official_account_report where report_id=$1`, req.ReportID).Scan(&postID); err == nil && postID != "" {
			if terr := s.adminTakedownPost(c, postID, adminID, "report:"+req.ReportID); terr != nil {
				log.ZWarn(c.Request.Context(), "official report takedown failed", terr, "post", postID)
			}
		}
	}
	apiresp.GinSuccess(c, gin.H{"status": status})
}