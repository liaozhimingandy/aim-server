package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func newTestHealthAPI(checks ...healthCheck) *HealthApi {
	return &HealthApi{
		service:   "aim-api",
		version:   "v27.0.0-beta",
		startedAt: time.Now().Add(-90 * time.Second),
		checks:    checks,
	}
}

func okProbe(_ context.Context) error { return nil }

func runRequest(r *gin.Engine, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	r.ServeHTTP(w, req)
	return w
}

func TestHealthzReturnsOKWithoutDependencies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// 存活探针不查任何依赖：即使所有依赖都挂了，也必须返回 200。
	h := newTestHealthAPI(healthCheck{name: "postgres", probe: func(context.Context) error {
		return errors.New("postgres down")
	}})
	r := gin.New()
	r.GET("/healthz", h.Healthz)

	w := runRequest(r, "/healthz")
	if w.Code != http.StatusOK {
		t.Fatalf("healthz status = %d, want 200", w.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body["status"] != "ok" {
		t.Fatalf("status = %v, want ok", body["status"])
	}
	if body["version"] != "v27.0.0-beta" {
		t.Fatalf("version = %v", body["version"])
	}
	if uptime, _ := body["uptimeSeconds"].(float64); uptime < 90 {
		t.Fatalf("uptimeSeconds = %v, want >= 90", body["uptimeSeconds"])
	}
}

func TestReadyzAllChecksPass(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := newTestHealthAPI(
		healthCheck{name: "postgres", probe: okProbe},
		healthCheck{name: "redis", probe: okProbe},
		healthCheck{name: "objectStorage", probe: okProbe},
	)
	r := gin.New()
	r.GET("/readyz", h.Readyz)

	w := runRequest(r, "/readyz")
	if w.Code != http.StatusOK {
		t.Fatalf("readyz status = %d, want 200, body=%s", w.Code, w.Body.String())
	}
	var body struct {
		Status string                       `json:"status"`
		Checks map[string]healthCheckResult `json:"checks"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Status != "ok" {
		t.Fatalf("status = %q, want ok", body.Status)
	}
	if len(body.Checks) != 3 {
		t.Fatalf("checks = %d, want 3", len(body.Checks))
	}
	for name, res := range body.Checks {
		if res.Status != "ok" {
			t.Fatalf("check %s status = %q, want ok", name, res.Status)
		}
	}
}

func TestReadyzFailingDependencyReturns503WithReason(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := newTestHealthAPI(
		healthCheck{name: "postgres", probe: okProbe},
		healthCheck{name: "redis", probe: func(context.Context) error {
			return errors.New("dial tcp 127.0.0.1:16379: connect: connection refused")
		}},
	)
	r := gin.New()
	r.GET("/readyz", h.Readyz)

	w := runRequest(r, "/readyz")
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz status = %d, want 503", w.Code)
	}
	var body struct {
		Status string                       `json:"status"`
		Checks map[string]healthCheckResult `json:"checks"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Status != "fail" {
		t.Fatalf("status = %q, want fail", body.Status)
	}
	// 失败时仍要给出全部依赖的结果，便于一眼看出是哪个依赖挂了。
	if body.Checks["postgres"].Status != "ok" {
		t.Fatalf("postgres should still be reported ok: %+v", body.Checks["postgres"])
	}
	redisRes := body.Checks["redis"]
	if redisRes.Status != "fail" {
		t.Fatalf("redis status = %q, want fail", redisRes.Status)
	}
	if redisRes.Error == "" {
		t.Fatal("redis error message should not be empty")
	}
}

func TestReadyzProbeIsBoundedByTimeout(t *testing.T) {
	gin.SetMode(gin.TestMode)
	slow := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	h := newTestHealthAPI(healthCheck{name: "postgres", probe: slow})
	r := gin.New()
	r.GET("/readyz", h.Readyz)

	start := time.Now()
	w := runRequest(r, "/readyz")
	elapsed := time.Since(start)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz status = %d, want 503", w.Code)
	}
	// 单个探针必须被 healthProbeTimeout 截断，不能把监控请求拖死。
	if elapsed > healthProbeTimeout+time.Second {
		t.Fatalf("readyz took %v, want <= %v", elapsed, healthProbeTimeout+time.Second)
	}
}

func TestHealthEndpointsBypassTokenMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := newTestHealthAPI(healthCheck{name: "postgres", probe: okProbe})
	r := gin.New()
	// 真实中间件链里的 token 校验：GET 请求（除 /qr/ 外）不需要 token 头，
	// 所以监控端点可以直接被外部探针调用。
	r.Use(GinParseToken(nil))
	r.GET("/healthz", h.Healthz)
	r.GET("/readyz", h.Readyz)

	for _, path := range []string{"/healthz", "/readyz"} {
		w := runRequest(r, path)
		if w.Code != http.StatusOK {
			t.Fatalf("%s status = %d, want 200 without token, body=%s", path, w.Code, w.Body.String())
		}
	}
}
