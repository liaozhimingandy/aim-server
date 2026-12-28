package api

import (
	"context"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"aim/aim-server/pkg/rpcli"
	pbAuth "github.com/aim-im/aim-protocol/auth"
	"github.com/aim-im/aim-protocol/conversation"
	"github.com/aim-im/aim-protocol/group"
	"github.com/aim-im/aim-protocol/msg"
	"github.com/aim-im/aim-protocol/privacy"
	"github.com/aim-im/aim-protocol/relation"
	"github.com/aim-im/aim-protocol/third"
	"github.com/aim-im/aim-protocol/user"

	"aim/aim-server/internal/api/jssdk"
	rtcsvc "aim/aim-server/internal/rtc"

	"github.com/gin-contrib/gzip"

	"aim/aim-server/pkg/common/prommetrics"
	"aim/aim-server/pkg/common/servererrs"
	"aim/aim-server/pkg/common/storage/database/pg"
	"github.com/aim-im/aim-protocol/constant"
	pbqr "github.com/aim-im/aim-protocol/qr"
	"github.com/aim-im/aim-tools/apiresp"
	"github.com/aim-im/aim-tools/discovery"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/mw"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/go-playground/validator/v10"
)

const (
	NoCompression      = -1
	DefaultCompression = 0
	BestCompression    = 1
	BestSpeed          = 2
)

func prommetricsGin() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()
		path := c.FullPath()
		if c.Writer.Status() == http.StatusNotFound {
			prommetrics.HttpCall("<404>", c.Request.Method, c.Writer.Status())
		} else {
			prommetrics.HttpCall(path, c.Request.Method, c.Writer.Status())
		}
		if resp := apiresp.GetGinApiResponse(c); resp != nil {
			prommetrics.APICall(path, c.Request.Method, resp.ErrCode)
		}
	}
}

// ginParseOperationIDSkipWebhook 与 mw.GinParseOperationID 一致，但放行 LiveKit Webhook：
// LiveKit 投递请求不会携带 AIM 的 operationID 头，Webhook 通过独立 JWT 验签保护。
func ginParseOperationIDSkipWebhook() gin.HandlerFunc {
	operationID := mw.GinParseOperationID()
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodPost && strings.HasPrefix(c.Request.URL.Path, "/rtc/webhook/") {
			c.Next()
			return
		}
		operationID(c)
	}
}

func newGinRouter(ctx context.Context, client discovery.SvcDiscoveryRegistry, config *Config) (*gin.Engine, error) {
	authConn, err := client.GetConn(ctx, config.Share.RpcRegisterName.Auth)
	if err != nil {
		return nil, err
	}
	userConn, err := client.GetConn(ctx, config.Share.RpcRegisterName.User)
	if err != nil {
		return nil, err
	}
	groupConn, err := client.GetConn(ctx, config.Share.RpcRegisterName.Group)
	if err != nil {
		return nil, err
	}
	friendConn, err := client.GetConn(ctx, config.Share.RpcRegisterName.Friend)
	if err != nil {
		return nil, err
	}
	conversationConn, err := client.GetConn(ctx, config.Share.RpcRegisterName.Conversation)
	if err != nil {
		return nil, err
	}
	thirdConn, err := client.GetConn(ctx, config.Share.RpcRegisterName.Third)
	if err != nil {
		return nil, err
	}
	msgConn, err := client.GetConn(ctx, config.Share.RpcRegisterName.Msg)
	if err != nil {
		return nil, err
	}
	qrConn, err := client.GetConn(ctx, config.Share.RpcRegisterName.QR)
	if err != nil {
		return nil, err
	}
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	if v, ok := binding.Validator.Engine().(*validator.Validate); ok {
		_ = v.RegisterValidation("required_if", RequiredIf)
	}
	switch config.API.Api.CompressionLevel {
	case NoCompression:
	case DefaultCompression:
		r.Use(gzip.Gzip(gzip.DefaultCompression))
	case BestCompression:
		r.Use(gzip.Gzip(gzip.BestCompression))
	case BestSpeed:
		r.Use(gzip.Gzip(gzip.BestSpeed))
	}
	r.Use(prommetricsGin(), gin.RecoveryWithWriter(gin.DefaultErrorWriter, mw.GinPanicErr), mw.CorsHandler(), ginParseOperationIDSkipWebhook(), GinParseToken(rpcli.NewAuthClient(authConn)))
	u := NewUserApi(user.NewUserClient(userConn), client, config.Share.RpcRegisterName)
	m := NewMessageApi(msg.NewMsgClient(msgConn), rpcli.NewUserClient(userConn), rpcli.NewConversationClient(conversationConn), config.Share.IMAdminUserID)
	userRouterGroup := r.Group("/user")
	{
		userRouterGroup.POST("/user_register", u.UserRegister)
		userRouterGroup.POST("/update_user_info", u.UpdateUserInfo)
		userRouterGroup.POST("/update_user_info_ex", u.UpdateUserInfoEx)
		userRouterGroup.POST("/set_global_msg_recv_opt", u.SetGlobalRecvMessageOpt)
		userRouterGroup.POST("/get_users_info", u.GetUsersPublicInfo)
		userRouterGroup.POST("/get_all_users_uid", u.GetAllUsersID)
		userRouterGroup.POST("/account_check", u.AccountCheck)
		userRouterGroup.POST("/get_users", u.GetUsers)
		userRouterGroup.POST("/get_users_online_status", u.GetUsersOnlineStatus)
		userRouterGroup.POST("/get_users_online_token_detail", u.GetUsersOnlineTokenDetail)
		userRouterGroup.POST("/subscribe_users_status", u.SubscriberStatus)
		userRouterGroup.POST("/get_users_status", u.GetUserStatus)
		userRouterGroup.POST("/get_subscribe_users_status", u.GetSubscribeUsersStatus)

		userRouterGroup.POST("/process_user_command_add", u.ProcessUserCommandAdd)
		userRouterGroup.POST("/process_user_command_delete", u.ProcessUserCommandDelete)
		userRouterGroup.POST("/process_user_command_update", u.ProcessUserCommandUpdate)
		userRouterGroup.POST("/process_user_command_get", u.ProcessUserCommandGet)
		userRouterGroup.POST("/process_user_command_get_all", u.ProcessUserCommandGetAll)

		userRouterGroup.POST("/add_notification_account", u.AddNotificationAccount)
		userRouterGroup.POST("/update_notification_account", u.UpdateNotificationAccountInfo)
		userRouterGroup.POST("/search_notification_account", u.SearchNotificationAccount)

		// 公开用户名（user_name）：只能操作自己的用户名，搜索为精确匹配
		userRouterGroup.GET("/user_name", u.GetMyUserName)
		userRouterGroup.POST("/set_user_name", u.SetUserName)
		userRouterGroup.GET("/check_user_name", u.CheckUserName)
		userRouterGroup.GET("/search_by_user_name", u.SearchByUserName)
	}
	// friend routing group
	{
		f := NewFriendApi(relation.NewFriendClient(friendConn))
		friendRouterGroup := r.Group("/friend")
		friendRouterGroup.POST("/delete_friend", f.DeleteFriend)
		friendRouterGroup.POST("/get_friend_apply_list", f.GetFriendApplyList)
		friendRouterGroup.POST("/get_designated_friend_apply", f.GetDesignatedFriendsApply)
		friendRouterGroup.POST("/get_self_friend_apply_list", f.GetSelfApplyList)
		friendRouterGroup.POST("/get_friend_list", f.GetFriendList)
		friendRouterGroup.POST("/get_designated_friends", f.GetDesignatedFriends)
		friendRouterGroup.POST("/add_friend", f.ApplyToAddFriend)
		friendRouterGroup.POST("/add_friend_response", f.RespondFriendApply)
		friendRouterGroup.POST("/set_friend_remark", f.SetFriendRemark)
		friendRouterGroup.POST("/add_black", f.AddBlack)
		friendRouterGroup.POST("/get_black_list", f.GetPaginationBlacks)
		friendRouterGroup.POST("/get_specified_blacks", f.GetSpecifiedBlacks)
		friendRouterGroup.POST("/remove_black", f.RemoveBlack)
		friendRouterGroup.POST("/get_incremental_blacks", f.GetIncrementalBlacks)
		friendRouterGroup.POST("/import_friend", f.ImportFriends)
		friendRouterGroup.POST("/is_friend", f.IsFriend)
		friendRouterGroup.POST("/get_friend_id", f.GetFriendIDs)
		friendRouterGroup.POST("/get_specified_friends_info", f.GetSpecifiedFriendsInfo)
		friendRouterGroup.POST("/update_friends", f.UpdateFriends)
		friendRouterGroup.POST("/get_incremental_friends", f.GetIncrementalFriends)
		friendRouterGroup.POST("/get_full_friend_user_ids", f.GetFullFriendUserIDs)
		friendRouterGroup.POST("/get_self_unhandled_apply_count", f.GetSelfUnhandledApplyCount)
	}

	g := NewGroupApi(group.NewGroupClient(groupConn))
	{
		groupRouterGroup := r.Group("/group")
		groupRouterGroup.POST("/create_group", g.CreateGroup)
		groupRouterGroup.POST("/set_group_info", g.SetGroupInfo)
		groupRouterGroup.POST("/set_group_info_ex", g.SetGroupInfoEx)
		groupRouterGroup.POST("/join_group", g.JoinGroup)
		groupRouterGroup.POST("/quit_group", g.QuitGroup)
		groupRouterGroup.POST("/group_application_response", g.ApplicationGroupResponse)
		groupRouterGroup.POST("/transfer_group", g.TransferGroupOwner)
		groupRouterGroup.POST("/get_recv_group_applicationList", g.GetRecvGroupApplicationList)
		groupRouterGroup.POST("/get_user_req_group_applicationList", g.GetUserReqGroupApplicationList)
		groupRouterGroup.POST("/get_group_users_req_application_list", g.GetGroupUsersReqApplicationList)
		groupRouterGroup.POST("/get_specified_user_group_request_info", g.GetSpecifiedUserGroupRequestInfo)
		groupRouterGroup.POST("/get_groups_info", g.GetGroupsInfo)
		groupRouterGroup.POST("/kick_group", g.KickGroupMember)
		groupRouterGroup.POST("/get_group_members_info", g.GetGroupMembersInfo)
		groupRouterGroup.POST("/get_group_member_list", g.GetGroupMemberList)
		groupRouterGroup.POST("/invite_user_to_group", g.InviteUserToGroup)
		groupRouterGroup.POST("/get_joined_group_list", g.GetJoinedGroupList)
		groupRouterGroup.POST("/dismiss_group", g.DismissGroup) //
		groupRouterGroup.POST("/mute_group_member", g.MuteGroupMember)
		groupRouterGroup.POST("/cancel_mute_group_member", g.CancelMuteGroupMember)
		groupRouterGroup.POST("/mute_group", g.MuteGroup)
		groupRouterGroup.POST("/cancel_mute_group", g.CancelMuteGroup)
		groupRouterGroup.POST("/set_group_member_info", g.SetGroupMemberInfo)
		groupRouterGroup.POST("/get_group_abstract_info", g.GetGroupAbstractInfo)
		groupRouterGroup.POST("/get_groups", g.GetGroups)
		groupRouterGroup.POST("/get_group_member_user_id", g.GetGroupMemberUserIDs)
		groupRouterGroup.POST("/get_incremental_join_groups", g.GetIncrementalJoinGroup)
		groupRouterGroup.POST("/get_incremental_group_members", g.GetIncrementalGroupMember)
		groupRouterGroup.POST("/get_incremental_group_members_batch", g.GetIncrementalGroupMemberBatch)
		groupRouterGroup.POST("/get_full_group_member_user_ids", g.GetFullGroupMemberUserIDs)
		groupRouterGroup.POST("/get_full_join_group_ids", g.GetFullJoinGroupIDs)
		groupRouterGroup.POST("/get_group_application_unhandled_count", g.GetGroupApplicationUnhandledCount)
	}
	// certificate
	{
		a := NewAuthApi(pbAuth.NewAuthClient(authConn))
		authRouterGroup := r.Group("/auth")
		authRouterGroup.POST("/get_admin_token", a.GetAdminToken)
		authRouterGroup.POST("/get_user_token", a.GetUserToken)
		authRouterGroup.POST("/parse_token", a.ParseToken)
		authRouterGroup.POST("/force_logout", a.ForceLogout)

	}

	// Logto 统一认证 / AIM 令牌 / 设备管理 / 扫码登录
	// 说明：这一组走 AIM 自己的会话与设备模型，和上面的管理员代发 token 链路并存。
	var authn *AuthnApi
	if created, err := NewAuthnApi(ctx, config, client); err != nil {
		log.ZWarn(ctx, "unified auth (logto) disabled", err)
	} else {
		authn = created
		authGroup := r.Group("/auth")
		// 不需要 AIM 登录态的接口：Logto 交换、刷新、扫码发起/轮询/取消。
		// 它们各自有自己的凭据（Logto Token / Refresh Token / poll_secret），由业务层校验。
		authGroup.POST("/logto/exchange", authn.ExchangeLogto)
		authGroup.POST("/token/refresh", authn.RefreshToken)
		authGroup.POST("/qr/create", authn.QRCreate)
		authGroup.POST("/qr/poll", authn.QRPoll)
		authGroup.POST("/qr/cancel", authn.QRCancel)

		// 需要 AIM Access Token 的接口。
		authed := authGroup.Group("")
		authed.Use(authn.requireAIM)
		authed.POST("/qr/scan", authn.QRScan)
		authed.POST("/qr/confirm", authn.QRConfirm)
		authed.GET("/devices", authn.Devices)
		authed.GET("/devices/events", authn.DeviceEvents)
		authed.POST("/devices/revoke-others", authn.LogoutOtherDevices)
		authed.POST("/devices/:device_id/revoke", authn.RevokeDevice)
		authed.POST("/logout", authn.Logout)
		authed.POST("/logout-all", authn.LogoutAll)
		authed.GET("/settings", authn.GetSettings)
		authed.POST("/settings", authn.UpdateSettings)
	}

	// QR 邀请凭证模块：通过独立 aim-rpc-qr 进程提供的 gRPC 接口处理。
	{
		qrAPI := NewQRApi(pbqr.NewQRClient(qrConn))
		qrGroup := r.Group("/qr")
		qrGroup.POST("/friend/create", qrAPI.CreateFriendInvite)
		qrGroup.POST("/friend/refresh", qrAPI.RefreshFriendInvite)
		qrGroup.POST("/group/create", qrAPI.CreateGroupInvite)
		qrGroup.POST("/resolve", qrAPI.ResolveInvite)
		qrGroup.POST("/friend/accept", qrAPI.AcceptFriendInvite)
		qrGroup.POST("/group/accept", qrAPI.AcceptGroupInvite)
		qrGroup.POST("/revoke", qrAPI.RevokeInvite)
		qrGroup.GET("/list", qrAPI.GetInviteList)
	}

	// Sticker API 实例同时给健康检查复用：两者共享同一个 PostgreSQL 连接池与对象存储客户端，
	// 不再额外建一套连接。
	stickerAPI := NewStickerApi(ctx, config)

	// 监控端点：GET 请求不校验 token，也不需要 operationID 头，供容器探针 / K8s / 外部监控直接调用。
	// /healthz 只证明进程存活，/readyz 额外并行探测 PostgreSQL、Redis、对象存储。
	{
		healthAPI := newHealthAPI(stickerAPI, config)
		r.GET("/healthz", healthAPI.Healthz)
		r.GET("/readyz", healthAPI.Readyz)
	}

	// Sticker catalog, per-user sticker state and signed asset delivery.
	{
		stickerGroup := r.Group("/sticker")
		stickerGroup.POST("/packs", stickerAPI.ListPacks)
		stickerGroup.POST("/pack/detail", stickerAPI.PackDetail)
		stickerGroup.POST("/updates", stickerAPI.Updates)
		stickerGroup.POST("/user/packs", stickerAPI.UserPacks)
		stickerGroup.POST("/user/add_pack", stickerAPI.AddPack)
		stickerGroup.POST("/user/remove_pack", stickerAPI.RemovePack)
		stickerGroup.POST("/user/reorder_packs", stickerAPI.ReorderPacks)
		stickerGroup.POST("/favorites", stickerAPI.Favorites)
		stickerGroup.POST("/favorite/add", stickerAPI.AddFavorite)
		stickerGroup.POST("/favorite/remove", stickerAPI.RemoveFavorite)
		stickerGroup.POST("/recent", stickerAPI.Recent)
		stickerGroup.POST("/recent/report", stickerAPI.ReportRecent)
		stickerGroup.POST("/asset_url", stickerAPI.AssetURL)
		stickerGroup.POST("/custom/create", stickerAPI.CreateCustomAsset)
		stickerGroup.GET("/file/*path", stickerAPI.File)
	}

	// 官方账号平台（Official Accounts）：身份/认证/成员/关注/内容/广播/私聊/审计。
	// 判权统一在 pkg/officialaccount.Authorize 内完成（角色 + 能力 + 账号状态）。
	{
		officialAPI := NewOfficialAccountApi(ctx, config, client)
		og := r.Group("/official")
		og.POST("/accounts", officialAPI.ListAccounts)
		og.POST("/account/detail", officialAPI.AccountDetail)
		og.POST("/account/resolve", officialAPI.ResolveIdentity)
		og.POST("/account/create", officialAPI.CreateAccount)
		og.POST("/account/update", officialAPI.UpdateAccount)
		og.POST("/account/follow", officialAPI.Follow)
		og.POST("/account/unfollow", officialAPI.Unfollow)
		og.POST("/account/notify", officialAPI.UpdateNotifyPolicy)
		og.POST("/account/following", officialAPI.ListFollowed)
		og.POST("/account/open_chat", officialAPI.OpenConversation)
		og.POST("/account/message/send", officialAPI.SendOfficialMessage)

		og.POST("/account/verify/apply", officialAPI.ApplyVerification)
		og.POST("/account/verify/info", officialAPI.VerificationInfo)
		og.POST("/account/verify/history", officialAPI.VerificationHistory)

		og.POST("/account/members", officialAPI.ListMembers)
		og.POST("/account/member/add", officialAPI.AddMember)
		og.POST("/account/member/update", officialAPI.UpdateMember)
		og.POST("/account/member/remove", officialAPI.RemoveMember)
		og.POST("/account/member/transfer", officialAPI.TransferOwner)
		og.POST("/account/audit", officialAPI.ListAuditLogs)

		og.POST("/post/create", officialAPI.CreatePost)
		og.POST("/post/update", officialAPI.UpdatePost)
		og.POST("/post/publish", officialAPI.PublishPost)
		og.POST("/post/withdraw", officialAPI.WithdrawPost)
		og.POST("/post/delete", officialAPI.DeletePost)
		og.POST("/post/list", officialAPI.ListPosts)
		og.POST("/post/detail", officialAPI.PostDetail)
		og.POST("/post/report", officialAPI.ReportPost)
		og.POST("/post/schedule", officialAPI.SchedulePost)
		og.POST("/post/cancel_schedule", officialAPI.CancelScheduledPost)
		og.POST("/feed", officialAPI.Feed)

		og.POST("/broadcast/create", officialAPI.CreateBroadcast)
		og.POST("/broadcast/preview", officialAPI.PreviewBroadcast)
		og.POST("/broadcast/start", officialAPI.StartBroadcast)
		og.POST("/broadcast/cancel", officialAPI.CancelBroadcast)
		og.POST("/broadcast/list", officialAPI.ListBroadcasts)

		og.POST("/admin/verify/list", officialAPI.AdminListVerifications)
		og.POST("/admin/verify/review", officialAPI.AdminReviewVerification)
		og.POST("/admin/account/action", officialAPI.AdminAccountAction)
		og.POST("/admin/reports", officialAPI.AdminListReports)
		og.POST("/admin/report/handle", officialAPI.AdminHandleReport)
		og.POST("/admin/posts", officialAPI.AdminListPosts)
		og.POST("/admin/post/review", officialAPI.AdminReviewPost)
	}

	// 消息回应（Reaction）：独立实体存储，不进聊天记录、不占会话 seq、不计未读。
	{
		reactionAPI := NewReactionApi(ctx, config)
		reactionGroup := r.Group("/msg/reaction")
		reactionGroup.POST("/add", reactionAPI.AddReaction)
		reactionGroup.POST("/remove", reactionAPI.RemoveReaction)
		reactionGroup.POST("/list", reactionAPI.ListReactions)
	}

	// Third service
	{
		// 媒体对象外部访问前缀必须稳定，不能来自客户端请求 Host。
		// 未配置时保持旧行为（按请求头推导），但日志会提示配置缺失。
		if v := strings.TrimSpace(os.Getenv("AIM_OBJECT_URL_PREFIX")); v != "" {
			SetObjectURLPrefix(v)
		} else {
			log.ZWarn(context.Background(), "AIM_OBJECT_URL_PREFIX 未配置，媒体 URL 将按请求 Host 推导，可能写入内网地址", nil)
		}
		t := NewThirdApi(third.NewThirdClient(thirdConn), config.API.Prometheus.GrafanaURL)
		thirdGroup := r.Group("/third")
		thirdGroup.GET("/prometheus", t.GetPrometheus)
		thirdGroup.POST("/fcm_update_token", t.FcmUpdateToken)
		thirdGroup.POST("/set_app_badge", t.SetAppBadge)

		logs := thirdGroup.Group("/logs")
		logs.POST("/upload", t.UploadLogs)
		logs.POST("/delete", t.DeleteLogs)
		logs.POST("/search", t.SearchLogs)

		objectGroup := r.Group("/object")

		objectGroup.POST("/part_limit", t.PartLimit)
		objectGroup.POST("/part_size", t.PartSize)
		objectGroup.POST("/initiate_multipart_upload", t.InitiateMultipartUpload)
		objectGroup.POST("/auth_sign", t.AuthSign)
		objectGroup.POST("/complete_multipart_upload", t.CompleteMultipartUpload)
		objectGroup.POST("/access_url", t.AccessURL)
		objectGroup.POST("/initiate_form_data", t.InitiateFormData)
		objectGroup.POST("/complete_form_data", t.CompleteFormData)

		// 头像独立分组（group_name=avatar）的服务端代理上传：体积小、要求一次请求拿到长期 URL，
		// 并且不允许客户端指定对象 key。清理任务永远不处理 avatar 分组。
		avatarAPI := NewAvatarApi(ctx, config)
		objectGroup.POST("/avatar_upload", avatarAPI.Upload)
		objectGroup.GET("/*name", t.ObjectRedirect)
	}
	// Message
	{
		msgGroup := r.Group("/msg")
		msgGroup.POST("/newest_seq", m.GetSeq)
		msgGroup.POST("/search_msg", m.SearchMsg)
		msgGroup.POST("/send_msg", m.SendMessage)
		msgGroup.POST("/send_business_notification", m.SendBusinessNotification)
		msgGroup.POST("/pull_msg_by_seq", m.PullMsgBySeqs)
		msgGroup.POST("/revoke_msg", m.RevokeMsg)
		msgGroup.POST("/mark_msgs_as_read", m.MarkMsgsAsRead)
		msgGroup.POST("/mark_conversation_as_read", m.MarkConversationAsRead)
		msgGroup.POST("/get_conversations_has_read_and_max_seq", m.GetConversationsHasReadAndMaxSeq)
		msgGroup.POST("/set_conversation_has_read_seq", m.SetConversationHasReadSeq)

		msgGroup.POST("/clear_conversation_msg", m.ClearConversationsMsg)
		msgGroup.POST("/user_clear_all_msg", m.UserClearAllMsg)
		msgGroup.POST("/delete_msgs", m.DeleteMsgs)
		msgGroup.POST("/delete_msg_phsical_by_seq", m.DeleteMsgPhysicalBySeq)
		msgGroup.POST("/delete_msg_physical", m.DeleteMsgPhysical)

		msgGroup.POST("/batch_send_msg", m.BatchSendMsg)
		msgGroup.POST("/check_msg_is_send_success", m.CheckMsgIsSendSuccess)
		msgGroup.POST("/get_server_time", m.GetServerTime)
	}
	// Ephemeral messages（阅后即焚 / 消息自动销毁）
	{
		pgdb, err := pg.OpenShared(ctx, config.Postgres)
		if err != nil {
			return nil, err
		}
		eph := NewEphemeralApi(msg.NewMsgClient(msgConn), rpcli.NewConversationClient(conversationConn), pg.NewEphemeral(pgdb))
		ephGroup := r.Group("/msg/ephemeral")
		ephGroup.POST("/get_policy", eph.GetPolicy)
		ephGroup.POST("/set_policy", eph.SetPolicy)
		ephGroup.POST("/read", eph.MarkRead)
		ephGroup.POST("/get_status", eph.GetStatus)
		ephGroup.POST("/open_view_once", eph.OpenViewOnce)
		ephGroup.POST("/view_once_status", eph.ViewOnceStatus)
		// 过期扫描放在 API 进程：它已经有 msg RPC 客户端，可以直接广播生命周期事件。
		// 多副本部署时靠 SKIP LOCKED 保证同一条消息只会被一个副本处理。
		eph.StartExpiryWorker(ctx)
	}
	// Conversation
	{
		c := NewConversationApi(conversation.NewConversationClient(conversationConn))
		conversationGroup := r.Group("/conversation")
		conversationGroup.POST("/get_sorted_conversation_list", c.GetSortedConversationList)
		conversationGroup.POST("/get_all_conversations", c.GetAllConversations)
		conversationGroup.POST("/get_conversation", c.GetConversation)
		conversationGroup.POST("/get_conversations", c.GetConversations)
		conversationGroup.POST("/set_conversations", c.SetConversations)
		conversationGroup.POST("/get_conversation_offline_push_user_ids", c.GetConversationOfflinePushUserIDs)
		conversationGroup.POST("/get_full_conversation_ids", c.GetFullOwnerConversationIDs)
		conversationGroup.POST("/get_incremental_conversations", c.GetIncrementalConversation)
		conversationGroup.POST("/get_owner_conversation", c.GetOwnerConversation)
		conversationGroup.POST("/get_not_notify_conversation_ids", c.GetNotNotifyConversationIDs)
		conversationGroup.POST("/get_pinned_conversation_ids", c.GetPinnedConversationIDs)
	}

	// Privacy：陌生人消息策略与陌生人消息请求
	{
		p := NewPrivacyApi(privacy.NewPrivacyClient(friendConn))
		privacyGroup := r.Group("/privacy")
		privacyGroup.POST("/get_stranger_msg_policy", p.GetStrangerMsgPolicy)
		privacyGroup.POST("/set_stranger_msg_policy", p.SetStrangerMsgPolicy)
		privacyGroup.POST("/get_stranger_msg_requests", p.GetStrangerMsgRequests)
		privacyGroup.POST("/respond_stranger_msg_request", p.RespondStrangerMsgRequest)
	}

	// RTC：通话状态机与 LiveKit token 签发。媒体面由 LiveKit 承担。
	var rtcService *rtcsvc.Service
	{
		var err error
		rtcService, err = rtcsvc.New(ctx, config.Postgres, config.RTC)
		if err != nil {
			return nil, err
		}
		rtcService.Start(ctx)
		rtcService.SetRelationChecker(NewRTCRelationChecker(relation.NewFriendClient(friendConn)))
		if len(config.Share.IMAdminUserID) > 0 {
			rtcService.SetNotifier(NewRTCNotifier(msg.NewMsgClient(msgConn), config.Share.IMAdminUserID[0]))
			// 群通话事件复用同一 Notifier（同一 IM WebSocket BusinessNotification 通道）。
			rtcService.SetGroupNotifier(NewRTCNotifier(msg.NewMsgClient(msgConn), config.Share.IMAdminUserID[0]))
		}
		// 通话记录消息走现有 IM 消息发送链路（持久化/Seq/Kafka/推送/离线同步）。
		rtcService.SetCallRecordWriter(NewRTCCallRecordWriter(msg.NewMsgClient(msgConn)))
		rtcAPI := NewRTCApi(rtcService)
		rtcGroup := r.Group("/rtc")
		rtcGroup.POST("/start_call", rtcAPI.StartCall)
		rtcGroup.POST("/accept_call", rtcAPI.AcceptCall)
		rtcGroup.POST("/reject_call", rtcAPI.RejectCall)
		rtcGroup.POST("/cancel_call", rtcAPI.CancelCall)
		rtcGroup.POST("/end_call", rtcAPI.EndCall)
		rtcGroup.POST("/get_call_state", rtcAPI.GetCallState)
		rtcGroup.POST("/get_incoming_calls", rtcAPI.ListIncoming)
		rtcGroup.POST("/get_token", rtcAPI.GetToken)
		// 第四阶段：群组语音/视频通话（复用现有群聊体系、单人 RTC 基础设施与 IM 消息体系）
		rtcGroup.POST("/group/start_call", rtcAPI.StartGroupCall)
		rtcGroup.POST("/group/invite", rtcAPI.InviteGroupMembers)
		rtcGroup.POST("/group/accept_call", rtcAPI.AcceptGroupCall)
		rtcGroup.POST("/group/reject_call", rtcAPI.RejectGroupCall)
		rtcGroup.POST("/group/join_call", rtcAPI.JoinGroupCall)
		rtcGroup.POST("/group/leave_call", rtcAPI.LeaveGroupCall)
		rtcGroup.POST("/group/end_call", rtcAPI.EndGroupCall)
		rtcGroup.POST("/group/remove_member", rtcAPI.RemoveGroupCallMember)
		rtcGroup.POST("/group/get_call_state", rtcAPI.GetGroupCallState)
		rtcGroup.POST("/group/get_participants", rtcAPI.GetGroupCallParticipants)
		rtcGroup.POST("/group/get_incoming_calls", rtcAPI.ListIncomingGroupCalls)
		rtcGroup.POST("/group/report_connection", rtcAPI.ReportGroupConnection)
		// 第五阶段：LiveKit 服务端 Webhook（走 LiveKit JWT 验签，不走 AIM 用户 token）。
		rtcGroup.POST("/webhook/livekit", rtcAPI.LiveKitWebhook)
	}

	// 管理员用户账号控制 API：禁用/恢复/状态/封禁记录/会话/强制下线。
	// 对外由 aim-api（10002）直接提供；API Gateway/反向代理必须保留 /admin/users/* 原路径转发。
	if adminAPI, err := newAdminUserAPI(ctx, config, client, authn, rtcService); err != nil {
		return nil, err
	} else {
		adminGroup := r.Group("/admin/users")
		adminGroup.Use(ginAdminAuth(rpcli.NewAuthClient(authConn)))
		adminGroup.POST("/:user_id/disable", adminAPI.DisableUser)
		adminGroup.POST("/:user_id/enable", adminAPI.EnableUser)
		adminGroup.GET("/:user_id/status", adminAPI.GetUserStatus)
		adminGroup.GET("/:user_id/ban-records", adminAPI.GetBanRecords)
		adminGroup.GET("/:user_id/sessions", adminAPI.GetSessions)
		adminGroup.POST("/:user_id/force-logout", adminAPI.ForceLogout)
	}

	{
		statisticsGroup := r.Group("/statistics")
		// 平台级运营指标属于敏感数据：必须先拿到有效 token，再确认是管理员。
		// 修复前这 4 个接口既不要 token 也不判管理员，任何人都能拉全站注册量/活跃数。
		statisticsGroup.Use(ginAdminAuth(rpcli.NewAuthClient(authConn)), ginRequireAdmin(config.Share.IMAdminUserID))
		statisticsGroup.POST("/user/register", u.UserRegisterCount)
		statisticsGroup.POST("/user/active", m.GetActiveUser)
		statisticsGroup.POST("/group/create", g.GroupCreateCount)
		statisticsGroup.POST("/group/active", m.GetActiveGroup)
	}

	{
		j := jssdk.NewJSSdkApi(rpcli.NewUserClient(userConn), rpcli.NewRelationClient(friendConn),
			rpcli.NewGroupClient(groupConn), rpcli.NewConversationClient(conversationConn), rpcli.NewMsgClient(msgConn))
		jssdk := r.Group("/jssdk")
		jssdk.POST("/get_conversations", j.GetConversations)
		jssdk.POST("/get_active_conversations", j.GetActiveConversations)
	}

	return r, nil
}

func GinParseToken(authClient *rpcli.AuthClient) gin.HandlerFunc {
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodPost:
			for _, wApi := range Whitelist {
				if strings.HasPrefix(c.Request.URL.Path, wApi) {
					c.Next()
					return
				}
			}

			token := c.Request.Header.Get(constant.Token)
			if token == "" {
				log.ZWarn(c, "header get token error", servererrs.ErrArgs.WrapMsg("header must have token"))
				apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("header must have token"))
				c.Abort()
				return
			}
			resp, err := authClient.ParseToken(c, token)
			if err != nil {
				apiresp.GinError(c, err)
				c.Abort()
				return
			}
			c.Set(constant.OpUserPlatform, constant.PlatformIDToName(int(resp.PlatformID)))
			c.Set(constant.OpUserID, resp.UserID)
			c.Next()
		case http.MethodGet:
			// GET /qr/list 等 QR 查询接口同样需要登录态；其余 GET 接口保持原行为。
			if !strings.HasPrefix(c.Request.URL.Path, "/qr/") {
				c.Next()
				return
			}
			// GinParseOperationID 默认只给 POST 注入 operationID；QR GET 查询同样要调 RPC，
			// 优先沿用请求头，没有则生成一个，避免下游报 ctx missing operationID。
			operationID := c.Request.Header.Get(constant.OperationID)
			if operationID == "" {
				operationID = strconv.FormatInt(time.Now().UnixNano(), 10)
			}
			c.Set(constant.OperationID, operationID)
			token := c.Request.Header.Get(constant.Token)
			if token == "" {
				apiresp.GinError(c, servererrs.ErrArgs.WrapMsg("header must have token"))
				c.Abort()
				return
			}
			resp, err := authClient.ParseToken(c, token)
			if err != nil {
				apiresp.GinError(c, err)
				c.Abort()
				return
			}
			c.Set(constant.OpUserPlatform, constant.PlatformIDToName(int(resp.PlatformID)))
			c.Set(constant.OpUserID, resp.UserID)
			c.Next()
		}
	}
}

// Whitelist api not parse token
var Whitelist = []string{
	"/auth/get_admin_token",
	"/auth/parse_token",
	// Logto 统一认证：这些接口各自校验自己的凭据（Logto Token / Refresh Token / poll_secret），
	// 不能用 AIM Token 中间件统一解析，否则移动端带着 Logto Token 交换会被直接拒绝。
	"/auth/logto/exchange",
	"/auth/token/refresh",
	"/auth/qr/create",
	"/auth/qr/poll",
	"/auth/qr/cancel",
	// 需要 AIM Access Token 的接口：统一由 authn.requireAIM 校验 Authorization: Bearer，
	// 不走上面基于旧 token 头的 GinParseToken，否则会被拦截成「header must have token」。
	"/auth/qr/scan",
	"/auth/qr/confirm",
	"/auth/devices/",
	"/auth/logout",
	// 第五阶段：LiveKit Webhook 使用 LiveKit API Secret 签名的 JWT 验签，不解析 AIM 用户 token。
	"/rtc/webhook/",
}
