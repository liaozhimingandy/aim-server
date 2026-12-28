package api

// 平台运营指标接口的授权回归：修复前 /statistics/* 既不要求 token 也不判管理员。
// 这里直接测中间件语义，避免依赖 auth RPC（那需要真实 token 服务）。

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aim-im/aim-protocol/constant"
	"github.com/gin-gonic/gin"
)

func TestGinRequireAdmin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const adminID = "u_admin_stats"
	mw := ginRequireAdmin([]string{adminID})

	cases := []struct {
		name    string
		opUser  string
		want    int
		reached bool
	}{
		{name: "admin passes", opUser: adminID, want: http.StatusOK, reached: true},
		{name: "normal user rejected", opUser: "u_normal", want: http.StatusOK, reached: false},
		{name: "anonymous rejected", opUser: "", want: http.StatusOK, reached: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reached := false
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/statistics/user/register", nil)
			if tc.opUser != "" {
				c.Set(constant.OpUserID, tc.opUser)
			}
			c.Set(constant.OperationID, "op-test")

			mw(c)
			if !c.IsAborted() {
				c.Next()
				reached = true
				c.JSON(http.StatusOK, gin.H{"ok": true})
			}
			if reached != tc.reached {
				t.Fatalf("handler reached = %v, want %v", reached, tc.reached)
			}
			// 被拒绝时必须已经写出纠错响应体，而不是静默放行成 200 空体。
			if !tc.reached && w.Body.Len() == 0 {
				t.Fatalf("rejected request produced empty body: %s", w.Body.String())
			}
		})
	}
}