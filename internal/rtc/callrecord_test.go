package rtc

import (
	"encoding/json"
	"testing"

	"github.com/aim-im/aim-protocol/constant"
)

func TestRecordStatusMapping(t *testing.T) {
	cases := []struct {
		name string
		call Call
		want string
	}{
		{"answered hangup", Call{State: StateEnded, AnsweredTime: 1000, EndTime: 5000}, CallRecordStatusCompleted},
		{"ended before answer", Call{State: StateEnded, EndReason: "hangup"}, CallRecordStatusCancelled},
		{"callee rejected", Call{State: StateRejected, EndReason: "callee_rejected"}, CallRecordStatusRejected},
		{"caller cancelled", Call{State: StateCancelled, EndReason: "caller_cancelled"}, CallRecordStatusCancelled},
		{"ring timeout", Call{State: StateFailed, EndReason: "timeout"}, CallRecordStatusMissed},
		{"other failure", Call{State: StateFailed, EndReason: "livekit_error"}, CallRecordStatusFailed},
	}
	for _, c := range cases {
		if got := c.call.RecordStatus(); got != c.want {
			t.Fatalf("%s: RecordStatus = %q, want %q", c.name, got, c.want)
		}
	}
}

// 非终态不能生成消息状态，避免写出语义不明的记录。
func TestRecordStatusEmptyForActiveCall(t *testing.T) {
	for _, state := range []CallState{StateInitiating, StateRinging, StateConnected} {
		c := &Call{State: state}
		if got := c.RecordStatus(); got != "" {
			t.Fatalf("state %d should have empty record status, got %q", state, got)
		}
	}
}

func TestRecordDuration(t *testing.T) {
	if d := (&Call{AnsweredTime: 0, EndTime: 9000}).RecordDuration(); d != 0 {
		t.Fatalf("unanswered duration = %d, want 0", d)
	}
	if d := (&Call{AnsweredTime: 1000, EndTime: 1000}).RecordDuration(); d != 0 {
		t.Fatalf("zero-length duration = %d, want 0", d)
	}
	if d := (&Call{AnsweredTime: 1000, EndTime: 61000}).RecordDuration(); d != 60 {
		t.Fatalf("duration = %d, want 60", d)
	}
}

func TestRecordContentType(t *testing.T) {
	if got := (&Call{CallType: CallTypeAudio}).RecordContentType(); got != constant.VoiceCall {
		t.Fatalf("audio contentType = %d, want %d", got, constant.VoiceCall)
	}
	if got := (&Call{CallType: CallTypeVideo}).RecordContentType(); got != constant.VideoCall {
		t.Fatalf("video contentType = %d, want %d", got, constant.VideoCall)
	}
}

func TestBuildCallRecordMessage(t *testing.T) {
	call := &Call{
		CallID: "call01", CallType: CallTypeVideo, CallerID: "probe_a", CalleeID: "probe_b",
		CallerDevice: "devA1", CalleeDevice: "devB1", State: StateEnded,
		AnsweredTime: 1_797_300_000_000, EndTime: 1_797_300_060_000, EndReason: "hangup",
	}
	msg, err := BuildCallRecordMessage(call)
	if err != nil {
		t.Fatalf("BuildCallRecordMessage: %v", err)
	}
	if msg.SendID != "probe_a" || msg.RecvID != "probe_b" {
		t.Fatalf("participants wrong: %+v", msg)
	}
	if msg.ClientMsgID != "rtc_call_record_call01" {
		t.Fatalf("clientMsgID = %q, want deterministic id", msg.ClientMsgID)
	}
	if msg.ContentType != constant.VideoCall {
		t.Fatalf("contentType = %d, want %d", msg.ContentType, constant.VideoCall)
	}
	var rec CallRecord
	if err := json.Unmarshal(msg.Content, &rec); err != nil {
		t.Fatalf("content is not valid JSON: %v", err)
	}
	if rec.CallID != "call01" || rec.Status != CallRecordStatusCompleted || rec.Duration != 60 {
		t.Fatalf("unexpected record: %+v", rec)
	}
	if rec.CallType != CallRecordTypeVideo || rec.ReceiverDeviceID != "devB1" {
		t.Fatalf("unexpected record fields: %+v", rec)
	}
}

// 同一 call_id 的 ClientMsgID 必须稳定，这是"一条通话一条消息"的第一层保证。
func TestCallRecordIDStable(t *testing.T) {
	if CallRecordID("abc") != CallRecordID("abc") {
		t.Fatal("CallRecordID must be deterministic")
	}
	if CallRecordID("abc") == CallRecordID("abd") {
		t.Fatal("different calls must not share ClientMsgID")
	}
}
