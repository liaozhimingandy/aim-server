package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	pbThird "github.com/aim-im/aim-protocol/third"
	"github.com/gin-gonic/gin"
	"google.golang.org/grpc"
)

// fakeThirdClient 只实现 AccessURL，其余方法通过内嵌接口占位。
type fakeThirdClient struct {
	pbThird.ThirdClient
	calls  int
	lastCh string
	url    string
	err    error
}

func (f *fakeThirdClient) AccessURL(_ context.Context, req *pbThird.AccessURLReq, _ ...grpc.CallOption) (*pbThird.AccessURLResp, error) {
	f.calls++
	f.lastCh = req.Name
	if f.err != nil {
		return nil, f.err
	}
	return &pbThird.AccessURLResp{Url: f.url}, nil
}

func newObjectRedirectRouter(client *fakeThirdClient) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := NewThirdApi(client, "")
	r.GET("/object/*name", api.ObjectRedirect)
	return r
}

func doGet(r *gin.Engine, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w
}

func TestObjectRedirectTrailingSlashReturns404WithoutRPC(t *testing.T) {
	client := &fakeThirdClient{url: "https://file.example/x.png"}
	r := newObjectRedirectRouter(client)

	w := doGet(r, "/object/aim/chat/2026/12/25/x.png/")
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404, body=%s", w.Code, w.Body.String())
	}
	// 尾斜杠的 key 一定取不到对象，不应该再去打一次 RPC（也会把错误变成 5xx）。
	if client.calls != 0 {
		t.Fatalf("AccessURL called %d times, want 0", client.calls)
	}
}

func TestObjectRedirectEmptyNameAfterTrimIsBadRequest(t *testing.T) {
	client := &fakeThirdClient{url: "https://file.example/x.png"}
	r := newObjectRedirectRouter(client)

	w := doGet(r, "/object/")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400, body=%s", w.Code, w.Body.String())
	}
	if client.calls != 0 {
		t.Fatalf("AccessURL called %d times, want 0", client.calls)
	}
}

func TestObjectRedirectStripsLeadingSlashAndRedirects(t *testing.T) {
	client := &fakeThirdClient{url: "https://file.example/x.png"}
	r := newObjectRedirectRouter(client)

	w := doGet(r, "/object//aim/chat/2026/12/25/x.png")
	if w.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302, body=%s", w.Code, w.Body.String())
	}
	if client.lastCh != "aim/chat/2026/12/25/x.png" {
		t.Fatalf("name = %q, want leading slash stripped", client.lastCh)
	}
	if got := w.Header().Get("Location"); got != "https://file.example/x.png" {
		t.Fatalf("Location = %q", got)
	}
}
