package api

import (
	"strings"
	"testing"
)

func TestNormalizeStickerMarketQuery(t *testing.T) {
	cases := []struct {
		name                    string
		category, keyword, sort string
		page, pageSize          int
		wantSort                string
		wantPage, wantPageSize  int
	}{
		{"默认值", "", "", "", 0, 0, "recommend", 1, stickerDefaultPageSize},
		{"热门", "", "", "HOT", 2, 10, "hot", 2, 10},
		{"最新", "", "", "new", 1, 5, "new", 1, 5},
		{"非法排序回退推荐", "", "", "drop table", 1, 5, "recommend", 1, 5},
		{"页大小上限", "", "", "hot", 1, 500, "hot", 1, stickerMaxPageSize},
		{"页码下限", "", "", "hot", -3, 10, "hot", 1, 10},
		{"去空白", "  daily ", " cat ", "hot", 1, 10, "hot", 1, 10},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := normalizeStickerMarketQuery(tc.category, tc.keyword, tc.sort, tc.page, tc.pageSize)
			if q.Sort != tc.wantSort || q.Page != tc.wantPage || q.PageSize != tc.wantPageSize {
				t.Fatalf("got sort=%s page=%d size=%d, want sort=%s page=%d size=%d",
					q.Sort, q.Page, q.PageSize, tc.wantSort, tc.wantPage, tc.wantPageSize)
			}
		})
	}
}

func TestStickerMarketOrderIsWhitelisted(t *testing.T) {
	// 任何外部输入都必须落到默认排序，绝不原样进入 SQL。
	if got := stickerMarketOrder("featured; drop table im_sticker_pack"); got != stickerMarketOrder("recommend") {
		t.Fatalf("unsafe sort leaked into SQL: %q", got)
	}
	if !strings.Contains(stickerMarketOrder("hot"), "download_count desc") {
		t.Fatalf("hot order = %q", stickerMarketOrder("hot"))
	}
	if !strings.Contains(stickerMarketOrder("new"), "created_at desc") {
		t.Fatalf("new order = %q", stickerMarketOrder("new"))
	}
	if !strings.Contains(stickerMarketOrder("recommend"), "featured desc") {
		t.Fatalf("recommend order = %q", stickerMarketOrder("recommend"))
	}
}

func TestEscapeLike(t *testing.T) {
	if got := escapeLike("100%_off"); got != `100\%\_off` {
		t.Fatalf("escapeLike = %q", got)
	}
}

func TestNormalizeReorderPackIDs(t *testing.T) {
	got, err := normalizeReorderPackIDs([]string{" aim_mood_01 ", "aim_pets_01", "", "aim_pets_01 "})
	if err != nil {
		// 末尾带空白的 "aim_pets_01 " 与前面的 aim_pets_01 去空白后重复
		if !strings.Contains(err.Error(), "duplicate") {
			t.Fatalf("unexpected err: %v", err)
		}
	}
	if got != nil {
		t.Fatalf("duplicate ids should be rejected, got %v", got)
	}

	got, err = normalizeReorderPackIDs([]string{" aim_mood_01 ", "", "aim_pets_01"})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(got) != 2 || got[0] != "aim_mood_01" || got[1] != "aim_pets_01" {
		t.Fatalf("normalize = %v", got)
	}

	if got, err = normalizeReorderPackIDs(nil); err != nil || len(got) != 0 {
		t.Fatalf("nil input got=%v err=%v", got, err)
	}
}

func TestStickerMarketWhere(t *testing.T) {
	where, args := stickerMarketWhere(normalizeStickerMarketQuery("", "", "", 1, 20))
	if where != "where status = 'published'" || len(args) != 0 {
		t.Fatalf("empty filter where=%q args=%v", where, args)
	}

	where, args = stickerMarketWhere(normalizeStickerMarketQuery("daily", "cat", "hot", 1, 20))
	if !strings.Contains(where, "category = $1") || !strings.Contains(where, "name ilike $2") {
		t.Fatalf("where = %q", where)
	}
	if len(args) != 2 || args[0] != "daily" || args[1] != "%cat%" {
		t.Fatalf("args = %v", args)
	}
}
