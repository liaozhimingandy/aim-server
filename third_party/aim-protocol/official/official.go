// Package official 定义 AIM 官方账号平台（Official Accounts）的 REST 协议结构。
//
// 与 aim-protocol 其他子包（qr/user/group）不同，本包是手写 Go 结构而非 protoc 产物：
// 官方账号接口全部是 JSON over HTTP，不需要 gRPC 存根；保持单一结构体定义可以让
// Server、SDK Core、以及 gomobile 生成的 AAR/XCFramework 使用同一份字段与 tag。
//
// 约定：
//   - 字段一律 snake_case，与既有 protobuf DTO 的 json tag 风格一致；
//   - 时间统一毫秒时间戳（int64），与 IM 消息协议一致，避免各端时区解析差异；
//   - 分页统一 page/page_size，响应统一 total/xxx 列表；
//   - 任何「发送者身份」「成员角色」「能力」字段都只由 Server 返回，客户端传入的一律忽略。
package official

// ---------- 账号 ----------

// AccountSummary 是列表/搜索结果里的精简账号信息。
type AccountSummary struct {
	OfficialAccountID  string `json:"official_account_id"`
	Username           string `json:"username"`
	Name               string `json:"name"`
	AvatarURL          string `json:"avatar_url"`
	Description        string `json:"description"`
	Category           string `json:"category"`
	VerificationStatus string `json:"verification_status"`
	AccountStatus      string `json:"account_status"`
	FollowerCount      int64  `json:"follower_count"`
	PostCount          int64  `json:"post_count"`
	Recommended        bool   `json:"recommended"`
	// IMUserID 是消息传输身份，客户端仅用于把会话/消息映射回官方账号，不用于展示。
	IMUserID string `json:"im_user_id"`
	Followed bool   `json:"followed"`
}

// AccountDetail 是官方账号主页信息。
type AccountDetail struct {
	AccountSummary
	OwnerType             string          `json:"owner_type"`
	OwnerName             string          `json:"owner_name"`
	Capabilities          map[string]bool `json:"capabilities"`
	VerifiedAt            int64           `json:"verified_at"`
	VerificationExpiresAt int64           `json:"verification_expires_at"`
	// MyRole 与 MyPermissions 只在当前用户是该账号成员时返回；普通用户为空。
	MyRole        string   `json:"my_role"`
	MyPermissions []string `json:"my_permissions"`
	NotifyPolicy  map[string]bool `json:"notify_policy"`
	CreatedAt     int64           `json:"created_at"`
}

// ListAccountsReq 用于发现页 / 搜索页。
type ListAccountsReq struct {
	Keyword      string `json:"keyword"`
	Category     string `json:"category"`
	VerifiedOnly bool   `json:"verified_only"`
	Recommended  bool   `json:"recommended"`
	Page         int    `json:"page"`
	PageSize     int    `json:"page_size"`
}

// ListAccountsResp 是分页结果。
type ListAccountsResp struct {
	Total    int64            `json:"total"`
	Accounts []AccountSummary `json:"accounts"`
	Page     int              `json:"page"`
	PageSize int              `json:"page_size"`
}

// GetAccountReq 支持三种查询键，优先级 official_account_id > username > im_user_id。
type GetAccountReq struct {
	OfficialAccountID string `json:"official_account_id"`
	Username          string `json:"username"`
	IMUserID          string `json:"im_user_id"`
}

// CreateAccountReq 创建/申请官方账号。
// OwnerType 为 PLATFORM 时仅平台管理员可创建；BUSINESS/ORGANIZATION/BRAND 走申请流程。
type CreateAccountReq struct {
	Username    string `json:"username"`
	Name        string `json:"name"`
	AvatarURL   string `json:"avatar_url"`
	Description string `json:"description"`
	Category    string `json:"category"`
	OwnerType   string `json:"owner_type"`
	OwnerID     string `json:"owner_id"`
	OwnerName   string `json:"owner_name"`
}

// UpdateAccountReq 更新资料；只有具备 account.update 权限的成员可调用。
type UpdateAccountReq struct {
	OfficialAccountID string `json:"official_account_id"`
	Name              string `json:"name"`
	AvatarURL         string `json:"avatar_url"`
	Description       string `json:"description"`
	Category          string `json:"category"`
}

// ---------- 关注 ----------

type FollowReq struct {
	OfficialAccountID string `json:"official_account_id"`
}

type FollowResp struct {
	Following     bool `json:"following"`
	FollowerCount int64 `json:"follower_count"`
}

type UpdateNotifyPolicyReq struct {
	OfficialAccountID string          `json:"official_account_id"`
	Policy            map[string]bool `json:"policy"`
}

type ListFollowedReq struct {
	Page     int `json:"page"`
	PageSize int `json:"page_size"`
}

// ---------- 认证 ----------

type ApplyVerificationReq struct {
	OfficialAccountID string   `json:"official_account_id"`
	LegalName         string   `json:"legal_name"`
	ContactName       string   `json:"contact_name"`
	ContactPhone      string   `json:"contact_phone"`
	ContactEmail      string   `json:"contact_email"`
	Documents         []string `json:"documents"`
}

// VerificationInfo 是当前认证申请状态。
type VerificationInfo struct {
	VerificationID    string `json:"verification_id"`
	OfficialAccountID string `json:"official_account_id"`
	Status            string `json:"status"`
	AttemptNo         int    `json:"attempt_no"`
	LegalName         string `json:"legal_name"`
	ContactName       string `json:"contact_name"`
	ContactPhone      string `json:"contact_phone"`
	ContactEmail      string `json:"contact_email"`
	Documents         []string `json:"documents"`
	Reason            string `json:"reason"`
	SubmittedBy       string `json:"submitted_by"`
	SubmittedAt       int64  `json:"submitted_at"`
	ReviewedBy        string `json:"reviewed_by"`
	ReviewedAt        int64  `json:"reviewed_at"`
	ValidUntil        int64  `json:"valid_until"`
}

// VerificationRecord 是认证审核流水（不可修改）。
type VerificationRecord struct {
	RecordID          string `json:"record_id"`
	OfficialAccountID string `json:"official_account_id"`
	VerificationID    string `json:"verification_id"`
	Action            string `json:"action"`
	FromStatus        string `json:"from_status"`
	ToStatus          string `json:"to_status"`
	OperatorID        string `json:"operator_id"`
	Reason            string `json:"reason"`
	CreatedAt         int64  `json:"created_at"`
}

// VerificationHistoryReq 认证审核流水查询。
type VerificationHistoryReq struct {
	OfficialAccountID string `json:"official_account_id"`
}

type VerificationHistoryResp struct {
	Records []VerificationRecord `json:"records"`
}

// AdminReviewVerificationReq 平台审核。
type AdminReviewVerificationReq struct {
	VerificationID string `json:"verification_id"`
	Approve        bool   `json:"approve"`
	Reason         string `json:"reason"`
	ValidDays      int    `json:"valid_days"`
}

// ---------- 成员 ----------

type Member struct {
	UserID    string `json:"user_id"`
	Nickname  string `json:"nickname"`
	FaceURL   string `json:"face_url"`
	Role      string `json:"role"`
	Status    string `json:"status"`
	InvitedBy string `json:"invited_by"`
	CreatedAt int64  `json:"created_at"`
}

type ListMembersResp struct {
	Members []Member `json:"members"`
}

type AddMemberReq struct {
	OfficialAccountID string `json:"official_account_id"`
	UserID            string `json:"user_id"`
	Role              string `json:"role"`
}

type UpdateMemberReq struct {
	OfficialAccountID string `json:"official_account_id"`
	UserID            string `json:"user_id"`
	Role              string `json:"role"`
}

type RemoveMemberReq struct {
	OfficialAccountID string `json:"official_account_id"`
	UserID            string `json:"user_id"`
}

type TransferOwnerReq struct {
	OfficialAccountID string `json:"official_account_id"`
	NewOwnerUserID    string `json:"new_owner_user_id"`
}

// ---------- 内容 ----------

type MediaRef struct {
	AssetID   string `json:"asset_id"`
	ObjectKey string `json:"object_key"`
	Type      string `json:"type"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	DurationMS int64 `json:"duration_ms"`
}

type Post struct {
	PostID            string     `json:"post_id"`
	OfficialAccountID string     `json:"official_account_id"`
	AuthorUserID      string     `json:"author_user_id"`
	Title             string     `json:"title"`
	Summary           string     `json:"summary"`
	Body              string     `json:"body"`
	ContentType       string     `json:"content_type"`
	Media             []MediaRef `json:"media"`
	Visibility        string     `json:"visibility"`
	Status            string     `json:"status"`
	PublishAt         int64      `json:"publish_at"`
	CreatedAt         int64      `json:"created_at"`
	UpdatedAt         int64      `json:"updated_at"`
	// ModerationStatus 是平台人工审核结论：NONE / PENDING / APPROVED / REJECTED。
	ModerationStatus string `json:"moderation_status"`
	ModerationNote   string `json:"moderation_note,omitempty"`
	// Account 用于列表页直接渲染账号信息，避免 N+1 请求。
	Account *AccountSummary `json:"account,omitempty"`
}

type ListPostsReq struct {
	OfficialAccountID string `json:"official_account_id"`
	Page              int    `json:"page"`
	PageSize          int    `json:"page_size"`
	// IncludeDrafts 仅对具备 post.write 的成员生效。
	IncludeDrafts bool `json:"include_drafts"`
}

type ListPostsResp struct {
	Total    int64  `json:"total"`
	Posts    []Post `json:"posts"`
	Page     int    `json:"page"`
	PageSize int    `json:"page_size"`
}

type GetPostReq struct {
	PostID string `json:"post_id"`
}

type CreatePostReq struct {
	OfficialAccountID string     `json:"official_account_id"`
	Title             string     `json:"title"`
	Summary           string     `json:"summary"`
	Body              string     `json:"body"`
	ContentType       string     `json:"content_type"`
	Media             []MediaRef `json:"media"`
	Visibility        string     `json:"visibility"`
	Publish           bool       `json:"publish"`
}

type UpdatePostReq struct {
	PostID      string     `json:"post_id"`
	Title       string     `json:"title"`
	Summary     string     `json:"summary"`
	Body        string     `json:"body"`
	ContentType string     `json:"content_type"`
	Media       []MediaRef `json:"media"`
	Visibility  string     `json:"visibility"`
}

type PostActionReq struct {
	PostID string `json:"post_id"`
}

// SchedulePostReq 创建或修改定时发布；publish_at 为毫秒时间戳，必须是未来时间。
// 定时任务由服务端持久化调度（im_official_account_post.status=SCHEDULED + publish_at）收敛，
// 不依赖任何进程内 Timer，服务重启后仍会按 publish_at 继续执行。
type SchedulePostReq struct {
	PostID    string `json:"post_id"`
	PublishAt int64  `json:"publish_at"`
}

// ---------- 广播 ----------

type Broadcast struct {
	BroadcastID       string `json:"broadcast_id"`
	OfficialAccountID string `json:"official_account_id"`
	PostID            string `json:"post_id"`
	Status            string `json:"status"`
	TotalTargets      int64  `json:"total_targets"`
	DeliveredCount    int64  `json:"delivered_count"`
	FailedCount       int64  `json:"failed_count"`
	SkippedCount      int64  `json:"skipped_count"`
	LastError         string `json:"last_error"`
	CreatedAt         int64  `json:"created_at"`
	StartedAt         int64  `json:"started_at"`
	FinishedAt        int64  `json:"finished_at"`
}

type CreateBroadcastReq struct {
	OfficialAccountID string `json:"official_account_id"`
	PostID            string `json:"post_id"`
}

type BroadcastActionReq struct {
	BroadcastID string `json:"broadcast_id"`
}

type ListBroadcastsResp struct {
	Broadcasts []Broadcast `json:"broadcasts"`
}

type PreviewBroadcastResp struct {
	TotalTargets int64 `json:"total_targets"`
	// Sample 只返回脱敏后的用户 ID 前缀，用于运营确认受众，不泄露完整名单。
	Sample []string `json:"sample"`
}

// ---------- 私聊 ----------

// OpenConversationReq 为当前用户开通/复用与官方账号的单聊。
type OpenConversationReq struct {
	OfficialAccountID string `json:"official_account_id"`
}

type OpenConversationResp struct {
	OfficialAccountID string `json:"official_account_id"`
	IMUserID          string `json:"im_user_id"`
	ConversationID    string `json:"conversation_id"`
}

// SendOfficialMessageReq 由官方账号成员代发一条私聊消息。
// 发送者身份由 Server 依据成员关系与账号状态决定，客户端不能指定 send_id。
type SendOfficialMessageReq struct {
	OfficialAccountID string `json:"official_account_id"`
	ToUserID          string `json:"to_user_id"`
	Text              string `json:"text"`
}

type SendOfficialMessageResp struct {
	ClientMsgID    string `json:"client_msg_id"`
	ConversationID string `json:"conversation_id"`
	SentAt         int64  `json:"sent_at"`
}

// ---------- 审计 ----------

type AuditLog struct {
	LogID             string            `json:"log_id"`
	OfficialAccountID string            `json:"official_account_id"`
	ActorUserID       string            `json:"actor_user_id"`
	ActorRole         string            `json:"actor_role"`
	Action            string            `json:"action"`
	TargetType        string            `json:"target_type"`
	TargetID          string            `json:"target_id"`
	Detail            map[string]string `json:"detail"`
	Source            string            `json:"source"`
	CreatedAt         int64             `json:"created_at"`
}

type ListAuditLogsReq struct {
	OfficialAccountID string `json:"official_account_id"`
	Page              int    `json:"page"`
	PageSize          int    `json:"page_size"`
}

type ListAuditLogsResp struct {
	Total int64      `json:"total"`
	Logs  []AuditLog `json:"logs"`
}

// ---------- 举报 ----------

type ReportReq struct {
	OfficialAccountID string `json:"official_account_id"`
	PostID            string `json:"post_id"`
	Reason            string `json:"reason"`
	Detail            string `json:"detail"`
}

type ReportItem struct {
	ReportID          string `json:"report_id"`
	OfficialAccountID string `json:"official_account_id"`
	PostID            string `json:"post_id"`
	ReporterUserID    string `json:"reporter_user_id"`
	Reason            string `json:"reason"`
	Detail            string `json:"detail"`
	Status            string `json:"status"`
	CreatedAt         int64  `json:"created_at"`
}

type AdminReportActionReq struct {
	ReportID string `json:"report_id"`
	Action   string `json:"action"` // RESOLVE / REJECT
	Note     string `json:"note"`
}

// ---------- 平台管理 ----------

// AdminAccountActionReq 平台管理动作：DISABLE / ENABLE / REVOKE_VERIFICATION /
// RECOMMEND / UNRECOMMEND / SET_CAPABILITIES。
type AdminAccountActionReq struct {
	OfficialAccountID string          `json:"official_account_id"`
	Action            string          `json:"action"`
	Capabilities      map[string]bool `json:"capabilities"`
	// RequireContentReview 仅 SET_REVIEW_POLICY 动作使用。
	RequireContentReview bool   `json:"require_content_review"`
	Reason               string `json:"reason"`
}

// ModerationReviewReq 平台审核内容：APPROVE / REJECT / TAKEDOWN。
type ModerationReviewReq struct {
	PostID string `json:"post_id"`
	Action string `json:"action"`
	Note   string `json:"note"`
}

// ListModerationPostsReq 待审内容队列查询。
type ListModerationPostsReq struct {
	ModerationStatus string `json:"moderation_status"`
	Page             int    `json:"page"`
	PageSize         int    `json:"page_size"`
}

// AdminListPendingResp 待审认证列表。
type AdminListPendingResp struct {
	Verifications []VerificationInfo `json:"verifications"`
}

