package push

import (
	"reflect"
	"testing"

	"github.com/aim-im/aim-protocol/sdkws"
)

func TestPartitionAtMentionRecipients(t *testing.T) {
	msg := &sdkws.MsgData{Content: []byte(`{"text":"@Bob 看一下","atUserList":["bob"],"mentions":[{"type":"user","userID":"bob","displayName":"Bob","start":0,"length":4,"order":0}]}`)}
	mentioned, others, text := partitionAtMentionRecipients(msg, []string{"bob", "alice", "carol"})
	if text != "@Bob 看一下" {
		t.Fatalf("unexpected text: %q", text)
	}
	if !reflect.DeepEqual(mentioned, []string{"bob"}) || !reflect.DeepEqual(others, []string{"alice", "carol"}) {
		t.Fatalf("unexpected partition: mentioned=%v others=%v", mentioned, others)
	}

	allMsg := &sdkws.MsgData{Content: []byte(`{"text":"@所有人 开会","atUserList":["AtAllTag"],"mentions":[{"type":"all","displayName":"所有人","start":0,"length":4,"order":0}]}`)}
	mentioned, others, _ = partitionAtMentionRecipients(allMsg, []string{"bob", "alice"})
	if !reflect.DeepEqual(mentioned, []string{"bob", "alice"}) || len(others) != 0 {
		t.Fatalf("@all should include every recipient: mentioned=%v others=%v", mentioned, others)
	}

	legacy := &sdkws.MsgData{Content: []byte(`{"text":"hi @bob","atUserList":["bob"]}`)}
	mentioned, others, _ = partitionAtMentionRecipients(legacy, []string{"bob", "alice"})
	if !reflect.DeepEqual(mentioned, []string{"bob"}) || !reflect.DeepEqual(others, []string{"alice"}) {
		t.Fatalf("legacy partition failed: mentioned=%v others=%v", mentioned, others)
	}
}
