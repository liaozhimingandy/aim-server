package msgcontent

import "testing"

func TestReactionValidateAllowsWhitelist(t *testing.T) {
	for _, emoji := range AllowedReactions {
		r := Reaction{MessageID: "srv-1", ConversationID: "si_a_b", Emoji: emoji, Action: ReactionActionAdd}
		if err := r.Validate(); err != nil {
			t.Fatalf("emoji %q should be allowed: %v", emoji, err)
		}
	}
}

func TestReactionValidateRejectsUnknownEmoji(t *testing.T) {
	r := Reaction{MessageID: "srv-1", Emoji: "x", Action: ReactionActionAdd}
	if err := r.Validate(); err == nil {
		t.Fatal("unknown emoji must be rejected")
	}
}

func TestReactionValidateRejectsMissingMessageID(t *testing.T) {
	r := Reaction{Emoji: "👍", Action: ReactionActionAdd}
	if err := r.Validate(); err == nil {
		t.Fatal("missing messageID must be rejected")
	}
}

func TestReactionValidateRejectsBadAction(t *testing.T) {
	r := Reaction{MessageID: "srv-1", Emoji: "👍", Action: "toggle"}
	if err := r.Validate(); err == nil {
		t.Fatal("unknown action must be rejected")
	}
}

func TestParseReactionTrimsAndValidates(t *testing.T) {
	r, err := ParseReaction(`{"messageID":" srv-9 ","conversationID":"sg_g1","emoji":"❤️","action":"add"}`)
	if err != nil {
		t.Fatalf("should parse: %v", err)
	}
	if r.MessageID != "srv-9" {
		t.Fatalf("messageID should be trimmed, got %q", r.MessageID)
	}
	if r.ConversationID != "sg_g1" {
		t.Fatalf("conversationID mismatch: %q", r.ConversationID)
	}
}

func TestParseReactionRejectsBrokenJSON(t *testing.T) {
	if _, err := ParseReaction(`{"messageID":`); err == nil {
		t.Fatal("broken json must be rejected")
	}
}

func TestAggregateReactionsKeepsWhitelistOrderAndDedupes(t *testing.T) {
	rows := []ReactionRow{
		{MessageID: "m1", UserID: "u1", Emoji: "🙏"},
		{MessageID: "m1", UserID: "u2", Emoji: "👍"},
		{MessageID: "m1", UserID: "u1", Emoji: "👍"},
		{MessageID: "m1", UserID: "u1", Emoji: "👍"}, // 重复行按 (message,user,emoji) 去重
	}
	summary := AggregateReactions(rows)
	if len(summary) != 2 {
		t.Fatalf("expect 2 emoji groups, got %d", len(summary))
	}
	// 白名单顺序：👍 在 🙏 之前
	if summary[0].Emoji != "👍" || summary[0].Count != 2 {
		t.Fatalf("first group should be 👍 x2, got %+v", summary[0])
	}
	if len(summary[0].UserIDs) != 2 {
		t.Fatalf("👍 should have 2 distinct users, got %v", summary[0].UserIDs)
	}
	if summary[1].Emoji != "🙏" || summary[1].Count != 1 {
		t.Fatalf("second group should be 🙏 x1, got %+v", summary[1])
	}
}

func TestAggregateReactionsEmpty(t *testing.T) {
	if got := AggregateReactions(nil); got != nil {
		t.Fatalf("empty input should return nil, got %v", got)
	}
}
