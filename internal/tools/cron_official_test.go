package tools

import (
	"context"
	"testing"

	"github.com/robfig/cron/v3"
)

// TestRegisterOfficialAccountTasks 守住一个容易致命的小坑：
// cron.New() 用标准 5 段解析，写成 6 段（带秒）会让 AddFunc 返回错误，
// 进而让整个 cron 服务起不来。这里断言三条任务都能注册成功。
func TestRegisterOfficialAccountTasks(t *testing.T) {
	srv := &cronServer{ctx: context.Background(), cron: cron.New()}
	if err := srv.registerOfficialAccountTasks(); err != nil {
		t.Fatalf("register official account tasks: %v", err)
	}
	entries := srv.cron.Entries()
	if len(entries) != 3 {
		t.Fatalf("expected 3 official account cron entries, got %d", len(entries))
	}
	for _, e := range entries {
		if e.Schedule == nil {
			t.Fatal("cron entry has nil schedule")
		}
	}
}