package config

import "github.com/spf13/viper"

// BindEnv 把 postgres.yml 的配置键绑定到环境变量。
//
// 部署模板使用不带前缀的 POSTGRES_*（例如 POSTGRES_HOST / POSTGRES_PORT）；
// 历史配置仍可使用 AIMENV_POSTGRES_*。同一配置项两者同时存在时，POSTGRES_* 优先。
// 空字符串按未设置处理，保留配置文件或程序默认值。
func (p *Postgres) BindEnv(v *viper.Viper) {
	bindEnvAliases(v, "enable", "POSTGRES_ENABLE", "AIMENV_POSTGRES_ENABLE")
	bindEnvAliases(v, "host", "POSTGRES_HOST", "AIMENV_POSTGRES_HOST")
	bindEnvAliases(v, "port", "POSTGRES_PORT", "AIMENV_POSTGRES_PORT")
	bindEnvAliases(v, "database", "POSTGRES_DATABASE", "AIMENV_POSTGRES_DATABASE")
	bindEnvAliases(v, "username", "POSTGRES_USERNAME", "AIMENV_POSTGRES_USERNAME")
	bindEnvAliases(v, "password", "POSTGRES_PASSWORD", "AIMENV_POSTGRES_PASSWORD")
	bindEnvAliases(v, "sslMode", "POSTGRES_SSL_MODE", "AIMENV_POSTGRES_SSL_MODE")
	bindEnvAliases(v, "sslRootCert", "POSTGRES_SSL_ROOT_CERT", "AIMENV_POSTGRES_SSL_ROOT_CERT")
	bindEnvAliases(v, "maxOpenConns", "POSTGRES_MAX_OPEN_CONNS", "AIMENV_POSTGRES_MAX_OPEN_CONNS")
	bindEnvAliases(v, "maxIdleConns", "POSTGRES_MAX_IDLE_CONNS", "AIMENV_POSTGRES_MAX_IDLE_CONNS")
	bindEnvAliases(v, "connMaxLifeTime", "POSTGRES_CONN_MAX_LIFE_TIME", "AIMENV_POSTGRES_CONN_MAX_LIFE_TIME")
	bindEnvAliases(v, "connMaxIdleTime", "POSTGRES_CONN_MAX_IDLE_TIME", "AIMENV_POSTGRES_CONN_MAX_IDLE_TIME")
	bindEnvAliases(v, "migrateOnStart", "POSTGRES_MIGRATE_ON_START", "AIMENV_POSTGRES_MIGRATE_ON_START")
}
