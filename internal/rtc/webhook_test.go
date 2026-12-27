package rtc

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"aim/aim-server/pkg/common/config"
	"github.com/golang-jwt/jwt/v4"
)

func signWebhookToken(t *testing.T, secret, apiKey string, body []byte, exp time.Time, nbf time.Time) string {
	t.Helper()
	sum := sha256.Sum256(body)
	claims := livekitWebhookClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    apiKey,
			Subject:   apiKey,
			ExpiresAt: jwt.NewNumericDate(exp),
			NotBefore: jwt.NewNumericDate(nbf),
		},
		Sha256: base64.StdEncoding.EncodeToString(sum[:]),
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	s, err := tok.SignedString([]byte(secret))
	if err != nil {
		t.Fatalf("sign webhook token: %v", err)
	}
	return s
}

func TestVerifyLiveKitWebhook(t *testing.T) {
	svc := &Service{cfg: config.RTC{LiveKitAPIKey: "devkey", LiveKitAPISecret: "test-secret"}}
	body := []byte(`{"event":"room_started","id":"evt-1","createdAt":1700000000,"room":{"name":"aim-abc"}}`)
	now := time.Now()
	valid := signWebhookToken(t, "test-secret", "devkey", body, now.Add(5*time.Minute), now.Add(-time.Minute))
	if err := svc.verifyLiveKitWebhook(valid, body); err != nil {
		t.Fatalf("valid webhook rejected: %v", err)
	}
	// 兼容 Bearer 前缀
	if err := svc.verifyLiveKitWebhook("Bearer "+valid, body); err != nil {
		t.Fatalf("valid bearer webhook rejected: %v", err)
	}
	// 无 Authorization 头
	if err := svc.verifyLiveKitWebhook("", body); !errors.Is(err, errWebhookMissingHeader) {
		t.Fatalf("missing header: got %v", err)
	}
	// 错误密钥（伪造签名）
	wrong := signWebhookToken(t, "wrong-secret", "devkey", body, now.Add(5*time.Minute), now.Add(-time.Minute))
	if err := svc.verifyLiveKitWebhook(wrong, body); !errors.Is(err, errWebhookTokenInvalid) {
		t.Fatalf("wrong secret: got %v", err)
	}
	// 过期
	expired := signWebhookToken(t, "test-secret", "devkey", body, now.Add(-time.Minute), now.Add(-2*time.Minute))
	if err := svc.verifyLiveKitWebhook(expired, body); !errors.Is(err, errWebhookExpired) && !errors.Is(err, errWebhookTokenInvalid) {
		t.Fatalf("expired: got %v", err)
	}
	// 错误签发者
	badIss := signWebhookToken(t, "test-secret", "other-key", body, now.Add(5*time.Minute), now.Add(-time.Minute))
	if err := svc.verifyLiveKitWebhook(badIss, body); !errors.Is(err, errWebhookIssuer) {
		t.Fatalf("issuer mismatch: got %v", err)
	}
	// 请求体被篡改（哈希不匹配）
	if err := svc.verifyLiveKitWebhook(valid, append(body, ' ')); !errors.Is(err, errWebhookBodyHash) {
		t.Fatalf("body tamper: got %v", err)
	}
	// 非 HS256 算法（none / 不同 alg）拒绝
	noneTok := jwt.NewWithClaims(jwt.SigningMethodNone, livekitWebhookClaims{Sha256: "x"})
	noneStr, _ := noneTok.SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err := svc.verifyLiveKitWebhook(noneStr, body); err == nil {
		t.Fatalf("alg none should be rejected")
	}
	// 未配置密钥
	disabled := &Service{cfg: config.RTC{}}
	if err := disabled.verifyLiveKitWebhook(valid, body); !errors.Is(err, errWebhookSecretMissing) {
		t.Fatalf("missing secret: got %v", err)
	}
}

func TestParseLiveKitWebhook(t *testing.T) {
	raw := []byte(`{"event":"Participant_Joined","id":"evt-9","createdAt":1700000123,
		"room":{"name":"aim-g-call1","sid":"RM_1"},"participant":{"identity":"u1_dev1","sid":"PA_1"}}`)
	ev, err := parseLiveKitWebhook(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if ev.Event != "participant_joined" || ev.ID != "evt-9" || int64(ev.CreatedAt) != 1700000123 || ev.Room.Name != "aim-g-call1" || ev.Participant.Identity != "u1_dev1" {
		t.Fatalf("unexpected parse result: %+v", ev)
	}
	// LiveKit v1.14 protojson 的 int64 字段（createdAt/numDropped）是十进制字符串。
	evStr, err := parseLiveKitWebhook([]byte(`{"event":"room_finished","id":"evt-10","createdAt":"1797364954","numDropped":"0","room":{"name":"aim-g-call1"}}`))
	if err != nil {
		t.Fatalf("parse protojson string timestamp: %v", err)
	}
	if int64(evStr.CreatedAt) != 1797364954 || int64(evStr.NumDropped) != 0 {
		t.Fatalf("unexpected protojson timestamp: %+v", evStr)
	}
	if _, err := parseLiveKitWebhook([]byte(`{"id":"x"}`)); err == nil {
		t.Fatalf("missing event should fail")
	}
	if _, err := parseLiveKitWebhook([]byte(`not-json`)); err == nil {
		t.Fatalf("invalid json should fail")
	}
}

func TestFingerprintDeterministic(t *testing.T) {
	a := fingerprintHex([]byte(`{"event":"room_started","id":"1"}`))
	b := fingerprintHex([]byte(`{"event":"room_started","id":"1"}`))
	c := fingerprintHex([]byte(`{"event":"room_started","id":"2"}`))
	if a != b || a == c || len(a) != 64 {
		t.Fatalf("fingerprint mismatch: %s %s %s", a, b, c)
	}
}

func TestParseRoomName(t *testing.T) {
	svc := &Service{cfg: config.RTC{RoomPrefix: "aim"}}
	cases := []struct {
		room string
		kind int16
		id   string
		ok   bool
	}{
		{"aim-call123", callKindSingle, "call123", true},
		{"aim-g-gcall456", callKindGroup, "gcall456", true},
		{"other-call123", callKindUnknown, "", false},
		{"aim-g-", callKindUnknown, "", false},
		{"aim-", callKindUnknown, "", false},
		{"aim-a-b", callKindUnknown, "", false},
		{"", callKindUnknown, "", false},
	}
	for _, c := range cases {
		kind, id, ok := svc.parseRoomName(c.room)
		if kind != c.kind || id != c.id || ok != c.ok {
			t.Errorf("parseRoomName(%q) = (%d,%q,%v), want (%d,%q,%v)", c.room, kind, id, ok, c.kind, c.id, c.ok)
		}
	}
	// 自定义前缀
	custom := &Service{cfg: config.RTC{RoomPrefix: "prod"}}
	if kind, id, ok := custom.parseRoomName("prod-g-xyz"); !ok || kind != callKindGroup || id != "xyz" {
		t.Fatalf("custom prefix parse failed: %d %q %v", kind, id, ok)
	}
}

func TestSingleCallAllowsIdentity(t *testing.T) {
	callerIdentity := participantIdentity("u1", "devA")
	calleeIdentity := participantIdentity("u2", "devB")
	active := &Call{CallerID: "u1", CalleeID: "u2", CallerDevice: "devA", State: StateRinging, CalleeDevice: ""}
	if !singleCallAllowsIdentity(active, callerIdentity) {
		t.Fatal("caller identity should be allowed while ringing")
	}
	if singleCallAllowsIdentity(active, calleeIdentity) {
		t.Fatal("callee must not join before accept binds callee device")
	}
	active.State = StateConnected
	active.CalleeDevice = "devB"
	if !singleCallAllowsIdentity(active, calleeIdentity) {
		t.Fatal("callee identity should be allowed after connected")
	}
	if singleCallAllowsIdentity(active, participantIdentity("u2", "other")) {
		t.Fatal("wrong device identity must be rejected")
	}
	if singleCallAllowsIdentity(active, participantIdentity("u3", "devA")) {
		t.Fatal("unrelated user identity must be rejected")
	}
	ended := &Call{CallerID: "u1", CalleeID: "u2", CallerDevice: "devA", CalleeDevice: "devB", State: StateEnded}
	if singleCallAllowsIdentity(ended, callerIdentity) || singleCallAllowsIdentity(ended, calleeIdentity) {
		t.Fatal("ended call must reject all identities")
	}
	if singleCallAllowsIdentity(nil, callerIdentity) {
		t.Fatal("nil call must reject")
	}
}

func TestBackoffAndConfigEffective(t *testing.T) {
	if got := cleanupBackoffMS(1, 10); got != 10_000 {
		t.Fatalf("backoff 1: %d", got)
	}
	if got := cleanupBackoffMS(2, 10); got != 20_000 {
		t.Fatalf("backoff 2: %d", got)
	}
	if got := cleanupBackoffMS(10, 10); got != 300_000 {
		t.Fatalf("backoff cap: %d", got)
	}
	if got := cleanupBackoffMS(0, 5); got != 5_000 {
		t.Fatalf("backoff min attempts: %d", got)
	}

	var w config.RTCWebhook
	if w.EffectiveMaxBodyBytes() != 1<<20 || w.EffectiveTimeoutSeconds() != 5 ||
		w.EffectiveMaxConcurrency() != 16 || w.EffectiveMaxAttempts() != 5 ||
		w.EffectiveRetryBackoffSeconds() != 10 {
		t.Fatal("webhook defaults mismatch")
	}
	var rc config.RTCReconcile
	if rc.EffectiveIntervalSeconds() != 30 || rc.EffectiveQueryTimeoutSeconds() != 5 ||
		rc.EffectiveMissingRounds() != 2 || rc.EffectiveCleanupMaxAttempts() != 8 ||
		rc.EffectiveCleanupRetrySeconds() != 10 {
		t.Fatal("reconcile defaults mismatch")
	}
	minRC := config.RTCReconcile{IntervalSeconds: 1}
	if minRC.EffectiveIntervalSeconds() != 5 {
		t.Fatalf("interval floor should be 5, got %d", minRC.EffectiveIntervalSeconds())
	}

	badWebhook := config.RTC{Webhook: config.RTCWebhook{MaxBodyBytes: -1}}
	if err := badWebhook.ValidateLifecycle(); err == nil {
		t.Fatal("negative webhook maxBodyBytes should fail validation")
	}
	badSize := config.RTC{Webhook: config.RTCWebhook{MaxBodyBytes: 9 << 20}}
	if err := badSize.ValidateLifecycle(); err == nil {
		t.Fatal("oversize webhook maxBodyBytes should fail validation")
	}
	badRecon := config.RTC{Reconcile: config.RTCReconcile{MissingRounds: -2}}
	if err := badRecon.ValidateLifecycle(); err == nil {
		t.Fatal("negative missingRounds should fail validation")
	}
	good := config.RTC{
		Webhook:   config.RTCWebhook{MaxBodyBytes: 1 << 20, TimeoutSeconds: 5, MaxConcurrency: 16, MaxAttempts: 5, RetryBackoffSeconds: 5},
		Reconcile: config.RTCReconcile{IntervalSeconds: 15, QueryTimeoutSeconds: 5, MissingRounds: 2, CleanupMaxAttempts: 8, CleanupRetrySeconds: 5},
	}
	if err := good.ValidateLifecycle(); err != nil {
		t.Fatalf("valid lifecycle config rejected: %v", err)
	}
}

func TestAnomalyKey(t *testing.T) {
	if got := anomalyKey("room_missing", "aim-g-x", ""); got != "room_missing:aim-g-x" {
		t.Fatalf("anomaly key: %s", got)
	}
	if got := anomalyKey("unexpected_participant", "aim-g-x", "u9_dev"); got != "unexpected_participant:aim-g-x:u9_dev" {
		t.Fatalf("anomaly key suffix: %s", got)
	}
}
