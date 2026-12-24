package api

// Integration test for the sticker object-storage path: it needs a real PostgreSQL (with the
// sticker tables) and a real RustFS. It is skipped unless AIM_STICKER_IT=1 so that a plain
// `go test ./...` on a machine without infrastructure stays green.
//
//	$env:AIM_STICKER_IT='1'
//	$env:POSTGRES_HOST / PORT / DATABASE / USERNAME / PASSWORD   -> test database ONLY
//	$env:AIM_STICKER_IT_S3_ENDPOINT=http://127.0.0.1:10005
//	$env:AIM_STICKER_IT_S3_PUBLIC=https://file.aim.alsoapp.com
//	$env:AIM_STICKER_IT_S3_ACCESS_KEY / _SECRET_KEY
//	$env:AIM_STICKER_IT_CA=<pem>  (optional: enables real HTTPS fetch through the file domain)
//	$env:AIM_STICKER_IT_DIAL=127.0.0.1:443  (where file.aim.alsoapp.com should be dialed)

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aim/aim-server/pkg/common/config"
	"aim/aim-server/pkg/stickerlibrary"

	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-tools/mcontext"
	"github.com/gin-gonic/gin"
)

func stickerITEnv(t *testing.T, key string) string {
	t.Helper()
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		t.Fatalf("missing env %s", key)
	}
	return v
}

func stickerITConfig(t *testing.T) *Config {
	t.Helper()
	if os.Getenv("AIM_STICKER_IT") != "1" {
		t.Skip("set AIM_STICKER_IT=1 to run the sticker object-storage integration test")
	}
	port, err := strconv.Atoi(stickerITEnv(t, "POSTGRES_PORT"))
	if err != nil {
		t.Fatalf("POSTGRES_PORT: %v", err)
	}
	return &Config{
		Share: config.Share{Secret: "sticker-it-secret"},
		Postgres: config.Postgres{
			Enable:   true,
			Host:     stickerITEnv(t, "POSTGRES_HOST"),
			Port:     port,
			Database: stickerITEnv(t, "POSTGRES_DATABASE"),
			Username: stickerITEnv(t, "POSTGRES_USERNAME"),
			Password: os.Getenv("POSTGRES_PASSWORD"),
			SSLMode:  "disable",
		},
		ObjectStorage: config.ObjectStorage{
			Provider:        "rustfs",
			Endpoint:        stickerITEnv(t, "AIM_STICKER_IT_S3_ENDPOINT"),
			PublicEndpoint:  stickerITEnv(t, "AIM_STICKER_IT_S3_PUBLIC"),
			Region:          "us-east-1",
			Bucket:          "aim",
			AccessKeyID:     stickerITEnv(t, "AIM_STICKER_IT_S3_ACCESS_KEY"),
			SecretAccessKey: stickerITEnv(t, "AIM_STICKER_IT_S3_SECRET_KEY"),
			ForcePathStyle:  true,
		},
	}
}

func newStickerITApi(t *testing.T) *StickerApi {
	t.Helper()
	gin.SetMode(gin.TestMode)
	api := NewStickerApi(context.Background(), stickerITConfig(t))
	if api.objects == nil {
		t.Fatal("sticker object storage was not wired (check AIM_STICKER_IT_S3_*)")
	}
	if api.db == nil || api.db.Pool == nil {
		t.Fatal("sticker database was not wired (check POSTGRES_*)")
	}
	return api
}

// stickerITCall invokes a handler the same way the router would, with an authenticated user.
func stickerITCall(api func(*gin.Context), method, target, body string, params gin.Params) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req = req.WithContext(mcontext.SetOpUserID(req.Context(), "sticker_it_user"))
	c.Request = req
	// Mirror the auth middleware, which stores identity via c.Set.
	c.Set(constant.OpUserID, "sticker_it_user")
	c.Params = params
	api(c)
	return rec
}

func stickerITData(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var env struct {
		ErrCode int            `json:"errCode"`
		ErrMsg  string         `json:"errMsg"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	if env.ErrCode != 0 {
		t.Fatalf("api error %d: %s", env.ErrCode, env.ErrMsg)
	}
	return env.Data
}

// assertNoInternalEndpoint fails when a client-visible URL leaks infrastructure details.
func assertNoInternalEndpoint(t *testing.T, label, u string) {
	t.Helper()
	for _, bad := range []string{"host.docker.internal", "rustfs", "127.0.0.1", "localhost", "192.168.", "172.2", "10.0.", ":9000", ":10005"} {
		if strings.Contains(u, bad) {
			t.Fatalf("%s leaks internal detail %q: %s", label, bad, u)
		}
	}
}

func stickerITHTTPClient(t *testing.T) *http.Client {
	t.Helper()
	caPath := strings.TrimSpace(os.Getenv("AIM_STICKER_IT_CA"))
	if caPath == "" {
		return nil
	}
	pem, err := os.ReadFile(caPath)
	if err != nil {
		t.Fatalf("read CA: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		t.Fatal("CA pem contained no certificate")
	}
	dialAddr := os.Getenv("AIM_STICKER_IT_DIAL")
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
	}
	if dialAddr != "" {
		// Keep the Host header / SNI as the public domain but connect to the local nginx.
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, dialAddr)
		}
	}
	return &http.Client{Transport: tr, Timeout: 20 * time.Second}
}

// TestStickerAssetURLServedOverFileDomainIT asserts that a migrated official asset resolves to a
// file-domain URL whose bytes are actually retrievable and identical to the embedded original.
func TestStickerAssetURLServedOverFileDomainIT(t *testing.T) {
	api := newStickerITApi(t)
	ctx := context.Background()

	var assetID, objectKey string
	err := api.db.Pool.QueryRow(ctx,
		`select asset_id, coalesce(object_key,'') from im_sticker_sticker where coalesce(object_key,'')<>'' order by asset_id limit 1`).
		Scan(&assetID, &objectKey)
	if err != nil {
		t.Fatalf("no migrated sticker asset found; run tools/sticker-ops migrate first: %v", err)
	}
	t.Logf("asset=%s key=%s", assetID, objectKey)

	rec := stickerITCall(api.AssetURL, http.MethodPost, "/sticker/asset_url",
		fmt.Sprintf(`{"assetID":%q}`, assetID), nil)
	data := stickerITData(t, rec)
	rawURL, _ := data["url"].(string)
	if rawURL == "" {
		t.Fatalf("empty url in %v", data)
	}
	assertNoInternalEndpoint(t, "asset_url", rawURL)
	if !strings.HasPrefix(rawURL, "https://file.aim.alsoapp.com/aim/sticker/official/") {
		t.Fatalf("asset url is not on the unified file domain: %s", rawURL)
	}
	if got := strings.TrimSpace(fmt.Sprint(data["cacheKey"])); got == "" {
		t.Fatal("cacheKey missing: clients need a stable cache key, not the signed URL")
	}
	if ttl, _ := data["expiresIn"].(float64); ttl < 3600 {
		t.Fatalf("official asset ttl too short: %v", data["expiresIn"])
	}

	// Second call must be served from the in-process signature cache (stable URL).
	rec2 := stickerITCall(api.AssetURL, http.MethodPost, "/sticker/asset_url",
		fmt.Sprintf(`{"assetID":%q}`, assetID), nil)
	if u2, _ := stickerITData(t, rec2)["url"].(string); u2 != rawURL {
		t.Fatalf("url changed between calls: %s vs %s", rawURL, u2)
	}

	client := stickerITHTTPClient(t)
	if client == nil {
		t.Log("AIM_STICKER_IT_CA not set: skipping live HTTPS fetch")
		return
	}

	resp, err := client.Get(rawURL)
	if err != nil {
		t.Fatalf("fetch through file domain: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("file domain returned %d: %s", resp.StatusCode, string(body[:min(len(body), 200)]))
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "image/") {
		t.Fatalf("unexpected content type %q", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("official asset should be cached long-term, got %q", cc)
	}

	_, st, path, ok := stickerlibrary.LookupAsset(assetID, false)
	if !ok {
		t.Fatalf("asset %s not in embedded catalog", assetID)
	}
	want, err := stickerlibrary.ReadFile(path)
	if err != nil {
		t.Fatalf("read embedded copy: %v", err)
	}
	wantSum := sha256.Sum256(want)
	gotSum := sha256.Sum256(body)
	if hex.EncodeToString(gotSum[:]) != hex.EncodeToString(wantSum[:]) {
		t.Fatalf("bytes served by the file domain differ from the source asset (%d vs %d bytes)", len(body), len(want))
	}
	if st.Size != int64(len(body)) {
		t.Fatalf("catalog size %d != served size %d", st.Size, len(body))
	}

	// Range support matters for animated assets (players seek / stream).
	req, _ := http.NewRequest(http.MethodGet, rawURL, nil)
	req.Header.Set("Range", "bytes=0-99")
	rresp, err := client.Do(req)
	if err != nil {
		t.Fatalf("range request: %v", err)
	}
	part, _ := io.ReadAll(rresp.Body)
	_ = rresp.Body.Close()
	if rresp.StatusCode != http.StatusPartialContent || len(part) != 100 {
		t.Fatalf("range request not honoured: status=%d len=%d", rresp.StatusCode, len(part))
	}
}

// TestStickerFileRouteRedirectsToFileDomainIT asserts the legacy /sticker/file route no longer
// streams bytes for migrated assets, and still serves them for assets that were not migrated.
func TestStickerFileRouteRedirectsToFileDomainIT(t *testing.T) {
	api := newStickerITApi(t)
	ctx := context.Background()

	var assetID, objectKey string
	err := api.db.Pool.QueryRow(ctx,
		`select asset_id, coalesce(object_key,'') from im_sticker_sticker where coalesce(object_key,'')<>'' order by asset_id limit 1`).
		Scan(&assetID, &objectKey)
	if err != nil {
		t.Fatalf("no migrated sticker asset found: %v", err)
	}
	_, _, path, ok := stickerlibrary.LookupAsset(assetID, false)
	if !ok {
		t.Fatalf("asset %s missing from catalog", assetID)
	}
	exp := time.Now().Add(5 * time.Minute).Unix()
	signed := fmt.Sprintf("/sticker/file/%s?exp=%d&sig=%s", path, exp, api.sign(path, exp))
	params := gin.Params{{Key: "path", Value: path}}

	rec := stickerITCall(api.File, http.MethodGet, signed, "", params)
	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302 for migrated asset, got %d body=%q", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	assertNoInternalEndpoint(t, "file redirect", loc)
	if !strings.HasPrefix(loc, "https://file.aim.alsoapp.com/aim/sticker/") {
		t.Fatalf("redirect target is not the unified file domain: %s", loc)
	}

	// Tampered signature must be rejected (no redirect, no bytes).
	bad := fmt.Sprintf("/sticker/file/%s?exp=%d&sig=deadbeef", path, exp)
	if r := stickerITCall(api.File, http.MethodGet, bad, "", params); r.Code != http.StatusForbidden {
		t.Fatalf("tampered signature returned %d, want 403", r.Code)
	}

	// Fallback: while an asset is not yet migrated the API still serves the embedded bytes,
	// which is what keeps old clients and history messages working mid-migration.
	if _, err := api.db.Pool.Exec(ctx, `update im_sticker_sticker set object_key='' where asset_id=$1`, assetID); err != nil {
		t.Fatalf("unbind object key: %v", err)
	}
	restored := false
	defer func() {
		if restored {
			return
		}
		if _, err := api.db.Pool.Exec(context.Background(),
			`update im_sticker_sticker set object_key=$2 where asset_id=$1`, assetID, objectKey); err != nil {
			t.Logf("WARNING: failed to restore object_key for %s: %v", assetID, err)
		}
	}()

	fresh := &StickerApi{secret: api.secret, db: api.db, objects: api.objects, urlCache: map[string]stickerURLCacheEntry{}}
	rec = stickerITCall(fresh.File, http.MethodGet, signed, "", params)
	if rec.Code != http.StatusOK {
		t.Fatalf("embedded fallback returned %d, want 200", rec.Code)
	}
	if !bytes.HasPrefix(rec.Body.Bytes(), []byte{0x89, 'P', 'N', 'G'}) &&
		!bytes.HasPrefix(rec.Body.Bytes(), []byte("GIF8")) &&
		!bytes.HasPrefix(rec.Body.Bytes(), []byte("RIFF")) {
		t.Fatalf("fallback body does not look like an image: %x", rec.Body.Bytes()[:min(len(rec.Body.Bytes()), 8)])
	}
}

// TestStickerAssetURLRejectsUnknownAssetIT documents that unknown asset IDs degrade to an empty
// URL instead of leaking an error or a storage path.
func TestStickerAssetURLRejectsUnknownAssetIT(t *testing.T) {
	api := newStickerITApi(t)
	rec := stickerITCall(api.AssetURL, http.MethodPost, "/sticker/asset_url",
		`{"assetID":"does_not_exist"}`, nil)
	data := stickerITData(t, rec)
	if u, _ := data["url"].(string); u != "" {
		t.Fatalf("unknown asset returned a url: %s", u)
	}
	if st, _ := data["status"].(string); st != "unavailable" {
		t.Fatalf("unknown asset status = %v", data["status"])
	}
}
