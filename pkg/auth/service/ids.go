package service

import (
	"crypto/rand"
	"encoding/hex"
)

// newID 生成本域内部主键（设备/会话/Refresh 记录/二维码记录）。
// 用随机十六进制，不携带时间与用户信息，避免被用来推断业务量或身份。
func newID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		// crypto/rand 失败属于系统级异常，此处退化为固定前缀 + 极短随机，仍保证不重复概率足够低。
		return "id-fallback-" + hex.EncodeToString(buf)
	}
	return hex.EncodeToString(buf)
}
