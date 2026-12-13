package pg

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/aim-im/aim-tools/errs"
	"github.com/jackc/pgx/v5"
)

// batchSender 同时被 *pgxpool.Pool 与 pgx.Tx 满足，便于在事务内外复用批处理。
type batchSender interface {
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

// execBatch 把多条写语句合并为一个 batch 提交，减少数据库往返；
// 任一语句失败立即返回（剩余语句随 Close 丢弃）。
func execBatch(ctx context.Context, s batchSender, batch *pgx.Batch) error {
	if batch.Len() == 0 {
		return nil
	}
	br := s.SendBatch(ctx, batch)
	defer br.Close()
	for i := 0; i < batch.Len(); i++ {
		if _, err := br.Exec(); err != nil {
			return errs.Wrap(err)
		}
	}
	return nil
}


// buildSet 把 map 转换成 SQL SET 片段，键必须在允许列表内。
// 返回的占位符从 $1 开始，调用方自行追加 where 参数。
func buildSet(args map[string]any, allowed map[string]bool) ([]string, []any, error) {
	sets := make([]string, 0, len(args))
	vals := make([]any, 0, len(args))
	for k, v := range args {
		if !allowed[k] {
			return nil, nil, errs.ErrArgs.WrapMsg("unsupported column: " + k)
		}
		v = normalizeValue(v)
		vals = append(vals, v)
		sets = append(sets, fmt.Sprintf("%s=$%d", k, len(vals)))
	}
	return sets, vals, nil
}

// normalizeValue 把业务层的 map 值转换成 pgx 能识别的基础类型。
func normalizeValue(v any) any {
	switch t := v.(type) {
	case map[string]bool:
		b, _ := json.Marshal(t)
		return string(b)
	case map[string]any:
		b, _ := json.Marshal(t)
		return string(b)
	default:
		return v
	}
}

func marshalJSON(v any) []byte {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

func joinColumns(names []string) string { return strings.Join(names, ", ") }

func joinSets(sets []string) string { return strings.Join(sets, ", ") }
