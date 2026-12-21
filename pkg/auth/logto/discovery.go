// Package logto 负责 AIM Server 侧对 Logto 的信任建立：
// OIDC Discovery、JWKS 缓存与轮换、Access Token 严格校验。
//
// 设计原则：
//   - 所有端点来自 Discovery 文档，配置里只允许出现 issuer 与服务间凭据，绝不硬编码/猜测端点；
//   - 校验失败一律 fail closed，不存在「Logto 挂了就放行」的分支；
//   - 不信任客户端传来的任何平台/身份字段，身份只来源于 Logto 返回并被服务端验证过的令牌。
package logto

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/aim-im/aim-tools/errs"
)

// Discovery 是 OIDC Discovery 文档中 AIM 需要的字段。
type Discovery struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	UserinfoEndpoint      string   `json:"userinfo_endpoint"`
	JWKSURI               string   `json:"jwks_uri"`
	EndSessionEndpoint    string   `json:"end_session_endpoint"`
	IDTokenAlgs           []string `json:"id_token_signing_alg_values_supported"`
	CodeChallengeMethods  []string `json:"code_challenge_methods_supported"`
}

// discoveryCache 缓存 Discovery 文档，避免每个请求都打 Logto。
type discoveryCache struct {
	mu        sync.RWMutex
	doc       *Discovery
	fetchedAt time.Time
	ttl       time.Duration
	inflight  sync.Mutex
}

// Discover 返回 Discovery 文档；缓存过期后重新拉取。
// Logto 不可达时：若手上还有历史文档则降级使用（只影响读端点），
// 若从未成功拉取过则直接失败（fail closed）。
func (c *Client) Discover(ctx context.Context) (*Discovery, error) {
	c.discovery.mu.RLock()
	doc, fetchedAt := c.discovery.doc, c.discovery.fetchedAt
	c.discovery.mu.RUnlock()
	if doc != nil && time.Since(fetchedAt) < c.discovery.ttl {
		return doc, nil
	}

	c.discovery.inflight.Lock()
	defer c.discovery.inflight.Unlock()
	// 双重检查：等锁期间可能已被别的协程刷新。
	c.discovery.mu.RLock()
	doc, fetchedAt = c.discovery.doc, c.discovery.fetchedAt
	c.discovery.mu.RUnlock()
	if doc != nil && time.Since(fetchedAt) < c.discovery.ttl {
		return doc, nil
	}

	url := strings.TrimSuffix(c.cfg.Issuer, "/") + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, errs.WrapMsg(err, "logto: build discovery request")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		if doc != nil {
			return doc, nil // 降级：只读配置，验签仍需 JWKS
		}
		return nil, errs.WrapMsg(err, "logto: discovery unreachable")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		if doc != nil {
			return doc, nil
		}
		return nil, errs.WrapMsg(fmt.Errorf("status=%d body=%s", resp.StatusCode, truncate(string(body), 256)),
			"logto: discovery failed")
	}
	var d Discovery
	if err := json.Unmarshal(body, &d); err != nil {
		return nil, errs.WrapMsg(err, "logto: decode discovery")
	}
	if d.Issuer == "" || d.JWKSURI == "" {
		return nil, errs.WrapMsg(fmt.Errorf("discovery missing issuer/jwks_uri"),
			"logto: discovery document invalid")
	}
	if d.Issuer != strings.TrimSuffix(c.cfg.Issuer, "/") {
		// Logto 多租户部署下 issuer 可能带 /oidc 后缀，此时以文档为准，但必须与配置同源。
		if !strings.HasPrefix(d.Issuer, strings.TrimSuffix(c.cfg.Issuer, "/")) {
			return nil, errs.WrapMsg(fmt.Errorf("issuer=%s endpoint=%s", d.Issuer, c.cfg.Issuer),
				"logto: issuer mismatch with configured endpoint")
		}
	}
	c.discovery.mu.Lock()
	c.discovery.doc, c.discovery.fetchedAt = &d, time.Now()
	c.discovery.mu.Unlock()
	return &d, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
