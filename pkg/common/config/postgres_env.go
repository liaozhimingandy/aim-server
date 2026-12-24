package config

import "github.com/spf13/viper"

// postgresEnvBindings 显式列出 postgres.yml 中支持环境变量覆盖的键。
// 使用显式绑定而不是仅依赖 viper.AutomaticEnv，原因有两点：
//  1. AutomaticEnv 只会为配置文件中已存在的键读取环境变量，yml 中缺失的键无法覆盖；
//  2. 自动推导会把 maxOpenConns 拼成 AIMENV_POSTGRES_MAXOPENCONNS，
//     与部署模板中约定的 AIMENV_POSTGRES_MAX_OPEN_CONNS 不一致。
var postgresEnvBindings = []struct {
	key string
	env string
}{
	{"enable", "AIMENV_POSTGRES_ENABLE"},
	{"host", "AIMENV_POSTGRES_HOST"},
	{"port", "AIMENV_POSTGRES_PORT"},
	{"database", "AIMENV_POSTGRES_DATABASE"},
	{"username", "AIMENV_POSTGRES_USERNAME"},
	{"password", "AIMENV_POSTGRES_PASSWORD"},
	{"sslMode", "AIMENV_POSTGRES_SSL_MODE"},
	{"sslRootCert", "AIMENV_POSTGRES_SSL_ROOT_CERT"},
	{"maxOpenConns", "AIMENV_POSTGRES_MAX_OPEN_CONNS"},
	{"maxIdleConns", "AIMENV_POSTGRES_MAX_IDLE_CONNS"},
	{"connMaxLifeTime", "AIMENV_POSTGRES_CONN_MAX_LIFE_TIME"},
	{"connMaxIdleTime", "AIMENV_POSTGRES_CONN_MAX_IDLE_TIME"},
	{"migrateOnStart", "AIMENV_POSTGRES_MIGRATE_ON_START"},
}

// BindEnv 实现 LoadConfig 的 EnvBinder 接口，把 PostgreSQL 配置键
// 绑定到 AIMENV_POSTGRES_* 环境变量。环境变量优先级高于 yml 文件。
func (p *Postgres) BindEnv(v *viper.Viper) {
	for _, binding := range postgresEnvBindings {
		_ = v.BindEnv(binding.key, binding.env)
	}
}
