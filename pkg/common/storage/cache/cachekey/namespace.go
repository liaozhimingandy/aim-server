package cachekey

import (
	"os"
	"strings"
)

// Prefix 是 AIM Redis Key 的统一命名空间前缀，形如 "aim:test:"。
//
// 规范（AIM ID Standard 1.0 §Redis 键规范）：
//   - 所有业务 key 以 aim:{environment}: 开头，environment ∈ dev | test | staging | prod；
//   - 环境由 AIM_ENV 环境变量声明，缺省 dev，避免本地进程误连测试/生产 Redis 时串数据；
//   - 未识别的取值原样拼进前缀，保证任何情况下都不会退化成"无前缀"。
//
// 前缀在包初始化时确定一次：各 key 常量都是 [Prefix] + 固定名，
// 因此调用方既可以直接用导出常量，也可以继续用 Get*Key 构造函数，两者结果一致。
var Prefix = buildPrefix()

func buildPrefix() string {
	env := strings.ToLower(strings.TrimSpace(os.Getenv("AIM_ENV")))
	switch env {
	case "":
		return "aim:dev:"
	case "prod", "production":
		return "aim:prod:"
	case "test", "testing":
		return "aim:test:"
	case "staging", "stage":
		return "aim:staging:"
	default:
		return "aim:" + env + ":"
	}
}
