package msggateway

import (
	"sync"
	"testing"
	"time"
)

func TestUserMapGetAllReturnsCopy(t *testing.T) {
	m := newUserMap()
	m.Set("u1", &Client{UserID: "u1", PlatformID: 1})
	got, ok := m.GetAll("u1")
	if !ok || len(got) != 1 {
		t.Fatalf("unexpected GetAll result: ok=%v len=%d", ok, len(got))
	}
	m.Set("u1", &Client{UserID: "u1", PlatformID: 2})
	if len(got) != 1 {
		t.Fatalf("GetAll snapshot was mutated by later Set, len=%d", len(got))
	}
	if fresh, _ := m.GetAll("u1"); len(fresh) != 2 {
		t.Fatalf("want 2 clients, got %d", len(fresh))
	}
}

// 并发推进在线状态与读取快照，配合 -race 验证不再有锁外写。
func TestUserMapConcurrentStatus(t *testing.T) {
	m := newUserMap()
	const users = 32
	var wg sync.WaitGroup
	for i := 0; i < users; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			userID := string(rune('a' + i%26))
			m.Set(userID, &Client{UserID: userID, PlatformID: i%5 + 1})
		}(i)
	}
	for i := 0; i < users; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			now := time.Now()
			_ = m.GetAllUserStatus(now.Add(-time.Minute), now)
			_, _ = m.GetAll("a")
		}()
	}
	wg.Wait()
}
