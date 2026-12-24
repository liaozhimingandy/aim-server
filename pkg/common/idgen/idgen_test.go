package idgen

import (
	"testing"
)

func TestNewFormat(t *testing.T) {
	id := New()
	if len(id) != 32 {
		t.Fatalf("id length = %d, want 32: %s", len(id), id)
	}
	for _, r := range id {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			t.Fatalf("id contains non-hex char %q: %s", r, id)
		}
	}
	// 版本位必须是 7。
	if id[12] != '7' {
		t.Fatalf("version nibble = %c, want 7: %s", id[12], id)
	}
	// 变体位必须是 8/9/a/b。
	switch id[16] {
	case '8', '9', 'a', 'b':
	default:
		t.Fatalf("variant nibble = %c, want 8..b: %s", id[16], id)
	}
}

func TestNewMonotonicAndUnique(t *testing.T) {
	const n = 5000
	ids := make([]string, n)
	for i := range ids {
		ids[i] = New()
	}
	for i := 1; i < n; i++ {
		if ids[i] <= ids[i-1] {
			t.Fatalf("id not increasing at %d: %s <= %s", i, ids[i], ids[i-1])
		}
	}
}

func TestNewWithPrefix(t *testing.T) {
	id := NewWithPrefix("u_")
	if len(id) != 34 || id[:2] != "u_" {
		t.Fatalf("prefixed id = %s", id)
	}
}

func TestNewRandom(t *testing.T) {
	s1, err := NewRandom(16)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := NewRandom(16)
	if err != nil {
		t.Fatal(err)
	}
	if len(s1) != 32 || s1 == s2 {
		t.Fatalf("random ids invalid: %s %s", s1, s2)
	}
}
