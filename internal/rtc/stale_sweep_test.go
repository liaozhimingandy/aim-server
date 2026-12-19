package rtc

import (
	"testing"
	"time"
)

// 年轻通话（Room 可能只是还没被自动创建）即使没有 Webhook 证据也必须保守跳过。
func TestShouldCountRoomMissingByAgeYoungCallSkips(t *testing.T) {
	if shouldCountRoomMissingByAge(false, 10*time.Second, 120*time.Second) {
		t.Fatal("young call without evidence must be skipped")
	}
}

// 超过宽限期后，即便 room_started Webhook 从未上报，也必须计入缺失轮次。
func TestShouldCountRoomMissingByAgeOldCallCountsWithoutEvidence(t *testing.T) {
	if !shouldCountRoomMissingByAge(false, 121*time.Second, 120*time.Second) {
		t.Fatal("call older than grace must count even without webhook evidence")
	}
}

// 有证据时不受时长影响。
func TestShouldCountRoomMissingByAgeEvidenceAlwaysCounts(t *testing.T) {
	if !shouldCountRoomMissingByAge(true, time.Second, 120*time.Second) {
		t.Fatal("evidenced room missing must count immediately")
	}
	if !shouldCountRoomMissingByAge(true, 0, 120*time.Second) {
		t.Fatal("evidenced room missing must count even at age 0")
	}
}

// 关掉宽限（<=0）等价于"只要缺 Room 就计入"，便于线上应急。
func TestShouldCountRoomMissingByAgeZeroGrace(t *testing.T) {
	if !shouldCountRoomMissingByAge(false, 0, 0) {
		t.Fatal("zero grace must count missing rooms immediately")
	}
}

func TestIsStaleByLastActivity(t *testing.T) {
	const hourMS = int64(3600_000)
	now := int64(1_700_000_000_000)
	cases := []struct {
		name           string
		now, last, ttl int64
		want           bool
	}{
		{"fresh", now, now - 60_000, hourMS, false},
		{"exactly at threshold", now, now - hourMS, hourMS, true},
		{"long forgotten", now, now - 3*hourMS, hourMS, true},
		{"unknown activity", now, 0, hourMS, false},
		{"disabled", now, now - 10*hourMS, 0, false},
	}
	for _, c := range cases {
		if got := isStaleByLastActivity(c.now, c.last, c.ttl); got != c.want {
			t.Fatalf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}
