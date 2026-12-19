package rtc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// LiveKit RoomService 的 twirp 端点。SDK 不引入 LiveKit Go SDK（客户端侧无法拉取），
// 服务端只需要 DeleteRoom / ListRooms 两个管理调用，直接用 HTTP + 自签 admin JWT。
const (
	livekitRoomServicePath = "/twirp/livekit.RoomService/"
	roomCleanupTimeout     = 5 * time.Second
)

type livekitAdminGrant struct {
	Room       string `json:"room,omitempty"`
	RoomAdmin  bool   `json:"roomAdmin"`
	RoomList   bool   `json:"roomList,omitempty"`
	RoomCreate bool   `json:"roomCreate,omitempty"`
}

type livekitAdminClaims struct {
	Exp   int64             `json:"exp"`
	Iss   string            `json:"iss"`
	Nbf   int64             `json:"nbf"`
	Sub   string            `json:"sub"`
	Video livekitAdminGrant `json:"video"`
}

func (s *Service) adminBaseURL() string {
	raw := s.cfg.LiveKitAPIURL
	if raw == "" {
		raw = s.cfg.LiveKitURL
	}
	switch {
	case strings.HasPrefix(raw, "wss://"):
		raw = "https://" + strings.TrimPrefix(raw, "wss://")
	case strings.HasPrefix(raw, "ws://"):
		raw = "http://" + strings.TrimPrefix(raw, "ws://")
	}
	return strings.TrimRight(raw, "/")
}

func (s *Service) signAdminToken(room string, list bool) (string, error) {
	if s.cfg.LiveKitAPIKey == "" || s.cfg.LiveKitAPISecret == "" {
		return "", ErrRTCDisabled
	}
	now := time.Now()
	claims := livekitAdminClaims{
		Exp: now.Add(2 * time.Minute).Unix(),
		Iss: s.cfg.LiveKitAPIKey,
		Nbf: now.Add(-10 * time.Second).Unix(),
		Sub: s.cfg.LiveKitAPIKey,
		Video: livekitAdminGrant{
			Room:       room,
			RoomAdmin:  true,
			RoomList:   list,
			RoomCreate: true,
		},
	}
	return signClaims(s.cfg.LiveKitAPISecret, claims)
}

func (s *Service) roomServiceCall(ctx context.Context, room, method string, body any, out any) error {
	if err := s.checkLiveKitReady(); err != nil {
		return err
	}
	// DeleteRoom 必须把目标 room 写进 grant；ListRooms 用 roomList 通配。
	token, err := s.signAdminToken(room, method == "ListRooms")
	if err != nil {
		return err
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, roomCleanupTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.adminBaseURL()+livekitRoomServicePath+method, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("livekit %s: status %d: %s", method, resp.StatusCode, string(raw))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return err
		}
	}
	return nil
}

// DeleteRoom 删除一间 LiveKit room。删除会断开其中所有 participant，
// 因此通话进入终态后调用它就同时完成了 "踢出 + 回收"。
func (s *Service) DeleteRoom(ctx context.Context, room string) error {
	if room == "" {
		return nil
	}
	return s.roomServiceCall(ctx, room, "DeleteRoom", map[string]string{"room": room}, nil)
}

type listRoomsResp struct {
	Rooms []struct {
		Name string `json:"name"`
	} `json:"rooms"`
}

// ListRooms 返回 LiveKit 当前存在的房间名。
func (s *Service) ListRooms(ctx context.Context) ([]string, error) {
	var resp listRoomsResp
	if err := s.roomServiceCall(ctx, "", "ListRooms", map[string]any{}, &resp); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(resp.Rooms))
	for _, room := range resp.Rooms {
		names = append(names, room.Name)
	}
	return names, nil
}

// LiveKitParticipant 是 LiveKit 房间内一个参与者（ListParticipants 返回项）。
type LiveKitParticipant struct {
	Identity string `json:"identity"`
	Name     string `json:"name"`
	SID      string `json:"sid"`
	State    string `json:"state"`
}

type listParticipantsResp struct {
	Participants []LiveKitParticipant `json:"participants"`
}

// ListParticipants 查询 LiveKit 房间内实际已连接的参与者。
// 仅用于核对/验收与服务端排查，不参与业务名额判定（名额唯一权威是 PostgreSQL 成员表）。
func (s *Service) ListParticipants(ctx context.Context, room string) ([]LiveKitParticipant, error) {
	if room == "" {
		return nil, ErrInvalidArgs
	}
	var resp listParticipantsResp
	if err := s.roomServiceCall(ctx, room, "ListParticipants", map[string]string{"room": room}, &resp); err != nil {
		return nil, err
	}
	return resp.Participants, nil
}

// RemoveParticipant 从 LiveKit 房间移除一个参与者（断开其媒体连接）。
// 目标不在房间内时 LiveKit 返回 not_found，这里视为幂等成功。
func (s *Service) RemoveParticipant(ctx context.Context, room, identity string) error {
	if room == "" || identity == "" {
		return nil
	}
	err := s.roomServiceCall(ctx, room, "RemoveParticipant", map[string]string{"room": room, "identity": identity}, nil)
	if err != nil && strings.Contains(err.Error(), "not_found") {
		return nil
	}
	return err
}

// removeParticipantAsync 在设备切换 / 成员被移除 / 主动离开后异步踢出旧设备。
func (s *Service) removeParticipantAsync(room, identity string) {
	if room == "" || identity == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), roomCleanupTimeout)
		defer cancel()
		_ = s.RemoveParticipant(ctx, room, identity)
	}()
}

