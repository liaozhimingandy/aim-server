package logto

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"sync"
	"time"

	"github.com/aim-im/aim-tools/errs"
)

// ErrUnknownKey 表示令牌的 kid 在 JWKS 中找不到（重新拉取后仍然找不到）。
var ErrUnknownKey = fmt.Errorf("logto: signing key not found in JWKS")

// jwksKey 是解析后的单个公钥。
type jwksKey struct {
	kid string
	alg string
	pub any
}

// jwksCache 实现 JWKS 缓存、过期刷新、未知 kid 重取与密钥轮换处理。
//
// 安全语义：
//   - 只有能从 JWKS 里拿到公钥并通过签名校验的令牌才被接受；
//   - 未知 kid 会触发一次重新拉取（带最小间隔，避免被恶意 kid 打成放大攻击），
//     重新拉取后仍找不到则直接拒绝；
//   - 拉取失败不会放行任何令牌，也不会清空已有公钥（避免 Logto 抖动导致全体登录失败）。
type jwksCache struct {
	mu          sync.RWMutex
	keys        map[string][]jwksKey
	fetchedAt   time.Time
	ttl         time.Duration
	minRefetch  time.Duration
	lastAttempt time.Time
	fetchMu     sync.Mutex
}

// keysFor 返回 kid 对应的候选公钥；缓存过期或 kid 未知时重新拉取。
func (c *Client) keysFor(ctx context.Context, kid string) ([]jwksKey, error) {
	c.jwks.mu.RLock()
	keys, fetchedAt := c.jwks.keys, c.jwks.fetchedAt
	c.jwks.mu.RUnlock()

	stale := keys == nil || time.Since(fetchedAt) > c.jwks.ttl
	if !stale {
		if candidates := keys[kid]; len(candidates) > 0 {
			return candidates, nil
		}
		// kid 未知：可能是 Logto 轮换了密钥，重取一次（带节流）。
		if time.Since(c.jwks.lastAttempt) < c.jwks.minRefetch {
			return nil, ErrUnknownKey
		}
	}

	if err := c.refreshJWKS(ctx); err != nil {
		if !stale && len(keys[kid]) > 0 {
			return keys[kid], nil
		}
		return nil, err
	}

	c.jwks.mu.RLock()
	defer c.jwks.mu.RUnlock()
	candidates := c.jwks.keys[kid]
	if len(candidates) == 0 {
		return nil, ErrUnknownKey
	}
	return candidates, nil
}

// refreshJWKS 从 Discovery 给出的 jwks_uri 拉取公钥集合。
// 同一时刻只允许一个协程拉取，其余等待结果（避免惊群）。
func (c *Client) refreshJWKS(ctx context.Context) error {
	c.jwks.fetchMu.Lock()
	defer c.jwks.fetchMu.Unlock()

	c.jwks.mu.RLock()
	fetchedAt := c.jwks.fetchedAt
	c.jwks.mu.RUnlock()
	if time.Since(fetchedAt) < c.jwks.minRefetch {
		return nil
	}
	c.jwks.mu.Lock()
	c.jwks.lastAttempt = time.Now()
	c.jwks.mu.Unlock()

	doc, err := c.Discover(ctx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, doc.JWKSURI, nil)
	if err != nil {
		return errs.WrapMsg(err, "logto: build jwks request")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return errs.WrapMsg(err, "logto: fetch jwks")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return errs.WrapMsg(fmt.Errorf("status=%d", resp.StatusCode), "logto: fetch jwks failed")
	}
	keys, err := parseJWKS(body)
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return errs.WrapMsg(fmt.Errorf("empty jwks"), "logto: jwks invalid")
	}
	c.jwks.mu.Lock()
	c.jwks.keys = keys
	c.jwks.fetchedAt = time.Now()
	c.jwks.mu.Unlock()
	return nil
}

type rawJWK struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	Use string `json:"use"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// parseJWKS 解析 JWKS，支持 RSA（RS*/PS*）与 EC（ES256/384/512）。
// 其他类型（含 oct/HMAC 对称密钥）一律忽略：绝不允许出现对称密钥导致 alg 混淆攻击。
func parseJWKS(body []byte) (map[string][]jwksKey, error) {
	var doc struct {
		Keys []rawJWK `json:"keys"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, errs.WrapMsg(err, "logto: decode jwks")
	}
	out := make(map[string][]jwksKey, len(doc.Keys))
	for _, k := range doc.Keys {
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		pub, err := k.publicKey()
		if err != nil || pub == nil {
			continue
		}
		out[k.Kid] = append(out[k.Kid], jwksKey{kid: k.Kid, alg: k.Alg, pub: pub})
	}
	return out, nil
}

func (k rawJWK) publicKey() (any, error) {
	switch k.Kty {
	case "RSA":
		n, err := b64ToBigInt(k.N)
		if err != nil {
			return nil, err
		}
		e, err := b64ToBigInt(k.E)
		if err != nil {
			return nil, err
		}
		return &rsa.PublicKey{N: n, E: int(e.Int64())}, nil
	case "EC":
		var curve elliptic.Curve
		switch k.Crv {
		case "P-256":
			curve = elliptic.P256()
		case "P-384":
			curve = elliptic.P384()
		case "P-521":
			curve = elliptic.P521()
		default:
			return nil, fmt.Errorf("unsupported curve %s", k.Crv)
		}
		x, err := b64ToBigInt(k.X)
		if err != nil {
			return nil, err
		}
		y, err := b64ToBigInt(k.Y)
		if err != nil {
			return nil, err
		}
		return &ecdsa.PublicKey{Curve: curve, X: x, Y: y}, nil
	default:
		return nil, fmt.Errorf("unsupported kty %s", k.Kty)
	}
}

func b64ToBigInt(s string) (*big.Int, error) {
	if s == "" {
		return nil, fmt.Errorf("empty value")
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, err
	}
	return new(big.Int).SetBytes(raw), nil
}
