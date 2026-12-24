package rtc

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"aim/aim-server/pkg/common/config"
)

// livekitVideoGrant 是 LiveKit token 的 video grant，只授予当前这一间房。
type livekitVideoGrant struct {
	Room           string `json:"room"`
	RoomJoin       bool   `json:"roomJoin"`
	CanPublish     bool   `json:"canPublish"`
	CanSubscribe   bool   `json:"canSubscribe"`
	CanPublishData bool   `json:"canPublishData"`
	// CanPublishSources 是发布源白名单（LiveKit 官方 grant 字段）。群通话按
	// callType 使用最小权限：语音只允许麦克风，视频允许麦克风+摄像头。
	// 单人通话不填该字段，保持已验证的 token 内容不变。
	CanPublishSources []string `json:"canPublishSources,omitempty"`
}

type livekitClaims struct {
	Exp   int64             `json:"exp"`
	Iss   string            `json:"iss"`
	Nbf   int64             `json:"nbf"`
	Sub   string            `json:"sub"`
	Video livekitVideoGrant `json:"video"`
}

// JoinToken 是返回给客户端的一次性接入凭据。
// Token 绑定 room 与 participant identity，且无法由客户端自行签发。
type JoinToken struct {
	CallID    string `json:"callID"`
	RoomName  string `json:"roomName"`
	Identity  string `json:"identity"`
	URL       string `json:"url"`
	Token     string `json:"token"`
	ExpiresAt int64  `json:"expiresAt"`
}

// checkLiveKitReady 在推进 accept 之前确认能签出 token，避免状态推进后才发现配置缺失。
func (s *Service) checkLiveKitReady() error {
	if s.cfg.LiveKitAPIKey == "" || s.cfg.LiveKitAPISecret == "" || s.cfg.LiveKitURL == "" {
		return ErrRTCDisabled
	}
	// 地址会被原样下发到客户端：配成 http://<内网IP>:<port> 这类地址时，客户端必然连不上，
	// 现场只会看到“通话超时”。这里提前拒绝，让错误一眼可见。
	if err := config.ValidateLiveKitClientURL(s.cfg.LiveKitURL); err != nil {
		return fmt.Errorf("%w: %v", ErrRTCBadURL, err)
	}
	return nil
}

// authorizeDevice 校验 (userID, deviceID, callID) 三者关系：
//   - 主叫：deviceID 必须等于 start_call 时登记的主叫设备；
//   - 被叫：必须已接听（connected），且 deviceID 必须等于 accept 时登记的接听设备；
//   - 同一用户的其它设备一律拒绝，不能凭 userID 共享同一通话。
func authorizeDevice(call *Call, userID, deviceID string) error {
	if deviceID == "" {
		return ErrInvalidArgs
	}
	switch userID {
	case call.CallerID:
		if call.CallerDevice == "" || deviceID != call.CallerDevice {
			return ErrDeviceUnauthorized
		}
		return nil
	case call.CalleeID:
		if call.State != StateConnected {
			return ErrStateConflict
		}
		if call.CalleeDevice == "" || deviceID != call.CalleeDevice {
			return ErrDeviceUnauthorized
		}
		return nil
	default:
		return ErrNoPermission
	}
}

// IssueToken 为通话参与者签发 LiveKit token。
// 主叫在 ringing/connected 阶段可拿 token（便于提前预热）；被叫必须已接听。
// identity 只能由服务端用 userID + deviceID 生成，客户端无法选择或覆盖。
func (s *Service) IssueToken(ctx context.Context, callID, userID, deviceID string) (*JoinToken, error) {
	if s.db == nil {
		return nil, ErrRTCDisabled
	}
	if err := s.checkLiveKitReady(); err != nil {
		return nil, err
	}
	call, err := s.GetCall(ctx, callID)
	if err != nil {
		return nil, err
	}
	if userID != call.CallerID && userID != call.CalleeID {
		return nil, ErrNoPermission
	}
	if !call.IsActive() {
		return nil, ErrCallTerminated
	}
	if err := authorizeDevice(call, userID, deviceID); err != nil {
		return nil, err
	}
	return s.buildJoinToken(ctx, call, userID, deviceID)
}

// buildJoinToken 只做签名，不读库，便于在 accept 事务里签名后再提交。
func (s *Service) buildJoinToken(_ context.Context, call *Call, userID, deviceID string) (*JoinToken, error) {
	if err := s.checkLiveKitReady(); err != nil {
		return nil, err
	}
	if err := authorizeDevice(call, userID, deviceID); err != nil {
		return nil, err
	}
	identity := participantIdentity(userID, deviceID)
	ttl := s.cfg.TokenTTLSeconds
	if ttl <= 0 {
		ttl = 600
	}
	now := time.Now()
	jwt, err := s.signLiveKitToken(call.RoomName, identity, now, time.Duration(ttl)*time.Second)
	if err != nil {
		return nil, err
	}
	return &JoinToken{
		CallID:    call.CallID,
		RoomName:  call.RoomName,
		Identity:  identity,
		URL:       s.cfg.LiveKitURL,
		Token:     jwt,
		ExpiresAt: now.Add(time.Duration(ttl) * time.Second).Unix(),
	}, nil
}

// participantIdentity 保证同一用户不同设备是不同参与者，同一设备重连保持一致。
func participantIdentity(userID, deviceID string) string {
	replacer := strings.NewReplacer(" ", "_", ":", "_", "/", "_")
	return replacer.Replace(userID) + "_" + replacer.Replace(deviceID)
}

func (s *Service) signLiveKitToken(room, identity string, now time.Time, ttl time.Duration) (string, error) {
	// 缺 key/secret 时签出来的 token 任何人都能伪造，必须直接拒绝。
	if s.cfg.LiveKitAPIKey == "" || s.cfg.LiveKitAPISecret == "" {
		return "", ErrRTCDisabled
	}
	if room == "" || identity == "" || ttl <= 0 {
		return "", ErrNoPermission
	}
	claims := livekitClaims{
		Exp: now.Add(ttl).Unix(),
		Iss: s.cfg.LiveKitAPIKey,
		Nbf: now.Add(-10 * time.Second).Unix(),
		Sub: identity,
		Video: livekitVideoGrant{
			Room:           room,
			RoomJoin:       true,
			CanPublish:     true,
			CanSubscribe:   true,
			CanPublishData: true,
		},
	}
	return signClaims(s.cfg.LiveKitAPISecret, claims)
}

// signClaims 是 signLiveKitToken 的通用版本，供 RoomService 的 admin token 复用。
func signClaims(secret string, claims any) (string, error) {
	header := map[string]string{"alg": "HS256", "typ": "JWT"}
	headerJSON, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	claimsJSON, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	unsigned := enc.EncodeToString(headerJSON) + "." + enc.EncodeToString(claimsJSON)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(unsigned))
	return unsigned + "." + enc.EncodeToString(mac.Sum(nil)), nil
}
