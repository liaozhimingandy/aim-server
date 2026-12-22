package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"aim/aim-server/pkg/rpcli"

	pbAuth "github.com/aim-im/aim-protocol/auth"
	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-tools/mcontext"
	"github.com/aim-im/aim-tools/mw"
	"github.com/gin-gonic/gin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

type fakeParseTokenAuthServer struct {
	pbAuth.UnimplementedAuthServer
	gotOperationID string
}

func (f *fakeParseTokenAuthServer) ParseToken(ctx context.Context, req *pbAuth.ParseTokenReq) (*pbAuth.ParseTokenResp, error) {
	f.gotOperationID = mcontext.GetOperationID(ctx)
	return &pbAuth.ParseTokenResp{UserID: "u1", PlatformID: 2}, nil
}

func TestGinParseTokenQRGetInjectsOperationID(t *testing.T) {
	listener := bufconn.Listen(1024 * 1024)
	fakeAuth := &fakeParseTokenAuthServer{}
	server := grpc.NewServer(mw.GrpcServer())
	pbAuth.RegisterAuthServer(server, fakeAuth)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
	})

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		mw.GrpcClient(),
	)
	if err != nil {
		t.Fatalf("dial auth: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(ginParseOperationIDSkipWebhook(), GinParseToken(rpcli.NewAuthClient(conn)))
	router.GET("/qr/list", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"operationID": c.GetString(constant.OperationID),
			"userID":      c.GetString(constant.OpUserID),
		})
	})

	req := httptest.NewRequest(http.MethodGet, "/qr/list?page=1&page_size=10", nil)
	req.Header.Set(constant.Token, "test-token")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v body=%s", err, recorder.Body.String())
	}
	if body["operationID"] == "" {
		t.Fatalf("GET /qr/ must inject operationID, got %+v", body)
	}
	if body["userID"] != "u1" {
		t.Fatalf("userID=%q, want u1", body["userID"])
	}
	if fakeAuth.gotOperationID == "" {
		t.Fatalf("auth ParseToken rpc must receive operationID metadata")
	}
}
