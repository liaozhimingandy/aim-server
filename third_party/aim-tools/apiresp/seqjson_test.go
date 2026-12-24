package apiresp

import (
	"encoding/json"
	"strings"
	"testing"
)

// 超过 JS 安全整数范围（2^53-1 = 9007199254740991）的序列号必须原样输出为字符串。
func TestStringifySeqsBeyondSafeInteger(t *testing.T) {
	src := []byte(`{"msg":{"seq":9007199254740993,"maxSeq":9007199254740995,"minSeq":1,"msgId":"m1"}}`)
	out := StringifySeqs(src)

	var got map[string]map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	msg := got["msg"]
	if v, ok := msg["seq"].(string); !ok || v != "9007199254740993" {
		t.Fatalf("seq = %#v, want string 9007199254740993", msg["seq"])
	}
	if v, ok := msg["maxSeq"].(string); !ok || v != "9007199254740995" {
		t.Fatalf("maxSeq = %#v", msg["maxSeq"])
	}
	if v, ok := msg["minSeq"].(string); !ok || v != "1" {
		t.Fatalf("minSeq = %#v", msg["minSeq"])
	}
	if v, ok := msg["msgId"].(string); !ok || v != "m1" {
		t.Fatalf("msgId 不应被改写: %#v", msg["msgId"])
	}
}

func TestStringifySeqsArraysAndCase(t *testing.T) {
	src := []byte(`{"seqs":[1,9007199254740999],"list":[{"Seq":7,"HasReadSeq":8}],"sequence":5,"sendTime":123}`)
	out := string(StringifySeqs(src))

	for _, want := range []string{`"seqs":["1","9007199254740999"]`, `"Seq":"7"`, `"HasReadSeq":"8"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("输出缺少 %s，实际：%s", want, out)
		}
	}
	// 名字相近但语义不同的字段不能被改写
	for _, unwanted := range []string{`"sequence":5`, `"sendTime":123`} {
		if !strings.Contains(out, unwanted) {
			t.Fatalf("误改字段 %s，实际：%s", unwanted, out)
		}
	}
}

func TestNumericizeSeqsForBinding(t *testing.T) {
	src := []byte(`{"seq":"9007199254740993","seqs":["1","2"],"hasReadSeq":"12","other":"x"}`)
	out := string(NumericizeSeqs(src))
	for _, want := range []string{`"seq":9007199254740993`, `"seqs":[1,2]`, `"hasReadSeq":12`, `"other":"x"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("输出缺少 %s，实际：%s", want, out)
		}
	}
}

func TestSeqTransformIgnoresInvalidJSON(t *testing.T) {
	bad := []byte(`{"seq":`)
	if string(StringifySeqs(bad)) != string(bad) {
		t.Fatal("非法 JSON 必须原样返回")
	}
	noSeq := []byte(`{"a":1}`)
	if string(StringifySeqs(noSeq)) != string(noSeq) {
		t.Fatal("没有 seq 字段时不应重排 JSON")
	}
}

func TestApiResponseMarshalStringifiesSeq(t *testing.T) {
	resp := ApiSuccess(map[string]any{"seq": int64(9007199254740993), "conversationId": "si_a_b"})
	b, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(b), `"seq":"9007199254740993"`) {
		t.Fatalf("ApiResponse 未字符串化 seq：%s", string(b))
	}
}