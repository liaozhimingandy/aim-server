package msggateway

import (
	"errors"
	"sync"
	"testing"
)

// TestClientClosedErrConcurrentAccess 验证关闭原因的写入与读取并发安全，
// 复现 ResetClient/readMessage 之间原有的数据竞争路径。
func TestClientClosedErrConcurrentAccess(t *testing.T) {
	c := &Client{}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			c.setClosedErr(errors.New("probe"))
		}(i)
		go func() {
			defer wg.Done()
			_ = c.ClosedErr()
		}()
	}
	wg.Wait()
	c.setClosedErr(nil)
	if err := c.ClosedErr(); err != nil {
		t.Fatalf("expected nil after reset, got %v", err)
	}
}
