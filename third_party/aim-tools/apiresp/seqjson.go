// Copyright © 2024 AIM. All rights reserved.
//
// AIM 数据库整改 D1：消息序列号（seq）在 JSON 边界统一使用字符串。
//
// 背景：seq 是 PostgreSQL BIGINT（会话内单调递增）。JavaScript 的 Number 只能精确
// 表示 2^53-1 以内的整数，一旦 seq 超过该范围，Web 端会静默丢精度，表现为
// "消息顺序错乱 / 分页重复 / 已读位置回退"。
//
// 方案：不改 protobuf（protobuf varint 本身是 64 位精确的，WebSocket 走二进制帧，
// JS 永远拿不到 Number），只在 **JSON 边界**集中转换：
//   - 响应：所有 seq 类字段由数字转字符串（StringifySeqs）；
//   - 请求：所有 seq 类字段允许字符串（NumericizeSeqs，仅用于绑定到 int64 字段）。
//
// 为什么不逐字段改：seq 分散在几十个协议结构里，逐字段改造既漏得掉，也无法保证
// 未来新增字段不再犯；集中在一处转换，覆盖面由 key 名决定，可测试、可审计。
package apiresp

import (
	"bytes"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"sync"
)

// seqKeyNames 是"值语义为消息序列号"的 JSON key（大小写不敏感）。
var seqKeyNames = map[string]struct{}{
	"seq":        {},
	"seqs":       {},
	"maxseq":     {},
	"minseq":     {},
	"lastseq":    {},
	"startseq":   {},
	"endseq":     {},
	"readseq":    {},
	"hasreadseq": {},
	"unreadseq":  {},
}

var seqStringEnabledOnce sync.Once
var seqStringEnabled bool

// SeqStringEnabled 返回是否启用 JSON 边界的 seq 字符串化。
// 默认开启；AIM_SEQ_JSON_STRING=0 可临时关闭（仅用于回滚排查）。
func SeqStringEnabled() bool {
	seqStringEnabledOnce.Do(func() {
		seqStringEnabled = strings.TrimSpace(os.Getenv("AIM_SEQ_JSON_STRING")) != "0"
	})
	return seqStringEnabled
}

func isSeqKey(key string) bool {
	_, ok := seqKeyNames[strings.ToLower(key)]
	return ok
}

// StringifySeqs 把 JSON 文档中所有 seq 类数值转成十进制字符串（响应方向）。
// body 不是合法 JSON 时原样返回，避免因为一次编码问题把接口打挂。
func StringifySeqs(body []byte) []byte {
	return transformSeqs(body, true)
}

// NumericizeSeqs 把 JSON 文档中所有 seq 类字符串转回数字（请求方向）。
// 只处理"纯十进制数字字符串"，其他内容原样保留，让真正的类型错误继续由绑定层报错。
func NumericizeSeqs(body []byte) []byte {
	return transformSeqs(body, false)
}

func transformSeqs(body []byte, toString bool) []byte {
	if len(body) == 0 || !SeqStringEnabled() {
		return body
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return body
	}
	changed := walkSeqs(v, toString)
	if !changed {
		return body
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return body
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}

func walkSeqs(v any, toString bool) bool {
	switch node := v.(type) {
	case map[string]any:
		changed := false
		for k, val := range node {
			if isSeqKey(k) {
				if nv, ok := convertSeq(val, toString); ok {
					node[k] = nv
					changed = true
					continue
				}
			}
			if walkSeqs(val, toString) {
				changed = true
			}
		}
		return changed
	case []any:
		changed := false
		for i, val := range node {
			if walkSeqs(val, toString) {
				changed = true
			}
			_ = i
		}
		return changed
	default:
		return false
	}
}

// convertSeq 处理标量与标量数组两种形态（seqs / readSeqs 是数组）。
func convertSeq(v any, toString bool) (any, bool) {
	switch val := v.(type) {
	case json.Number:
		if !toString {
			return nil, false
		}
		return val.String(), true
	case string:
		if toString {
			return nil, false
		}
		s := strings.TrimSpace(val)
		if s == "" {
			return nil, false
		}
		if _, err := strconv.ParseInt(s, 10, 64); err != nil {
			return nil, false
		}
		return json.Number(s), true
	case []any:
		out := make([]any, 0, len(val))
		changed := false
		for _, item := range val {
			if nv, ok := convertSeq(item, toString); ok {
				out = append(out, nv)
				changed = true
				continue
			}
			out = append(out, item)
		}
		if !changed {
			return nil, false
		}
		return out, true
	default:
		return nil, false
	}
}