package convid

import "testing"

const (
	ua = "u_0192f3a4b5c607d8e9f0011223344556"
	ub = "u_0192f3a4b5c607d8e9f0011223344600"
)

func TestSingleIsOrderIndependent(t *testing.T) {
	if got, want := Single(ua, ub), Single(ub, ua); got != want {
		t.Fatalf("双方推导必须一致：%q != %q", got, want)
	}
	if got := Single(ua, ub); got[:3] != "si_" || got[3:len(ua)+3] != ua {
		t.Fatalf("字典序小的在前：%q", got)
	}
	// u_aim_team 这种人工 ID 字典序排在 uuid 之后，必须被排到后段。
	got := Single("u_aim_team", ua)
	if got != "si_"+ua+"$u_aim_team" {
		t.Fatalf("unexpected: %q", got)
	}
}

func TestSplitSingleRoundTrip(t *testing.T) {
	id := Single(ua, ub)
	a, b, ok := SplitSingle(id)
	if !ok || a != ua || b != ub {
		t.Fatalf("解析失败：%q → %q,%q,%v", id, a, b, ok)
	}
	// 含下划线的成员不能再被 "_" 误切：解析必须还原成两个完整 user_id。
	if got := Single(a, b); got != id {
		t.Fatalf("回推不一致：%q != %q", got, id)
	}
}

func TestSplitSingleRejectsLegacyAndGarbage(t *testing.T) {
	cases := []string{
		"si_u_a_u_b", // 1.0 旧格式，无法无歧义解析
		"si_u_a",     // 缺成员
		"si_$u_b",    // 空成员
		"sg_0192abc", // 群会话
		"n_u_a$u_b",  // 通知会话
		"",           //
	}
	for _, c := range cases {
		if _, _, ok := SplitSingle(c); ok {
			t.Fatalf("%q 不应被解析成单聊会话", c)
		}
	}
}

func TestNotificationAndGroup(t *testing.T) {
	if got := Notification(ub, ua); got != "n_"+ua+"$"+ub {
		t.Fatalf("notification=%q", got)
	}
	if got := NotificationOfSingle(Single(ua, ub)); got != "n_"+ua+"$"+ub {
		t.Fatalf("notification of single=%q", got)
	}
	if got := NotificationOfSingle("sg_g_123"); got != "" {
		t.Fatalf("群会话不应生成单聊通知 ID：%q", got)
	}
	if got := NotificationGroup("g_123"); got != "n_g_123" {
		t.Fatalf("group notification=%q", got)
	}
	if got := Group("g_123"); got != "sg_g_123" {
		t.Fatalf("group conversation=%q", got)
	}
	if got := GroupIDOf("sg_g_123"); got != "g_123" {
		t.Fatalf("groupIDOf=%q", got)
	}
	if got := SelfNotification(ua); got != "n_"+ua+"$"+ua {
		t.Fatalf("self notification=%q", got)
	}
}

func TestIsGroupAndNotification(t *testing.T) {
	if !IsGroup("sg_g_1") || !IsGroup("g_g_1") || IsGroup("si_a$b") {
		t.Fatal("群会话判定错误")
	}
	if !IsNotification("n_a$b") || IsNotification("sn_a$b") || IsNotification("si_a$b") {
		t.Fatal("通知会话判定错误")
	}
	// 群会话 ID 里不会出现 "$"，保证不会被误判成单聊复合键。
	if _, _, ok := SplitSingle(Group("g_1")); ok {
		t.Fatal("群会话不应被解析成单聊")
	}
}
