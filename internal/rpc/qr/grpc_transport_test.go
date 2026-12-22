package qr_test

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"testing"

	"aim/aim-server/internal/api"
	"aim/aim-server/internal/rpc/qr"
	"aim/aim-server/pkg/common/servererrs"

	"github.com/aim-im/aim-protocol/constant"
	pbqr "github.com/aim-im/aim-protocol/qr"
	"github.com/aim-im/aim-tools/mw"
	"github.com/gin-gonic/gin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// TestGRPCQRModuleFlow 验证 HTTP 网关 -> gRPC Client -> aim-rpc-qr Server -> Service/PostgreSQL 的完整链路，
// 包括操作人 metadata 透传、业务错误码透传和 JSON 契约保持不变。
func TestGRPCQRModuleFlow(t *testing.T) {
	env := newTestEnv(t)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	server := grpc.NewServer(mw.GrpcServer())
	pbqr.RegisterQRServer(server, qr.NewServer(env.svc))
	go func() {
		_ = server.Serve(listener)
	}()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
	})

	conn, err := grpc.NewClient(listener.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()), mw.GrpcClient())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(constant.OperationID, "qr-grpc-test-op")
		c.Set(constant.OpUserPlatform, "web")
		if u := c.GetHeader("X-Test-User"); u != "" {
			c.Set(constant.OpUserID, u)
		}
		c.Next()
	})
	qrAPI := api.NewQRApi(pbqr.NewQRClient(conn))
	qg := router.Group("/qr")
	qg.POST("/friend/create", qrAPI.CreateFriendInvite)
	qg.POST("/friend/refresh", qrAPI.RefreshFriendInvite)
	qg.POST("/group/create", qrAPI.CreateGroupInvite)
	qg.POST("/resolve", qrAPI.ResolveInvite)
	qg.POST("/friend/accept", qrAPI.AcceptFriendInvite)
	qg.POST("/group/accept", qrAPI.AcceptGroupInvite)
	qg.POST("/revoke", qrAPI.RevokeInvite)
	qg.GET("/list", qrAPI.GetInviteList)

	create := doJSON(t, router, http.MethodPost, "/qr/friend/create", "alice", "")
	if create.ErrCode != 0 {
		t.Fatalf("create friend failed: %+v", create)
	}
	var created qr.CreateInviteResult
	if err := json.Unmarshal(create.Data, &created); err != nil {
		t.Fatalf("decode create data: %v data=%s", err, create.Data)
	}
	if created.Token == "" || created.URI == "" || created.Invite == nil || created.Invite.CreatorUserID != "alice" {
		t.Fatalf("unexpected created invite: %+v", created)
	}

	resolve := doJSON(t, router, http.MethodPost, "/qr/resolve", "bob", fmt.Sprintf(`{"uri":%q}`, created.URI))
	if resolve.ErrCode != 0 {
		t.Fatalf("resolve failed: %+v", resolve)
	}
	var resolved qr.ResolveResult
	if err := json.Unmarshal(resolve.Data, &resolved); err != nil {
		t.Fatalf("decode resolve data: %v data=%s", err, resolve.Data)
	}
	if resolved.User == nil || resolved.User.Nickname != "Alice" || resolved.InviteType != 1 {
		t.Fatalf("unexpected resolve result: %+v", resolved)
	}

	accept := doJSON(t, router, http.MethodPost, "/qr/friend/accept", "bob", fmt.Sprintf(`{"token":%q,"req_msg":"hello"}`, created.Token))
	if accept.ErrCode != 0 {
		t.Fatalf("accept failed: %+v", accept)
	}
	var accepted qr.AcceptFriendInviteResult
	if err := json.Unmarshal(accept.Data, &accepted); err != nil {
		t.Fatalf("decode accept data: %v data=%s", err, accept.Data)
	}
	if accepted.Status != "applied" || accepted.TargetUserID != "alice" {
		t.Fatalf("unexpected accept result: %+v", accepted)
	}

	dup := doJSON(t, router, http.MethodPost, "/qr/friend/accept", "bob", fmt.Sprintf(`{"token":%q}`, created.Token))
	if dup.ErrCode != servererrs.InviteFriendRequestExistsError {
		t.Fatalf("duplicate accept errCode=%d, want %d", dup.ErrCode, servererrs.InviteFriendRequestExistsError)
	}

	list := doJSON(t, router, http.MethodGet, "/qr/list?page=1&page_size=10&invite_type=1", "alice", "")
	if list.ErrCode != 0 {
		t.Fatalf("list failed: %+v", list)
	}
	var listData struct {
		Total int64         `json:"total"`
		List  []interface{} `json:"list"`
	}
	if err := json.Unmarshal(list.Data, &listData); err != nil {
		t.Fatalf("decode list data: %v data=%s", err, list.Data)
	}
	if listData.Total != 1 || len(listData.List) != 1 {
		t.Fatalf("unexpected list: %+v", listData)
	}

	env.groups.addGroup("g-grpc", "gRPC Group", constant.Directly, "alice")
	env.friends.users["carol"] = &qr.UserProfile{UserID: "carol", Nickname: "Carol"}
	groupCreate := doJSON(t, router, http.MethodPost, "/qr/group/create", "alice", `{"group_id":"g-grpc","usage_limit":1}`)
	if groupCreate.ErrCode != 0 {
		t.Fatalf("create group invite failed: %+v", groupCreate)
	}
	var groupCreated qr.CreateInviteResult
	if err := json.Unmarshal(groupCreate.Data, &groupCreated); err != nil {
		t.Fatalf("decode group create data: %v data=%s", err, groupCreate.Data)
	}
	groupAccept := doJSON(t, router, http.MethodPost, "/qr/group/accept", "carol", fmt.Sprintf(`{"token":%q}`, groupCreated.Token))
	if groupAccept.ErrCode != 0 {
		t.Fatalf("accept group failed: %+v", groupAccept)
	}
	var groupAccepted qr.AcceptGroupInviteResult
	if err := json.Unmarshal(groupAccept.Data, &groupAccepted); err != nil {
		t.Fatalf("decode group accept: %v data=%s", err, groupAccept.Data)
	}
	if groupAccepted.Status != "joined" || groupAccepted.GroupID != "g-grpc" {
		t.Fatalf("unexpected group accept: %+v", groupAccepted)
	}
	if !env.groups.IsMemberJoined("g-grpc", "carol") {
		t.Fatalf("carol should be a member of g-grpc after accept")
	}

	revoke := doJSON(t, router, http.MethodPost, "/qr/revoke", "alice", fmt.Sprintf(`{"invite_id":%d}`, groupCreated.Invite.ID))
	if revoke.ErrCode != 0 {
		t.Fatalf("revoke failed: %+v", revoke)
	}
	afterRevoke := doJSON(t, router, http.MethodPost, "/qr/resolve", "carol", fmt.Sprintf(`{"token":%q}`, groupCreated.Token))
	if afterRevoke.ErrCode != servererrs.InviteRevokedError {
		t.Fatalf("revoked resolve errCode=%d, want %d", afterRevoke.ErrCode, servererrs.InviteRevokedError)
	}
}
