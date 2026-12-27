package tools

import (
	"reflect"
	"testing"

	"aim/aim-server/pkg/common/config"
)

func TestCleanupPassesDefaults(t *testing.T) {
	cfg := config.CronTask{
		CronExecuteTime:   "0 2 * * *",
		RetainChatRecords: 365,
		FileExpireTime:    15,
		DeleteObjectType:  []string{"msg-picture", "msg-file", "msg-voice", "msg-video", "msg-video-snapshot"},
		SdklogExpireTime:  28,
		SdklogObjectType:  []string{"sdklog"},
	}
	passes := cleanupPasses(cfg)
	if len(passes) != 2 {
		t.Fatalf("want 2 passes, got %d: %+v", len(passes), passes)
	}

	chat := passes[0]
	if chat.name != "chat-media" || chat.days != 15 {
		t.Fatalf("unexpected chat pass: %+v", chat)
	}
	wantChatGroups := []string{"msg-picture", "msg-file", "msg-voice", "msg-video", "msg-video-snapshot", emptyGroupMarker}
	if !reflect.DeepEqual(chat.groups, wantChatGroups) {
		t.Fatalf("chat groups = %v, want %v", chat.groups, wantChatGroups)
	}

	sdk := passes[1]
	if sdk.name != "sdklog" || sdk.days != 28 {
		t.Fatalf("unexpected sdklog pass: %+v", sdk)
	}
	if !reflect.DeepEqual(sdk.groups, []string{"sdklog"}) {
		t.Fatalf("sdklog groups = %v, want [sdklog]", sdk.groups)
	}
	for _, g := range sdk.groups {
		if g == emptyGroupMarker {
			t.Fatalf("sdklog pass must not include empty group marker")
		}
	}
}

func TestCleanupPassesDisabledPasses(t *testing.T) {
	base := config.CronTask{
		FileExpireTime:   15,
		DeleteObjectType: []string{"msg-picture"},
		SdklogExpireTime: 28,
		SdklogObjectType: []string{"sdklog"},
	}

	onlyChat := base
	onlyChat.SdklogExpireTime = 0
	if passes := cleanupPasses(onlyChat); len(passes) != 1 || passes[0].name != "chat-media" {
		t.Fatalf("want only chat pass, got %+v", passes)
	}

	onlySdk := base
	onlySdk.FileExpireTime = 0
	if passes := cleanupPasses(onlySdk); len(passes) != 1 || passes[0].name != "sdklog" {
		t.Fatalf("want only sdklog pass, got %+v", passes)
	}

	none := config.CronTask{}
	if passes := cleanupPasses(none); len(passes) != 0 {
		t.Fatalf("want no passes, got %+v", passes)
	}

	noGroups := base
	noGroups.DeleteObjectType = nil
	noGroups.SdklogObjectType = nil
	if passes := cleanupPasses(noGroups); len(passes) != 0 {
		t.Fatalf("want no passes without groups, got %+v", passes)
	}
}

func TestCleanupPassesNoDuplicateEmptyMarker(t *testing.T) {
	cfg := config.CronTask{
		FileExpireTime:   15,
		DeleteObjectType: []string{"msg-picture", emptyGroupMarker},
	}
	passes := cleanupPasses(cfg)
	if len(passes) != 1 {
		t.Fatalf("want 1 pass, got %+v", passes)
	}
	got := passes[0].groups
	if !reflect.DeepEqual(got, []string{"msg-picture", emptyGroupMarker}) {
		t.Fatalf("groups = %v", got)
	}
}
