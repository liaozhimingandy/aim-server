package msggateway

import (
	"testing"
	"time"
)

func TestGatewayReadTimeoutCoversSDKMaxHeartbeat(t *testing.T) {
	maxJitteredF := float64(300*time.Second) * 1.10
	maxJittered := time.Duration(maxJitteredF)
	if nativePongWait <= maxJittered+20*time.Second {
		t.Fatalf("nativePongWait=%v must cover max jittered heartbeat %v + 20s ack timeout", nativePongWait, maxJittered)
	}
	if pingPeriod <= 0 || pingPeriod >= pongWait {
		t.Fatalf("web pingPeriod=%v must be less than pongWait=%v", pingPeriod, pongWait)
	}
}
