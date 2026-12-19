package rtc

import (
	"errors"
	"testing"
)

func activeCall(state CallState) *Call {
	return &Call{
		CallID: "c1", CallerID: "caller", CalleeID: "callee",
		State: state, AnsweredTime: 111,
	}
}

// 已结束的通话：任何动作都必须返回 terminated，不能退化成 conflict 或 500。
func TestPlanTransitionTerminatedAlwaysTerminated(t *testing.T) {
	for _, st := range []CallState{StateEnded, StateRejected, StateCancelled, StateFailed} {
		call := activeCall(st)
		for _, action := range []string{"accept", "cancel", "reject:x", "end:x"} {
			if _, err := planTransition(action, call, "caller", 1000); !errors.Is(err, ErrCallTerminated) {
				t.Fatalf("state=%d action=%s err=%v, want ErrCallTerminated", st, action, err)
			}
		}
	}
}

// 被叫在 connected 状态重复接听必须失败（幂等由调用方看错误处理）。
func TestPlanTransitionAcceptOnlyFromRinging(t *testing.T) {
	if _, err := planTransition("accept", activeCall(StateConnected), "callee", 1000); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("accept on connected err=%v, want conflict", err)
	}
	plan, err := planTransition("accept", activeCall(StateRinging), "callee", 1000)
	if err != nil {
		t.Fatalf("accept on ringing: %v", err)
	}
	if plan.newState != StateConnected || plan.answeredAt != 1000 {
		t.Fatalf("plan=%+v", plan)
	}
}

// 只有被叫能接听/拒绝，只有主叫能取消。
func TestPlanTransitionPermissions(t *testing.T) {
	if _, err := planTransition("accept", activeCall(StateRinging), "caller", 1); !errors.Is(err, ErrNoPermission) {
		t.Fatal("caller must not accept")
	}
	if _, err := planTransition("cancel", activeCall(StateRinging), "callee", 1); !errors.Is(err, ErrNoPermission) {
		t.Fatal("callee must not cancel")
	}
	if _, err := planTransition("reject:x", activeCall(StateRinging), "caller", 1); !errors.Is(err, ErrNoPermission) {
		t.Fatal("caller must not reject")
	}
}

// 取消/拒绝只能从振铃阶段推进：这正是防止「接听与取消竞态」把 connected 改成 cancelled 的关键。
func TestPlanTransitionCancelRejectAllowedStates(t *testing.T) {
	for _, tc := range []struct{ action, user string }{
		{"cancel", "caller"},
		{"reject:busy", "callee"},
	} {
		plan, err := planTransition(tc.action, activeCall(StateRinging), tc.user, 1)
		if err != nil {
			t.Fatalf("%s: %v", tc.action, err)
		}
		for _, st := range plan.allowed {
			if st == StateConnected {
				t.Fatalf("%s must not be allowed from connected, allowed=%v", tc.action, plan.allowed)
			}
		}
	}
}

// 挂断允许 connected（正常结束）与 ringing（主叫振铃中放弃）。
func TestPlanTransitionEndAllowedStates(t *testing.T) {
	plan, err := planTransition("end:bye", activeCall(StateConnected), "caller", 42)
	if err != nil {
		t.Fatalf("end connected: %v", err)
	}
	if plan.newState != StateEnded || plan.endReason != "bye" {
		t.Fatalf("plan=%+v", plan)
	}
	found := false
	for _, st := range plan.allowed {
		if st == StateConnected {
			found = true
		}
	}
	if !found {
		t.Fatalf("end must allow connected, got %v", plan.allowed)
	}
	if _, err := planTransition("end:", activeCall(StateRinging), "callee", 42); err != nil {
		t.Fatalf("callee end ringing: %v", err)
	}
}

func TestPlanTransitionUnknownAction(t *testing.T) {
	if _, err := planTransition("acceptt", activeCall(StateRinging), "callee", 1); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("unknown action err=%v", err)
	}
}
