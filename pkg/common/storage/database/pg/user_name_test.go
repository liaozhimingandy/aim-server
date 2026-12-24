package pg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"aim/aim-server/pkg/common/storage/database"
)

// TestUserNameStore 验证用户名的真实数据库行为：
// 并发同名只能成功一个、大小写不敏感、改名后旧名释放、非法格式被 CHECK 约束拦住。
func TestUserNameStore(t *testing.T) {
	dsn := os.Getenv("AIM_TEST_DSN")
	if dsn == "" {
		t.Skip("AIM_TEST_DSN not set; skipping user name store integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	db, err := openDSN(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	suffix := time.Now().Format("150405000")
	userA := "u_test_name_a_" + suffix
	userB := "u_test_name_b_" + suffix
	userC := "u_test_name_c_" + suffix
	for _, id := range []string{userA, userB, userC} {
		if _, err := db.Pool.Exec(ctx,
			`insert into im_user(user_id, nickname, create_time, update_time) values($1,$1,now(),now())
			 on conflict (user_id) do nothing`, id); err != nil {
			t.Fatalf("seed user %s: %v", id, err)
		}
	}
	defer func() {
		_, _ = db.Pool.Exec(ctx, `delete from im_user where user_id = any($1)`, []string{userA, userB, userC})
	}()

	store := &UserStore{db: db}
	nameA := "User" + suffix   // 首字符大写，验证规范化
	nameAlow := "user" + suffix

	// 1) 设置成功
	if err := store.SetUserName(ctx, userA, nameA); err != nil {
		t.Fatalf("设置用户名失败: %v", err)
	}
	got, err := store.GetUserName(ctx, userA)
	if err != nil || got != nameA {
		t.Fatalf("读取用户名 = %q, err=%v; want %q", got, err, nameA)
	}

	// 2) 大小写不敏感：另一个用户用全小写设置同名必须失败
	if err := store.SetUserName(ctx, userB, nameAlow); !errors.Is(err, database.ErrDuplicateKey) {
		t.Fatalf("大小写不同的同名必须冲突，实际 err=%v", err)
	}

	// 3) 并发同名：A 改成新名，B 与 C 同时抢该新名，只能一个成功
	newName := fmt.Sprintf("racer%s", suffix)
	if err := store.SetUserName(ctx, userA, newName); err != nil {
		t.Fatalf("A 改名为 %s 失败: %v", newName, err)
	}
	// 先释放，制造真正的竞争
	if err := store.SetUserName(ctx, userA, ""); err != nil {
		t.Fatalf("A 清除用户名失败: %v", err)
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	success := 0
	wg.Add(2)
	for _, id := range []string{userB, userC} {
		go func(uid string) {
			defer wg.Done()
			if err := store.SetUserName(ctx, uid, newName); err == nil {
				mu.Lock()
				success++
				mu.Unlock()
			} else if !errors.Is(err, database.ErrDuplicateKey) {
				t.Errorf("并发争抢出现非预期错误: %v", err)
			}
		}(id)
	}
	wg.Wait()
	if success != 1 {
		t.Fatalf("并发抢同一个用户名，成功数 = %d, want 1", success)
	}

	// 4) 改名后旧名释放：把持有者改走，A 应能重新拿到 newName
	var holder string
	if err := db.Pool.QueryRow(ctx,
		`select user_id from im_user where lower(user_name) = lower($1)`, newName).Scan(&holder); err != nil {
		t.Fatalf("查持有者失败: %v", err)
	}
	if err := store.SetUserName(ctx, holder, ""); err != nil {
		t.Fatalf("释放用户名失败: %v", err)
	}
	if err := store.SetUserName(ctx, userA, newName); err != nil {
		t.Fatalf("释放后重新占用应成功: %v", err)
	}

	// 5) 非法格式被数据库 CHECK 约束拦住（绕过服务层校验的写入也必须失败）
	if err := store.SetUserName(ctx, userB, "1abc"); err == nil {
		t.Fatal("首字符为数字应被 CHECK 约束拒绝")
	}
	if err := store.SetUserName(ctx, userB, "ab"); err == nil {
		t.Fatal("长度不足应被 CHECK 约束拒绝")
	}

	// 6) 按用户名精确搜索（大小写不敏感）：A 在第 4 步已持有 newName
	found, err := store.FindByUserName(ctx, newName)
	if err != nil {
		t.Fatalf("按用户名搜索失败: %v", err)
	}
	if found.UserID != userA {
		t.Fatalf("搜索结果 userID = %s, want %s", found.UserID, userA)
	}
}