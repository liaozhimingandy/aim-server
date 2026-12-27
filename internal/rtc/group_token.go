package rtc

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// groupParticipantIdentity 由服务端根据 (call_id, user_id, device_id) 派生群通话的
// LiveKit Participant Identity：
//   - 不直接把 userID/deviceID 拼进 identity，避免在房间内泄露账号与设备标识；
//   - 同一用户不同设备得到不同 identity（设备切换后新设备以新 identity 进入）；
//   - 不同用户/不同通话的 identity 不同，客户端无法自行指定或复用他人 identity；
//   - 服务端可通过 rtc_group_call_members.participant_identity 反查 (call,user,device)。
func groupParticipantIdentity(callID, userID, deviceID string) string {
	sum := sha256.Sum256([]byte("aim-group-call-v1|" + callID + "|" + userID + "|" + deviceID))
	return "gc_" + hex.EncodeToString(sum[:12])
}

// groupPublishSources 按通话类型返回最小发布源白名单。
func groupPublishSources(callType int16) []string {
	if callType == CallTypeVideo {
		return []string{"microphone", "camera"}
	}
	return []string{"microphone"}
}

// buildGroupJoinToken 为群通话成员签发 LiveKit token。
// 权限最小化：只允许加入该场通话的 room、只允许订阅、只允许发布 callType 对应的媒体源、
// 不允许发布数据通道（canPublishData=false）；不返回任何 LiveKit API 密钥。
func (s *Service) buildGroupJoinToken(call *GroupCall, userID, deviceID string) (*JoinToken, error) {
	if err := s.checkLiveKitReady(); err != nil {
		return nil, err
	}
	if call == nil || call.RoomName == "" || userID == "" || deviceID == "" {
		return nil, ErrInvalidArgs
	}
	ttl := s.cfg.TokenTTLSeconds
	if ttl <= 0 {
		ttl = 600
	}
	now := time.Now()
	identity := groupParticipantIdentity(call.CallID, userID, deviceID)
	claims := livekitClaims{
		Exp: now.Add(time.Duration(ttl) * time.Second).Unix(),
		Iss: s.cfg.LiveKitAPIKey,
		Nbf: now.Add(-10 * time.Second).Unix(),
		Sub: identity,
		Video: livekitVideoGrant{
			Room:              call.RoomName,
			RoomJoin:          true,
			CanPublish:        true,
			CanSubscribe:      true,
			CanPublishData:    false,
			CanPublishSources: groupPublishSources(call.CallType),
		},
	}
	jwt, err := signClaims(s.cfg.LiveKitAPISecret, claims)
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
