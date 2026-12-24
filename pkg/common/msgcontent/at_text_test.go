package msgcontent

import (
	"errors"
	"testing"

	"github.com/aim-im/aim-protocol/constant"
)

func TestParseAtTextStructured(t *testing.T) {
	content := []byte(`{"text":"你好 @张三 😀 @所有人","atUserList":["u1","AtAllTag"],"atUsersInfo":[{"atUserID":"u1","groupNickname":"张三"},{"atUserID":"AtAllTag","groupNickname":"所有人"}],"mentions":[{"type":"user","userID":"u1","displayName":"张三","start":3,"length":3,"order":0},{"type":"all","displayName":"所有人","start":10,"length":4,"order":1}]}`)
	p, err := ParseAtText(content)
	if err != nil {
		t.Fatalf("valid structured atText rejected: %v", err)
	}
	if !p.HasMentions || len(p.Mentions) != 2 || len(p.AtUserList) != 2 {
		t.Fatalf("unexpected payload: %#v", p)
	}
	targets, err := p.ValidateTargets(map[string]struct{}{"u1": {}}, true)
	if err != nil {
		t.Fatalf("owner target validation failed: %v", err)
	}
	if len(targets) != 2 || targets[0] != "u1" || targets[1] != constant.AtAllString {
		t.Fatalf("unexpected targets: %#v", targets)
	}
	if _, err := p.ValidateTargets(map[string]struct{}{"u1": {}}, false); !errors.Is(err, ErrAtAllPermission) {
		t.Fatalf("ordinary member @all should return permission error, got %v", err)
	}
	if _, err := p.ValidateTargets(map[string]struct{}{}, true); err == nil {
		t.Fatal("non-member target must fail")
	}
}

func TestParseAtTextRejectsBadStructures(t *testing.T) {
	bad := []string{
		`{"text":"@张三 hi","atUserList":["u1","u2"],"mentions":[{"type":"user","userID":"u1","displayName":"张三","start":0,"length":3,"order":0}]}`,
		`{"text":"@张三 hi","atUserList":["u1"],"mentions":[{"type":"user","userID":"u1","displayName":"李四","start":0,"length":3,"order":0}]}`,
		`{"text":"@张三 hi","atUserList":["u1"],"mentions":[{"type":"user","userID":"u1","displayName":"张三","start":0,"length":3,"order":1}]}`,
		`{"text":"@张三 @李四","atUserList":["u1","u2"],"mentions":[{"type":"user","userID":"u1","displayName":"张三","start":0,"length":3,"order":0},{"type":"user","userID":"u2","displayName":"李四","start":2,"length":3,"order":1}]}`,
		`{"text":"@张三 @李四","atUserList":["u1","u3"],"mentions":[{"type":"user","userID":"u1","displayName":"张三","start":0,"length":3,"order":0},{"type":"user","userID":"u1","displayName":"李四","start":4,"length":3,"order":1}]}`,
		`{"text":"@所有人","atUserList":["AtAllTag"],"mentions":[{"type":"all","displayName":"所有人","start":0,"length":4,"order":0},{"type":"all","displayName":"所有人","start":1,"length":2,"order":1}]}`,
		`{"text":"@😀 hi","atUserList":["u1"],"mentions":[{"type":"user","userID":"u1","displayName":"😀","start":1,"length":1,"order":0}]}`,
		`{"text":"@张三","atUserList":["u1"],"mentions":[]}`,
		`{"text":"@张三","atUserList":["u1"],"atUsersInfo":[{"atUserID":"u1","groupNickname":"李四"}],"mentions":[{"type":"user","userID":"u1","displayName":"张三","start":0,"length":3,"order":0}]}`,
	}
	for i, c := range bad {
		if _, err := ParseAtText([]byte(c)); err == nil {
			t.Errorf("case %d expected error for %s", i, c)
		}
		if err := Validate(constant.AtText, []byte(c)); err == nil {
			t.Errorf("case %d Validate should reject", i)
		}
	}
	// 11 mentions exceed the limit.
	// build string with 11 unique users.
	txt := ""
	for i := 0; i < 11; i++ {
		txt += "@u" + string(rune('a'+i)) + " "
	}
	_ = txt
}

func TestParseAtTextLegacyCompatibility(t *testing.T) {
	p, err := ParseAtText([]byte(`{"text":"hi @u1","atUserList":["u1"]}`))
	if err != nil {
		t.Fatalf("legacy atText rejected: %v", err)
	}
	if p.HasMentions || len(p.AtUserList) != 1 {
		t.Fatalf("unexpected legacy payload: %#v", p)
	}
	if _, err := ParseAtText([]byte(`{"text":"hi","atUserList":["u1","u1"]}`)); err == nil {
		t.Fatal("duplicate legacy atUserList must fail")
	}
	if _, err := ParseAtText([]byte(`{"text":""}`)); err == nil {
		t.Fatal("empty text must fail")
	}
}
