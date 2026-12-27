package api

import (
	"context"
	"testing"

	"github.com/aim-im/aim-protocol/constant"
)

const (
	testUserA = "u_0192f3a4b5c607d8e9f0011223344556"
	testUserB = "u_0192f3a4b5c607d8e9f0011223344600"
)

// 回归：user_id 自带 "u_" 前缀，1.0 的 "si_<a>_<b>" 用 "_" 盲切会把
// "u" 和 "<hex>$u_<hex>" 当成收件人，导致单聊生命周期通知丢失。
func TestEphemeralSingleChatUsersResolvesBothSides(t *testing.T) {
	conv := "si_" + testUserA + "$" + testUserB
	got := ephemeralSingleChatUsers(conv)
	if len(got) != 2 || got[0] != testUserA || got[1] != testUserB {
		t.Fatalf("ephemeralSingleChatUsers(%q) = %v", conv, got)
	}
	if got := ephemeralSingleChatUsers("si_u_a_u_b"); got != nil {
		t.Fatalf("旧格式不应解析出参与人：%v", got)
	}
	if got := ephemeralSingleChatUsers("sg_g_123"); got != nil {
		t.Fatalf("群会话不应解析出单聊参与人：%v", got)
	}
	if got := ephemeralSessionType("sg_g_123"); got != constant.ReadGroupChatType {
		t.Fatalf("群会话类型 = %d", got)
	}
	if got := ephemeralSessionType(conv); got != constant.SingleChatType {
		t.Fatalf("单聊会话类型 = %d", got)
	}
}

// 回归：ReactionApi.canAccessConversation 曾按 "_" 切分后逐段比对 uid，
// 由于 user_id 形如 "u_<hex>"，任何真实用户都匹配不上，单聊恒定拒绝。
func TestCanAccessConversationSingleChat(t *testing.T) {
	r := &ReactionApi{}
	conv := "si_" + testUserA + "$" + testUserB
	for _, uid := range []string{testUserA, testUserB} {
		ok, err := r.canAccessConversation(context.Background(), uid, conv)
		if err != nil || !ok {
			t.Fatalf("成员 %s 应可访问，ok=%v err=%v", uid, ok, err)
		}
	}
	if ok, err := r.canAccessConversation(context.Background(), "u_0192ffffffffffffffffffffffffffff", conv); err != nil || ok {
		t.Fatalf("非成员不应可访问，ok=%v err=%v", ok, err)
	}
	// 旧格式无法解析出成员，必须拒绝而不是放行。
	if ok, _ := r.canAccessConversation(context.Background(), testUserA, "si_u_a_u_b"); ok {
		t.Fatal("旧格式不应被放行")
	}
	// 通知会话不允许通过 Reaction 探测。
	if ok, _ := r.canAccessConversation(context.Background(), testUserA, "n_"+testUserA+"$"+testUserB); ok {
		t.Fatal("通知会话不应被放行")
	}
}
