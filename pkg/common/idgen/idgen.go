// Package idgen 提供 AIM 全域统一的业务主键生成器（UUIDv7）。
//
// 设计要点：
//  1. 统一格式：32 位小写十六进制、无短横线，直接作为文本主键存库（列类型均为 text，
//     没有定长约束，所以带业务前缀的 34 字符 ID 也不需要迁移）。前缀语义见
//     docs/AIM_ID_STANDARD.md：前缀只用于人眼识别与排查，不参与唯一性判断。
//  2. 时间有序：前 48 位为毫秒时间戳，同一毫秒内用 12 位单调计数（rand_a）保证严格递增，
//     因此按 ID 排序 ≈ 按创建时间排序，B-Tree 插入局部性好。
//  3. 不可预测：剩余 62 位为 crypto/rand 随机，不含用户信息，不可枚举、不可推断业务量。
//
// 注意：ID 的时间有序性只用于物理存储与排障，业务排序一律以 conversation_seq 为准。
package idgen

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

const (
	// maxCounter 是同一毫秒内允许的单调计数上限（2^12）。
	maxCounter = 1 << 12
)

var (
	mu       sync.Mutex
	lastMs   int64
	counter  uint32
	fallback uint64
)

// New 生成一个新的 UUIDv7（32 位小写十六进制，无短横线）。
func New() string {
	return encode(uuidv7())
}

// NewWithPrefix 生成带业务前缀的 ID，例如 "u_" + UUIDv7。
// 前缀只用于人眼可读与日志排查，不参与唯一性判断。
func NewWithPrefix(prefix string) string {
	return prefix + New()
}

// NewRandom 生成 n 字节 crypto 随机数的十六进制串，用于必须完全不可预测的凭据类标识
// （会话、Refresh Token、二维码 ticket 等），这类标识不是业务主键，不进业务表外键。
func NewRandom(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// aimIDAlphabet 是 aim_id 的字符集：去掉 i/l/o/0/1，避免人工抄写歧义。
const aimIDAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

// aimIDLen 是 aim_id 的随机段长度。29^12 ≈ 2^58.5，配合唯一索引与冲突重试足够。
const aimIDLen = 12

// NewAimID 生成用户对外公开标识 aim_id（"aim_" + 12 位小写 base32 随机）。
// 与 user_id 完全独立：不含时间戳、不含账户中心 ID、不含昵称/手机号，不可反推用户。
func NewAimID() string {
	buf := make([]byte, aimIDLen)
	if _, err := rand.Read(buf); err != nil {
		// crypto/rand 失败时仍然返回格式合法的值（用单调 fallback 派生），由唯一索引兜底重试。
		mu.Lock()
		fallback++
		seed := fallback
		mu.Unlock()
		for i := range buf {
			seed = seed*6364136223846793005 + 1442695040888963407
			buf[i] = byte(seed >> 33)
		}
	}
	out := make([]byte, 0, len("aim_")+aimIDLen)
	out = append(out, 'a', 'i', 'm', '_')
	for _, b := range buf {
		out = append(out, aimIDAlphabet[int(b)%len(aimIDAlphabet)])
	}
	return string(out)
}

// uuidv7 生成 16 字节 UUIDv7。
func uuidv7() [16]byte {
	var b [16]byte
	ms := time.Now().UnixMilli()

	mu.Lock()
	if ms > lastMs {
		lastMs = ms
		counter = 0
	} else {
		counter++
		if counter >= maxCounter {
			// 同一毫秒内计数用尽：把时间戳推进 1ms，保证严格单调，
			// 宁可让 ID 略微超前，也不允许回退或重复。
			lastMs++
			counter = 0
		}
	}
	curMs := lastMs
	c := counter
	mu.Unlock()

	// 48 位毫秒时间戳（大端）。
	b[0] = byte(curMs >> 40)
	b[1] = byte(curMs >> 32)
	b[2] = byte(curMs >> 24)
	b[3] = byte(curMs >> 16)
	b[4] = byte(curMs >> 8)
	b[5] = byte(curMs)

	// 版本 7 + 12 位单调计数。
	b[6] = 0x70 | byte((c>>8)&0x0f)
	b[7] = byte(c)

	// 变体 10 + 62 位随机。
	if _, err := rand.Read(b[8:]); err != nil {
		// crypto/rand 失败属于系统级异常：退化为进程内单调伪随机，
		// 仍然保持时间有序且不重复（fallback 单调递增），只是随机性下降。
		mu.Lock()
		fallback++
		seed := fallback
		mu.Unlock()
		for i := 8; i < 16; i++ {
			b[i] = byte(seed >> (8 * (15 - i)))
		}
	}
	b[8] = (b[8] & 0x3f) | 0x80
	return b
}

const hexdigits = "0123456789abcdef"

func encode(b [16]byte) string {
	out := make([]byte, 32)
	for i, v := range b {
		out[i*2] = hexdigits[v>>4]
		out[i*2+1] = hexdigits[v&0x0f]
	}
	return string(out)
}
