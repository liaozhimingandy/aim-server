package msg

import (
	"errors"
	"testing"

	"aim/aim-server/pkg/common/msgcontent"
	"aim/aim-server/pkg/common/servererrs"
	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-protocol/sdkws"
)

func TestVerifyGroupAtTextMessagePermissions(t *testing.T) {
	members := map[string]struct{}{"owner": {}, "admin": {}, "member": {}, "member2": {}}
	allContent := []byte(`{"text":"@所有人 明天开会","atUserList":["AtAllTag"],"mentions":[{"type":"all","displayName":"所有人","start":0,"length":4,"order":0}]}`)
	userContent := []byte(`{"text":"@member 你好","atUserList":["member"],"mentions":[{"type":"user","userID":"member","displayName":"member","start":0,"length":7,"order":0}]}`)

	for _, role := range []int32{constant.GroupOwner, constant.GroupAdmin} {
		data := &sdkws.MsgData{ContentType: constant.AtText, Content: allContent, AtUserIDList: []string{"forged"}}
		if err := verifyGroupAtTextMessage(data, role, members); err != nil {
			t.Fatalf("role %d should mention all: %v", role, err)
		}
		if len(data.AtUserIDList) != 1 || data.AtUserIDList[0] != constant.AtAllString {
			t.Fatalf("AtUserIDList not overwritten: %#v", data.AtUserIDList)
		}
	}
	ordinary := &sdkws.MsgData{ContentType: constant.AtText, Content: allContent}
	if err := verifyGroupAtTextMessage(ordinary, 20, members); err == nil {
		t.Fatal("ordinary member must not mention all")
	} else if !errors.Is(err, servererrs.ErrNoPermission) && !containsPermission(err) {
		t.Fatalf("expected no permission error, got %v", err)
	}

	data := &sdkws.MsgData{ContentType: constant.AtText, Content: userContent, AtUserIDList: []string{"forged", "owner"}}
	if err := verifyGroupAtTextMessage(data, 20, members); err != nil {
		t.Fatalf("ordinary member mention failed: %v", err)
	}
	if len(data.AtUserIDList) != 1 || data.AtUserIDList[0] != "member" {
		t.Fatalf("AtUserIDList was not replaced by content-derived target: %#v", data.AtUserIDList)
	}

	nonMember := []byte(`{"text":"@ghost hi","atUserList":["ghost"],"mentions":[{"type":"user","userID":"ghost","displayName":"ghost","start":0,"length":6,"order":0}]}`)
	if err := verifyGroupAtTextMessage(&sdkws.MsgData{ContentType: constant.AtText, Content: nonMember}, 20, members); err == nil {
		t.Fatal("non-member mention must fail")
	}
	badMismatch := []byte(`{"text":"@member hi","atUserList":["other"],"mentions":[{"type":"user","userID":"owner","displayName":"member","start":0,"length":7,"order":0}]}`)
	if err := verifyGroupAtTextMessage(&sdkws.MsgData{ContentType: constant.AtText, Content: badMismatch}, 20, members); err == nil {
		t.Fatal("mismatched atUserList must fail")
	}
}

func TestVerifyGroupAtTextLegacy(t *testing.T) {
	members := map[string]struct{}{"owner": {}, "member": {}}
	legacy := &sdkws.MsgData{ContentType: constant.AtText, Content: []byte(`{"text":"hi @member","atUserList":["member","ghost"]}`), AtUserIDList: []string{"forged"}}
	if err := verifyGroupAtTextMessage(legacy, 20, members); err == nil {
		t.Fatal("legacy mention with non-member must fail")
	}
	legacy = &sdkws.MsgData{ContentType: constant.AtText, Content: []byte(`{"text":"hi @member","atUserList":["member"]}`)}
	if err := verifyGroupAtTextMessage(legacy, 20, members); err != nil {
		t.Fatalf("legacy valid mention failed: %v", err)
	}
	if len(legacy.AtUserIDList) != 1 || legacy.AtUserIDList[0] != "member" {
		t.Fatalf("legacy AtUserIDList not set: %#v", legacy.AtUserIDList)
	}
	all := &sdkws.MsgData{ContentType: constant.AtText, Content: []byte(`{"text":"@所有人","atUserList":["AtAllTag"]}`)}
	if err := verifyGroupAtTextMessage(all, 20, members); err == nil {
		t.Fatal("legacy ordinary member @all must fail")
	}
	if err := verifyGroupAtTextMessage(all, constant.GroupOwner, members); err != nil {
		t.Fatalf("legacy owner @all failed: %v", err)
	}
}

func containsPermission(err error) bool {
	return err != nil && (errors.Is(err, msgcontent.ErrAtAllPermission))
}
