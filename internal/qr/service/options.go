package service

import (
	"os"
	"strconv"
)

// OptionsFromEnv 从环境变量补齐 QR 服务的可选配置。
// 显式传入的非零 Options 优先，环境变量仅作为缺省值。
func OptionsFromEnv(opts Options) Options {
	if opts.BaseURL == "" {
		opts.BaseURL = os.Getenv("AIM_QR_BASE_URL")
	}
	if opts.MaxGroupMembers <= 0 {
		if raw := os.Getenv("AIM_QR_MAX_GROUP_MEMBERS"); raw != "" {
			if v, err := strconv.Atoi(raw); err == nil && v > 0 {
				opts.MaxGroupMembers = v
			}
		}
	}
	return opts
}
