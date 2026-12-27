package rtc

import (
	"errors"
)

// GroupCallState 是群通话业务状态。与单人通话一致，业务状态与媒体连接状态互不替代。
type GroupCallState int16

const (
	GroupCallStateActive GroupCallState = 1 // 进行中（允许邀请/接受/加入）
	GroupCallStateEnded  GroupCallState = 4 // 已结束（终态）
)

// GroupMemberState 是群通话成员（以用户为粒度，一场通话每用户一行）的参与状态。
//
// 只有 GroupMemberJoined 与 GroupMemberDisconnected 占用人数名额：
//   - invited   ：已邀请，尚未推送响铃
//   - ringing   ：已推送，等待成员响应
//   - accepted  ：已接受邀请，但尚未进入媒体房间（不占名额）
//   - joined    ：已加入媒体房间（占名额）
//   - left      ：主动离开（名额已释放）
//   - rejected  ：拒绝邀请
//   - timeout   ：邀请超时 / 通话结束时仍未响应
//   - removed   ：被管理员移除，或因退群/被踢出群而移出
//   - disconnected：媒体连接异常断开，宽限期内仍占名额
type GroupMemberState int16

const (
	GroupMemberInvited      GroupMemberState = 1
	GroupMemberRinging      GroupMemberState = 2
	GroupMemberAccepted     GroupMemberState = 3
	GroupMemberJoined       GroupMemberState = 4
	GroupMemberLeft         GroupMemberState = 5
	GroupMemberRejected     GroupMemberState = 6
	GroupMemberTimeout      GroupMemberState = 7
	GroupMemberRemoved      GroupMemberState = 8
	GroupMemberDisconnected GroupMemberState = 9
)

// OccupiesSlot 表示该状态是否占用群通话人数名额。
func (s GroupMemberState) OccupiesSlot() bool {
	return s == GroupMemberJoined || s == GroupMemberDisconnected
}

// 群通话专属业务错误。HTTP 层映射到 servererrs 的 1809-1813；
// 与单人通话共用的错误（通话已结束、设备未授权、参数错误、忙）继续复用 1805/1808/1807/1804。
var (
	ErrGroupCallNotFound  = errors.New("group call not found")
	ErrGroupCallFull      = errors.New("group call is full")
	ErrGroupCallActive    = errors.New("group already has an active group call")
	ErrNotGroupMember     = errors.New("not a member of the group")
	ErrGroupCallForbidden = errors.New("group call action forbidden")
)

// GroupCall 是一场群通话的主记录（rtc_group_calls）。
type GroupCall struct {
	CallID          string
	GroupID         string
	RoomName        string
	CallType        int16
	InitiatorID     string
	InitiatorDevice string
	State           GroupCallState
	MaxParticipants int
	CreatedTime     int64
	StartedTime     int64 // 首个其他成员加入的时间；0 表示尚无人加入
	EndTime         int64
	EndReason       string
	RoomCleaned     bool
	MsgStatus       int16
	MsgAttempts     int16
	MessageID       string
	MessageTime     int64
	UpdateTime      int64
}

func (c *GroupCall) IsActive() bool { return c.State == GroupCallStateActive }

// GroupMember 是群通话成员记录（rtc_group_call_members）。
// 一场通话里同一用户只有一行：device_id / participant_identity 是当前唯一活动媒体设备。
type GroupMember struct {
	CallID              string
	GroupID             string
	UserID              string
	DeviceID            string
	ParticipantIdentity string
	JoinState           GroupMemberState
	InvitedBy           string
	JoinedAt            int64
	LeftAt              int64
	DisconnectDeadline  int64
	EndReason           string
	UpdateTime          int64
}
