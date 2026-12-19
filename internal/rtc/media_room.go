package rtc

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

// 媒体资源归属类型：与 rtc_webhook_events / rtc_room_cleanup / rtc_reconcile_anomalies 的 call_kind 对应。
const (
	callKindUnknown int16 = 0
	callKindSingle  int16 = 1
	callKindGroup   int16 = 2
)

func (s *Service) roomPrefix() string {
	prefix := s.cfg.RoomPrefix
	if prefix == "" {
		prefix = "aim"
	}
	return prefix
}

// parseRoomName 把 AIM 生成的 LiveKit room 名解析回 (类型, call_id)：
//   - 单人：<prefix>-<callID>
//   - 群：  <prefix>-g-<callID>
// 只有服务端生成的这两种格式才被识别，其它 room 一律视为非 AIM 管理资源（不删除、不修改）。
func (s *Service) parseRoomName(room string) (kind int16, callID string, ok bool) {
	if room == "" {
		return callKindUnknown, "", false
	}
	prefix := s.roomPrefix() + "-"
	if !strings.HasPrefix(room, prefix) {
		return callKindUnknown, "", false
	}
	rest := strings.TrimPrefix(room, prefix)
	kind = callKindSingle
	if strings.HasPrefix(rest, "g-") {
		kind = callKindGroup
		rest = strings.TrimPrefix(rest, "g-")
	}
	if rest == "" || strings.ContainsAny(rest, "-/ 	") {
		return callKindUnknown, "", false
	}
	return kind, rest, true
}

// getSingleCallByRoomFrom 按 room 名查单人通话；不存在返回 (nil, ErrCallNotFound)。
func getSingleCallByRoomFrom(ctx context.Context, q rowQuerier, room string) (*Call, error) {
	return scanCall(q.QueryRow(ctx, `SELECT `+callColumns+` FROM rtc_calls WHERE room_name = $1 LIMIT 1`, room))
}

// getGroupCallByRoomFrom 按 room 名查群通话；不存在返回 (nil, ErrGroupCallNotFound)。
func getGroupCallByRoomFrom(ctx context.Context, q rowQuerier, room string) (*GroupCall, error) {
	return scanGroupCall(q.QueryRow(ctx, `SELECT `+groupCallColumns+` FROM rtc_group_calls WHERE room_name = $1 LIMIT 1`, room))
}

// getGroupMemberByIdentityFrom 按 participant_identity 在当前成员表中查成员行。
// device_id 被服务端原子替换后旧 identity 查不到（旧设备延迟事件自然被忽略）。
func getGroupMemberByIdentityFrom(ctx context.Context, q rowQuerier, callID, identity string) (*GroupMember, error) {
	if identity == "" {
		return nil, nil
	}
	m, err := scanGroupMember(q.QueryRow(ctx, `SELECT `+groupMemberColumns+`
		FROM rtc_group_call_members WHERE call_id = $1 AND participant_identity = $2 LIMIT 1`, callID, identity))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return m, err
}

// memberMediaWatermark 返回成员的媒体事件水位（毫秒）与最近应用的媒体事件 ID。
func getMemberMediaWatermark(ctx context.Context, q rowQuerier, callID, userID string) (int64, string, error) {
	var ts int64
	var eid string
	err := q.QueryRow(ctx, `SELECT last_media_event_time, last_media_event_id
		FROM rtc_group_call_members WHERE call_id = $1 AND user_id = $2`, callID, userID).Scan(&ts, &eid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", nil
	}
	return ts, eid, err
}

// singleCallAllowsIdentity 校验 LiveKit participant identity 是否与 AIM 单人通话记录匹配：
// 主叫在任何活跃阶段（等待/振铃/已接通）允许以登记设备进房（预热 token）；
// 被叫必须已接听（StateConnected）且 identity 与接听设备一致；其它 identity 一律非法。
func singleCallAllowsIdentity(call *Call, identity string) bool {
	if call == nil || identity == "" || !call.IsActive() {
		return false
	}
	if call.CallerDevice != "" && identity == participantIdentity(call.CallerID, call.CallerDevice) {
		return true
	}
	if call.State == StateConnected && call.CalleeDevice != "" && identity == participantIdentity(call.CalleeID, call.CalleeDevice) {
		return true
	}
	return false
}