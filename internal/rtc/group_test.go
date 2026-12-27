package rtc

import (
	"encoding/json"
	"strings"
	"testing"

	"aim/aim-server/pkg/common/config"
	"github.com/aim-im/aim-protocol/constant"
)

func TestRTCLimitsDefaultsAndHardCap(t *testing.T) {
	var zero config.RTC
	if got := zero.MaxParticipants(CallTypeAudio); got != 9 {
		t.Fatalf("audio default = %d, want 9", got)
	}
	if got := zero.MaxParticipants(CallTypeVideo); got != 9 {
		t.Fatalf("video default = %d, want 9", got)
	}
	if got := zero.DisconnectGraceMS(); got != 30_000 {
		t.Fatalf("grace default = %d, want 30000", got)
	}

	// 语音/视频各自生效，互不影响
	r := config.RTC{Limits: config.RTCLimits{Audio: config.RTCLimit{MaxParticipants: 5}, Video: config.RTCLimit{MaxParticipants: 2}}}
	if got := r.MaxParticipants(CallTypeAudio); got != 5 {
		t.Fatalf("audio = %d, want 5", got)
	}
	if got := r.MaxParticipants(CallTypeVideo); got != 2 {
		t.Fatalf("video = %d, want 2", got)
	}

	// 即使绕过校验直接赋值，生效值也不会超过硬上限 9
	over := config.RTC{Limits: config.RTCLimits{Audio: config.RTCLimit{MaxParticipants: 50}, Video: config.RTCLimit{MaxParticipants: 99}}}
	if got := over.MaxParticipants(CallTypeAudio); got != 9 {
		t.Fatalf("audio over cap = %d, want 9", got)
	}
	if got := over.MaxParticipants(CallTypeVideo); got != 9 {
		t.Fatalf("video over cap = %d, want 9", got)
	}
	if err := over.Limits.Validate(); err == nil {
		t.Fatal("limit > 9 must fail validation")
	}
	if err := (config.RTCLimits{Audio: config.RTCLimit{MaxParticipants: -1}}).Validate(); err == nil {
		t.Fatal("negative limit must fail validation")
	}
	if err := (config.RTCLimits{Audio: config.RTCLimit{MaxParticipants: 9}, Video: config.RTCLimit{MaxParticipants: 9}}).Validate(); err != nil {
		t.Fatalf("9/9 should be valid: %v", err)
	}
}

func TestGroupMemberStateOccupiesSlot(t *testing.T) {
	occupying := map[GroupMemberState]bool{
		GroupMemberInvited: false, GroupMemberRinging: false, GroupMemberAccepted: false,
		GroupMemberJoined: true, GroupMemberLeft: false, GroupMemberRejected: false,
		GroupMemberTimeout: false, GroupMemberRemoved: false, GroupMemberDisconnected: true,
	}
	for st, want := range occupying {
		if got := st.OccupiesSlot(); got != want {
			t.Fatalf("state %d OccupiesSlot = %v, want %v", st, got, want)
		}
	}
}

func TestGroupParticipantIdentity(t *testing.T) {
	a1 := groupParticipantIdentity("call1", "userA", "devA1")
	a2 := groupParticipantIdentity("call1", "userA", "devA2")
	b1 := groupParticipantIdentity("call1", "userB", "devA1")
	c1 := groupParticipantIdentity("call2", "userA", "devA1")
	if a1 == a2 || a1 == b1 || a1 == c1 || a2 == b1 {
		t.Fatal("identity must differ across user/device/call")
	}
	if a1 != groupParticipantIdentity("call1", "userA", "devA1") {
		t.Fatal("identity must be deterministic")
	}
	for _, id := range []string{a1, a2, b1} {
		if strings.Contains(id, "userA") || strings.Contains(id, "devA") || strings.Contains(id, "userB") {
			t.Fatalf("identity must not leak user/device id: %s", id)
		}
		if !strings.HasPrefix(id, "gc_") || len(id) != 27 {
			t.Fatalf("unexpected identity format: %s", id)
		}
	}
}

func TestGroupPublishSourcesMinimalPrivilege(t *testing.T) {
	audio := groupPublishSources(CallTypeAudio)
	video := groupPublishSources(CallTypeVideo)
	if len(audio) != 1 || audio[0] != "microphone" {
		t.Fatalf("audio sources = %v, want [microphone]", audio)
	}
	if len(video) != 2 || video[0] != "microphone" || video[1] != "camera" {
		t.Fatalf("video sources = %v, want [microphone camera]", video)
	}
}

func TestGroupCallRecordStatusAndMessage(t *testing.T) {
	base := func() *GroupCall {
		return &GroupCall{
			CallID: "gcall1", GroupID: "g1", RoomName: "aim-g-gcall1", CallType: CallTypeVideo,
			InitiatorID: "u1", State: GroupCallStateEnded, EndReason: "ended",
			StartedTime: 1_000_000, EndTime: 1_065_000, UpdateTime: 1_065_000,
		}
	}
	c := base()
	if c.RecordStatus() != CallRecordStatusCompleted || c.RecordType() != "video" ||
		c.RecordContentType() != constant.VideoCall || c.RecordDuration() != 65 {
		t.Fatalf("completed mapping wrong: status=%s type=%s ct=%d dur=%d",
			c.RecordStatus(), c.RecordType(), c.RecordContentType(), c.RecordDuration())
	}
	// 从未有人加入：超时 → missed，其余 → cancelled，时长 0
	c2 := base()
	c2.StartedTime = 0
	c2.EndReason = "timeout"
	if c2.RecordStatus() != CallRecordStatusMissed || c2.RecordDuration() != 0 {
		t.Fatalf("timeout mapping wrong: %s dur=%d", c2.RecordStatus(), c2.RecordDuration())
	}
	c3 := base()
	c3.StartedTime = 0
	c3.EndReason = "all_left"
	if c3.RecordStatus() != CallRecordStatusCancelled {
		t.Fatalf("no-join mapping = %s, want cancelled", c3.RecordStatus())
	}
	// 进行中不产生记录
	c4 := base()
	c4.State = GroupCallStateActive
	if c4.RecordStatus() != "" {
		t.Fatal("active call must not produce record status")
	}
	// 语音 contentType = 123
	c5 := base()
	c5.CallType = CallTypeAudio
	if c5.RecordContentType() != constant.VoiceCall || c5.RecordType() != "audio" {
		t.Fatal("audio contentType mapping wrong")
	}

	members := []*GroupMember{
		{UserID: "u1", DeviceID: "d1", JoinedAt: 1_000_000, LeftAt: 1_065_000},
		{UserID: "u2", DeviceID: "d2", JoinedAt: 1_005_000, LeftAt: 1_060_000},
		{UserID: "u3", JoinState: GroupMemberRinging}, // 从未加入，不应出现
		{UserID: "u4", DeviceID: "d4", JoinedAt: 1_002_000, LeftAt: 1_050_000},
	}
	rec := BuildGroupCallRecord(c, members)
	if rec.GroupID != "g1" || rec.ReceiverID != "" || rec.InitiatorID != "u1" {
		t.Fatalf("record fields wrong: %+v", rec)
	}
	if len(rec.Participants) != 3 {
		t.Fatalf("participants = %d, want 3 (only joined)", len(rec.Participants))
	}
	if rec.Participants[0].UserID != "u1" || rec.Participants[1].UserID != "u4" || rec.Participants[2].UserID != "u2" {
		t.Fatalf("participants must be ordered by joinedAt: %+v", rec.Participants)
	}

	msg, err := BuildGroupCallRecordMessage(c, members)
	if err != nil {
		t.Fatal(err)
	}
	if msg.GroupID != "g1" || msg.RecvID != "" || msg.SendID != "u1" ||
		msg.ClientMsgID != "rtc_call_record_gcall1" || msg.ContentType != constant.VideoCall {
		t.Fatalf("group record message wrong: %+v", msg)
	}
	var decoded map[string]any
	if err := json.Unmarshal(msg.Content, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"callID", "groupID", "callType", "initiatorID", "participants",
		"startedAt", "endedAt", "duration", "status", "endReason"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("group record content missing %q: %s", key, string(msg.Content))
		}
	}
}

// 单聊记录 content 的 JSON 字段保持第三阶段格式：不能多出 groupID/participants。
func TestSingleCallRecordUnchanged(t *testing.T) {
	c := &Call{CallID: "c1", CallType: CallTypeAudio, State: StateEnded, CallerID: "a", CalleeID: "b",
		CallerDevice: "d1", CalleeDevice: "d2", AnsweredTime: 1000, EndTime: 4000}
	msg, err := BuildCallRecordMessage(c)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(msg.Content), "groupID") || strings.Contains(string(msg.Content), "participants") {
		t.Fatalf("single call record must not contain group fields: %s", string(msg.Content))
	}
	if msg.GroupID != "" || msg.RecvID != "b" {
		t.Fatalf("single record message routing changed: %+v", msg)
	}
}

func TestMemberMutedReusesGroupRules(t *testing.T) {
	normal := &GroupInfo{Status: 0}
	mutedGroup := &GroupInfo{Status: groupStatusMuted}
	owner := &GroupMemberInfo{RoleLevel: groupRoleOwner, Muted: true}
	admin := &GroupMemberInfo{RoleLevel: groupRoleAdmin}
	adminMuted := &GroupMemberInfo{RoleLevel: groupRoleAdmin, Muted: true}
	ordinary := &GroupMemberInfo{RoleLevel: groupRoleOrdinary}
	ordinaryMuted := &GroupMemberInfo{RoleLevel: groupRoleOrdinary, Muted: true}

	if memberMuted(normal, owner) {
		t.Fatal("owner is never muted")
	}
	if !memberMuted(mutedGroup, ordinary) {
		t.Fatal("ordinary member in muted group must be blocked")
	}
	if memberMuted(mutedGroup, admin) {
		t.Fatal("admin is not blocked by group mute")
	}
	if memberMuted(normal, ordinary) {
		t.Fatal("ordinary member is fine in normal group")
	}
	if !memberMuted(normal, ordinaryMuted) {
		t.Fatal("muted ordinary member must be blocked")
	}
	if !memberMuted(normal, adminMuted) {
		t.Fatal("muted admin must still be blocked by personal mute")
	}
}

func TestGroupRoomName(t *testing.T) {
	s := &Service{}
	if got := s.groupRoomName("abc"); got != "aim-g-abc" {
		t.Fatalf("room = %s", got)
	}
	s.cfg.RoomPrefix = "x"
	if got := s.groupRoomName("abc"); got != "x-g-abc" {
		t.Fatalf("room = %s", got)
	}
}
