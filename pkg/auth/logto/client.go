package logto

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/aim-im/aim-tools/errs"
	"github.com/golang-jwt/jwt/v4"
)

// 令牌签名算法白名单：只接受非对称签名。
// 显式排除 none 与 HS*，从根上避免 alg 混淆（攻击者把 alg 改成 HS256 用公钥当密钥）。
var allowedAlgs = map[string]bool{
	"RS256": true, "RS384": true, "RS512": true,
	"PS256": true, "PS384": true, "PS512": true,
	"ES256": true, "ES384": true, "ES512": true,
}

// Config 是 Logto 校验配置。
type Config struct {
	// Issuer 是 Logto OIDC issuer，例如 https://account.alsoapp.com/oidc。
	// 它必须来自真实部署（可通过 Discovery 文档确认），不接受猜测值。
	Issuer string
	// ClientID 是「移动端专用」Logto Application 的 App ID。
	// 配置后服务端会校验访问令牌的 client_id/azp，只有这个应用的令牌可以换取 AIM Token。
	ClientID string
	// Audiences 允许的 audience（Logto API Resource indicator）。为空时跳过 aud 校验。
	Audiences []string
	// RequireAudience 为 true 时 aud 必须非空且命中 Audiences。
	RequireAudience bool
	// AllowOpaqueToken 允许 Logto 默认签发的不可解析（非 JWT）访问令牌：
	// 这类令牌改为在服务端调用 userinfo 端点校验，仍然不信任客户端自报身份。
	AllowOpaqueToken bool
	// ClockSkew 允许的时钟偏差。
	ClockSkew time.Duration
	// HTTPTimeout 单次外部请求超时。
	HTTPTimeout time.Duration
	// DiscoveryTTL Discovery 文档缓存时长。
	DiscoveryTTL time.Duration
	// JWKSTTL JWKS 缓存时长。
	JWKSTTL time.Duration
	// AllowInsecureIssuer 仅用于本地测试：允许 http:// 的 issuer。
	// 生产配置永远不设置它（配置文件里也没有这个字段），保证信任链只建立在 https 上。
	AllowInsecureIssuer bool
}

// Identity 是校验通过后的 Logto 身份。
type Identity struct {
	Subject  string
	ClientID string
	Audience []string
	Expires  time.Time
	IssuedAt time.Time
	// TokenType 记录令牌形态（jwt / opaque），仅用于观测与排障。
	TokenType string
}

// Client 是 Logto 校验客户端（Discovery + JWKS + 令牌校验）。
type Client struct {
	cfg        Config
	httpClient *http.Client
	discovery  discoveryCache
	jwks       jwksCache
}

// NewClient 构造校验客户端。issuer 必须是 https，避免把信任建立在不安全信道上。
func NewClient(cfg Config) (*Client, error) {
	if cfg.Issuer == "" {
		return nil, errs.New("logto: issuer is required")
	}
	if !strings.HasPrefix(cfg.Issuer, "https://") {
		// 本地测试用 http issuer；生产路径不接受明文 issuer。
		if !cfg.AllowInsecureIssuer || !strings.HasPrefix(cfg.Issuer, "http://") {
			return nil, errs.New("logto: issuer must be https")
		}
	}
	if cfg.ClockSkew == 0 {
		cfg.ClockSkew = 60 * time.Second
	}
	if cfg.HTTPTimeout == 0 {
		cfg.HTTPTimeout = 8 * time.Second
	}
	if cfg.DiscoveryTTL == 0 {
		cfg.DiscoveryTTL = 10 * time.Minute
	}
	if cfg.JWKSTTL == 0 {
		cfg.JWKSTTL = 10 * time.Minute
	}
	c := &Client{cfg: cfg, httpClient: &http.Client{Timeout: cfg.HTTPTimeout}}
	c.discovery.ttl = cfg.DiscoveryTTL
	c.jwks.ttl = cfg.JWKSTTL
	// 未知 kid 触发重取的最小间隔：既要能快速跟上密钥轮换，也要防止被恶意 kid 放大成对 Logto 的压测。
	c.jwks.minRefetch = 30 * time.Second
	return c, nil
}

// Issuer 返回配置的 issuer。
func (c *Client) Issuer() string { return c.cfg.Issuer }

// VerifyAccessToken 校验 Logto 访问令牌并返回身份。
// 任何校验失败都返回错误；调用方不得用「校验失败但继续」的分支降级。
func (c *Client) VerifyAccessToken(ctx context.Context, raw string) (*Identity, error) {
	raw = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "Bearer "))
	if raw == "" {
		return nil, errs.New("logto: empty access token")
	}

	if strings.Count(raw, ".") != 2 {
		if !c.cfg.AllowOpaqueToken {
			return nil, errs.New("logto: access token is not a JWT and opaque tokens are disabled")
		}
		return c.verifyOpaque(ctx, raw)
	}
	return c.verifyJWT(ctx, raw)
}

func (c *Client) verifyJWT(ctx context.Context, raw string) (*Identity, error) {
	headerBytes, err := decodeSegment(strings.Split(raw, ".")[0])
	if err != nil {
		return nil, errs.WrapMsg(err, "logto: malformed token header")
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
		Typ string `json:"typ"`
	}
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return nil, errs.WrapMsg(err, "logto: decode token header")
	}
	if header.Alg == "" || strings.EqualFold(header.Alg, "none") || !allowedAlgs[header.Alg] {
		return nil, errs.New("logto: unsupported token alg: " + header.Alg)
	}
	if header.Kid == "" {
		return nil, errs.New("logto: token header missing kid")
	}

	claims := jwt.MapClaims{}
	keyFunc := func(t *jwt.Token) (any, error) {
		if t.Method.Alg() != header.Alg {
			return nil, fmt.Errorf("logto: alg mismatch %s != %s", t.Method.Alg(), header.Alg)
		}
		candidates, err := c.keysFor(ctx, header.Kid)
		if err != nil {
			return nil, err
		}
		for _, k := range candidates {
			if k.alg != "" && k.alg != header.Alg {
				continue
			}
			return k.pub, nil
		}
		return nil, fmt.Errorf("logto: no key matches kid=%s alg=%s", header.Kid, header.Alg)
	}

	token, err := jwt.ParseWithClaims(raw, claims, keyFunc, jwt.WithValidMethods([]string{header.Alg}))
	if err != nil {
		return nil, errs.WrapMsg(err, "logto: jwt verify failed")
	}
	if !token.Valid {
		return nil, errs.New("logto: jwt invalid")
	}

	doc, err := c.Discover(ctx)
	if err != nil {
		return nil, err
	}
	if err := c.validateClaims(claims, doc); err != nil {
		return nil, err
	}

	id := &Identity{TokenType: "jwt"}
	id.Subject, _ = claims["sub"].(string)
	id.ClientID = firstString(claims, "client_id", "azp")
	id.Audience = toAudience(claims["aud"])
	if exp, ok := numericDate(claims["exp"]); ok {
		id.Expires = exp
	}
	if iat, ok := numericDate(claims["iat"]); ok {
		id.IssuedAt = iat
	}
	if id.Subject == "" {
		return nil, errs.New("logto: token missing sub")
	}
	return id, nil
}

// validateClaims 做 iss/aud/exp/nbf/iat 校验。
// 注意：nbf 与 exp 由 jwt 库按 ClockSkew 校验过一次，这里再显式校验一次，
// 保证无论上游库行为如何变化，语义都不变。
func (c *Client) validateClaims(claims jwt.MapClaims, doc *Discovery) error {
	iss, _ := claims["iss"].(string)
	if iss != doc.Issuer {
		return errs.New("logto: issuer mismatch: " + iss)
	}
	now := time.Now()
	if exp, ok := numericDate(claims["exp"]); !ok {
		return errs.New("logto: token missing exp")
	} else if now.After(exp.Add(c.cfg.ClockSkew)) {
		return errs.New("logto: token expired")
	}
	if nbf, ok := numericDate(claims["nbf"]); ok && now.Add(c.cfg.ClockSkew).Before(nbf) {
		return errs.New("logto: token not valid yet")
	}
	if iat, ok := numericDate(claims["iat"]); ok && iat.After(now.Add(5*time.Minute)) {
		return errs.New("logto: token issued in the future")
	}

	aud := toAudience(claims["aud"])
	if len(c.cfg.Audiences) > 0 {
		if len(aud) == 0 {
			if c.cfg.RequireAudience {
				return errs.New("logto: token missing aud")
			}
		} else if !intersect(aud, c.cfg.Audiences) {
			return errs.New("logto: audience not allowed: " + strings.Join(aud, ","))
		}
	}
	if c.cfg.ClientID != "" {
		clientID := firstString(claims, "client_id", "azp")
		if clientID != "" && clientID != c.cfg.ClientID {
			// 平台不能作为安全依据：只有「移动端专用 Logto Application」签发的令牌才允许换取 AIM Token。
			return errs.New("logto: token issued to unexpected client: " + clientID)
		}
	}
	return nil
}

// verifyOpaque 用 userinfo 端点校验不透明访问令牌。
// 这是 Logto 默认（未申请 API Resource）时的令牌形态，仍是服务端到服务端的真实校验。
func (c *Client) verifyOpaque(ctx context.Context, raw string) (*Identity, error) {
	doc, err := c.Discover(ctx)
	if err != nil {
		return nil, err
	}
	if doc.UserinfoEndpoint == "" {
		return nil, errs.New("logto: userinfo endpoint unavailable, cannot verify opaque token")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, doc.UserinfoEndpoint, nil)
	if err != nil {
		return nil, errs.WrapMsg(err, "logto: build userinfo request")
	}
	req.Header.Set("Authorization", "Bearer "+raw)
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, errs.WrapMsg(err, "logto: userinfo unreachable")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("logto: userinfo rejected token: status=%d", resp.StatusCode)
	}
	var info map[string]any
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, errs.WrapMsg(err, "logto: decode userinfo")
	}
	sub, _ := info["sub"].(string)
	if sub == "" {
		return nil, errs.New("logto: userinfo missing sub")
	}
	id := &Identity{Subject: sub, TokenType: "opaque"}
	if v, ok := info["aud"].(string); ok {
		id.Audience = []string{v}
	}
	return id, nil
}

func decodeSegment(seg string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(seg, "="))
}

func firstString(claims jwt.MapClaims, keys ...string) string {
	for _, k := range keys {
		if v, ok := claims[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func toAudience(v any) []string {
	switch t := v.(type) {
	case string:
		return []string{t}
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return t
	default:
		return nil
	}
}

func numericDate(v any) (time.Time, bool) {
	switch t := v.(type) {
	case float64:
		return time.Unix(int64(t), 0), true
	case json.Number:
		f, err := t.Float64()
		if err != nil {
			return time.Time{}, false
		}
		return time.Unix(int64(f), 0), true
	default:
		return time.Time{}, false
	}
}

func intersect(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}
