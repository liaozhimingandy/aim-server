package rtc

import (
	"errors"
	"testing"
)

func TestAuthorizeDeviceBindsCallerAndCallee(t *testing.T) {
	connected := &Call{
		CallID: "c1", CallerID: "probe_a", CalleeID: "probe_b",
		CallerDevice: "devA1", CalleeDevice: "devB1", State: StateConnected,
	}
	tests := []struct {
		name   string
		call   *Call
		user   string
		device string
		want   error
	}{
		{"caller own device", connected, "probe_a", "devA1", nil},
		{"caller other device", connected, "probe_a", "devA9", ErrDeviceUnauthorized},
		{"callee accepted device", connected, "probe_b", "devB1", nil},
		{"callee other device", connected, "probe_b", "devB9", ErrDeviceUnauthorized},
		{"callee empty device", connected, "probe_b", "", ErrInvalidArgs},
		{"stranger", connected, "probe_c", "devB1", ErrNoPermission},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := authorizeDevice(tt.call, tt.user, tt.device); !errors.Is(err, tt.want) {
				t.Fatalf("authorizeDevice() = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestAuthorizeDeviceCalleeBeforeAccept(t *testing.T) {
	ringing := &Call{
		CallID: "c1", CallerID: "probe_a", CalleeID: "probe_b",
		CallerDevice: "devA1", State: StateRinging,
	}
	if err := authorizeDevice(ringing, "probe_b", "devB1"); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("callee token before accept = %v, want ErrStateConflict", err)
	}
	if err := authorizeDevice(ringing, "probe_a", "devA1"); err != nil {
		t.Fatalf("caller token while ringing = %v, want nil", err)
	}
}

func TestParticipantIdentityStablePerDevice(t *testing.T) {
	if participantIdentity("probe_b", "devB1") != "probe_b_devB1" {
		t.Fatal("identity should be userID_deviceID")
	}
	if participantIdentity("probe_b", "devB1") == participantIdentity("probe_b", "devB9") {
		t.Fatal("different devices must map to different participant identities")
	}
}
