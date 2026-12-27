package username

import "testing"

func TestValidateFormat(t *testing.T) {
	valid := []string{"zhangsan", "ZhangSan", "zhangsan88", "aim_user", "hello2026", "user_123", "abc"}
	for _, name := range valid {
		if r := Validate(name); r != "" {
			t.Fatalf("%q 应为合法用户名，实际原因 %q", name, r)
		}
	}

	invalid := []string{"ab", "123456", "_admin", "user name", "user@name", "张三", "user😀", "-abc", "abc-", ""}
	for _, name := range invalid {
		if r := Validate(name); r == "" {
			t.Fatalf("%q 应被拒绝，实际通过", name)
		}
	}

	// 边界长度
	if r := Validate("abcdefghijklmnopqrstuvwxyz012345"); r != "" { // 32
		t.Fatalf("32 位应合法，实际 %q", r)
	}
	if r := Validate("abcdefghijklmnopqrstuvwxyz0123456"); r != ReasonInvalid { // 33
		t.Fatalf("33 位应拒绝，实际 %q", r)
	}
}

func TestReserved(t *testing.T) {
	for _, name := range []string{"admin", "Admin", "SYSTEM", "aim", "support"} {
		if r := Validate(name); r != ReasonReserved {
			t.Fatalf("%q 应为保留字，实际 %q", name, r)
		}
	}
}

func TestNormalizeCaseInsensitive(t *testing.T) {
	// 大小写不同视为同一个用户名：规范化后必须完全相等
	if Normalize("ZhangSan") != Normalize("zhangsan") || Normalize("ZHANGSAN") != "zhangsan" {
		t.Fatal("规范化必须大小写不敏感")
	}
}
