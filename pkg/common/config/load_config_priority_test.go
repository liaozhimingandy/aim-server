package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTempConfig(t *testing.T, name, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}
	return path
}

// clearEnv 将本次测试涉及的环境变量显式置空（loader 将空值视为未设置）。
func clearEnv(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		t.Setenv(name, "")
	}
}

func TestConfigPrecedenceDefaultsFileEnv(t *testing.T) {
	clearEnv(t,
		"POSTGRES_ENABLE", "POSTGRES_HOST", "POSTGRES_PORT", "POSTGRES_DATABASE",
		"POSTGRES_USERNAME", "POSTGRES_PASSWORD", "POSTGRES_SSL_MODE", "POSTGRES_MAX_OPEN_CONNS",
		"POSTGRES_MAX_IDLE_CONNS", "POSTGRES_CONN_MAX_LIFE_TIME", "POSTGRES_CONN_MAX_IDLE_TIME",
		"POSTGRES_MIGRATE_ON_START", "AIMENV_POSTGRES_ENABLE", "AIMENV_POSTGRES_HOST",
		"AIMENV_POSTGRES_PORT", "AIMENV_POSTGRES_DATABASE", "AIMENV_POSTGRES_USERNAME",
		"AIMENV_POSTGRES_PASSWORD", "AIMENV_POSTGRES_SSL_MODE", "AIMENV_POSTGRES_MAX_OPEN_CONNS",
		"AIMENV_POSTGRES_MAX_IDLE_CONNS", "AIMENV_POSTGRES_MIGRATE_ON_START",
	)
	path := writeTempConfig(t, "postgres.yml", `
host: file-host
port: 15432
password: file-password
database: file-db
username: file-user
`)

	// config 缺省项使用程序默认值，文件项覆盖默认值。
	var base Postgres
	if err := LoadConfig(path, "AIMENV_POSTGRES", &base); err != nil {
		t.Fatalf("load base: %v", err)
	}
	if base.Host != "file-host" || base.Port != 15432 || base.Database != "file-db" {
		t.Fatalf("config file should win over defaults: %+v", base)
	}
	if base.Enable != true || base.SSLMode != "disable" || base.MaxOpenConns != 10 || base.MaxIdleConns != 2 || !base.MigrateOnStart {
		t.Fatalf("missing yaml keys should use program defaults: %+v", base)
	}

	// ENV 覆盖字符串、整数、布尔值和 yml 中原本不存在的键。
	t.Setenv("POSTGRES_HOST", "env-host")
	t.Setenv("POSTGRES_PORT", "25432")
	t.Setenv("POSTGRES_MIGRATE_ON_START", "false")
	t.Setenv("POSTGRES_SSL_MODE", "require")
	t.Setenv("POSTGRES_MAX_OPEN_CONNS", "33")
	t.Setenv("POSTGRES_MAX_IDLE_CONNS", "3")
	var overridden Postgres
	if err := LoadConfig(path, "AIMENV_POSTGRES", &overridden); err != nil {
		t.Fatalf("load with env: %v", err)
	}
	if overridden.Host != "env-host" || overridden.Port != 25432 || overridden.MigrateOnStart || overridden.SSLMode != "require" ||
		overridden.MaxOpenConns != 33 || overridden.MaxIdleConns != 3 {
		t.Fatalf("ENV should override config/defaults: %+v", overridden)
	}

	// 部署变量优先于旧 AIMENV_* 变量。
	t.Setenv("AIMENV_POSTGRES_HOST", "legacy-host")
	var alias Postgres
	if err := LoadConfig(path, "AIMENV_POSTGRES", &alias); err != nil {
		t.Fatalf("load alias: %v", err)
	}
	if alias.Host != "env-host" {
		t.Fatalf("POSTGRES_HOST should win over AIMENV_POSTGRES_HOST, got %q", alias.Host)
	}

	// 空字符串和纯空白环境变量按未设置处理，不覆盖 config 文件。
	clearEnv(t,
		"POSTGRES_ENABLE", "POSTGRES_HOST", "POSTGRES_PORT", "POSTGRES_DATABASE",
		"POSTGRES_USERNAME", "POSTGRES_PASSWORD", "POSTGRES_SSL_MODE", "POSTGRES_MAX_OPEN_CONNS",
		"POSTGRES_MAX_IDLE_CONNS", "POSTGRES_CONN_MAX_LIFE_TIME", "POSTGRES_CONN_MAX_IDLE_TIME",
		"POSTGRES_MIGRATE_ON_START", "AIMENV_POSTGRES_HOST", "AIMENV_POSTGRES_PORT",
		"AIMENV_POSTGRES_PASSWORD", "AIMENV_POSTGRES_SSL_MODE", "AIMENV_POSTGRES_MAX_OPEN_CONNS",
		"AIMENV_POSTGRES_MAX_IDLE_CONNS", "AIMENV_POSTGRES_MIGRATE_ON_START",
	)
	t.Setenv("POSTGRES_HOST", "")
	t.Setenv("POSTGRES_PORT", "   ")
	t.Setenv("POSTGRES_PASSWORD", "")
	var emptyEnv Postgres
	if err := LoadConfig(path, "AIMENV_POSTGRES", &emptyEnv); err != nil {
		t.Fatalf("load empty env: %v", err)
	}
	if emptyEnv.Host != "file-host" || emptyEnv.Port != 15432 || emptyEnv.Password != "file-password" {
		t.Fatalf("empty env must preserve config value: %+v", emptyEnv)
	}
	if emptyEnv.SSLMode != "disable" || emptyEnv.MaxOpenConns != 10 || !emptyEnv.MigrateOnStart {
		t.Fatalf("empty env must preserve program defaults: %+v", emptyEnv)
	}
}

func TestConfigInvalidEnvTypeFails(t *testing.T) {
	clearEnv(t, "POSTGRES_HOST", "POSTGRES_PASSWORD", "POSTGRES_PORT", "AIMENV_POSTGRES_HOST", "AIMENV_POSTGRES_PASSWORD", "AIMENV_POSTGRES_PORT")
	path := writeTempConfig(t, "postgres.yml", "host: h\npassword: p\n")
	t.Setenv("POSTGRES_PORT", "not-a-number")
	var pg Postgres
	err := LoadConfig(path, "AIMENV_POSTGRES", &pg)
	if err == nil {
		t.Fatal("invalid integer env should fail")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "unmarshal") && !strings.Contains(err.Error(), "port") {
		t.Fatalf("unexpected invalid type error: %v", err)
	}
}

func TestConfigMissingAndMalformedFile(t *testing.T) {
	var pg Postgres
	if err := LoadConfig(filepath.Join(t.TempDir(), "not-exist.yml"), "AIMENV_POSTGRES", &pg); err == nil {
		t.Fatal("missing config file should fail")
	}
	bad := writeTempConfig(t, "bad.yml", "host: [unterminated\n")
	if err := LoadConfig(bad, "AIMENV_POSTGRES", &pg); err == nil {
		t.Fatal("malformed yaml should fail")
	}
}

func TestConfigEnvNestedListAndBool(t *testing.T) {
	clearEnv(t,
		"REDIS_ADDRESS", "REDIS_PASSWORD", "REDIS_DB", "REDIS_POOL_SIZE",
		"KAFKA_ADDRESS", "KAFKA_TLS_ENABLE", "AIMENV_REDIS_ADDRESS", "AIMENV_KAFKA_ADDRESS", "AIMENV_KAFKA_TLS_ENABLETLS",
	)
	redisPath := writeTempConfig(t, "redis.yml", `
address: [ "file-redis:6379" ]
redisMode: standalone
db: 0
maxRetry: 10
poolSize: 100
`)
	t.Setenv("REDIS_ADDRESS", `["env-redis-1:6379","env-redis-2:6379"]`)
	t.Setenv("REDIS_DB", "4")
	t.Setenv("REDIS_POOL_SIZE", "50")
	var redis Redis
	if err := LoadConfig(redisPath, "AIMENV_REDIS", &redis); err != nil {
		t.Fatalf("load redis: %v", err)
	}
	if len(redis.Address) != 2 || redis.Address[0] != "env-redis-1:6379" || redis.Address[1] != "env-redis-2:6379" ||
		redis.DB != 4 || redis.PoolSize != 50 {
		t.Fatalf("redis env nested/list override failed: %+v", redis)
	}

	kafkaPath := writeTempConfig(t, "kafka.yml", `
address: [ "file-kafka:9092" ]
compressType: none
tls:
  enableTLS: false
`)
	t.Setenv("KAFKA_ADDRESS", "env-kafka:9092")
	t.Setenv("KAFKA_TLS_ENABLE", "true")
	var kafka Kafka
	if err := LoadConfig(kafkaPath, "AIMENV_KAFKA", &kafka); err != nil {
		t.Fatalf("load kafka: %v", err)
	}
	if len(kafka.Address) != 1 || kafka.Address[0] != "env-kafka:9092" || !kafka.Tls.EnableTLS {
		t.Fatalf("kafka env override failed: %+v", kafka)
	}
}

func TestConfigEmptyEnvPreservesFileAndInvalidBool(t *testing.T) {
	clearEnv(t, "LOG_LEVEL", "LOG_JSON", "LOG_STDOUT", "LOG_STORAGE_LOCATION", "AIMENV_LOG_REMAINLOGLEVEL", "AIMENV_LOG_ISJSON")
	path := writeTempConfig(t, "log.yml", "remainLogLevel: 4\nisJson: true\nisStdout: false\nstorageLocation: /file/logs/\n")
	t.Setenv("LOG_LEVEL", "")
	t.Setenv("LOG_JSON", "   ")
	var logCfg Log
	if err := LoadConfig(path, "AIMENV_LOG", &logCfg); err != nil {
		t.Fatalf("load log: %v", err)
	}
	if logCfg.RemainLogLevel != 4 || !logCfg.IsJson || logCfg.IsStdout || logCfg.StorageLocation != "/file/logs/" {
		t.Fatalf("empty env must preserve file values: %+v", logCfg)
	}

	t.Setenv("LOG_LEVEL", "6")
	t.Setenv("LOG_JSON", "false")
	var overridden Log
	if err := LoadConfig(path, "AIMENV_LOG", &overridden); err != nil {
		t.Fatalf("load log with env: %v", err)
	}
	if overridden.RemainLogLevel != 6 || overridden.IsJson {
		t.Fatalf("log env override failed: %+v", overridden)
	}

	t.Setenv("LOG_JSON", "not-a-bool")
	var bad Log
	if err := LoadConfig(path, "AIMENV_LOG", &bad); err == nil {
		t.Fatal("invalid bool env should fail")
	}
}

func TestConfigRequiredSecretMissingFailsWithEnvName(t *testing.T) {
	clearEnv(t, "SHARE_SECRET", "AIMENV_SHARE_SECRET")
	path := writeTempConfig(t, "share.yml", "secret: \"\"\n")
	var share Share
	err := LoadConfig(path, "AIMENV_SHARE", &share)
	if err == nil {
		t.Fatal("missing share secret should fail")
	}
	if !strings.Contains(err.Error(), "SHARE_SECRET") {
		t.Fatalf("error should name SHARE_SECRET, got: %v", err)
	}

	t.Setenv("SHARE_SECRET", "change-me")
	if err := LoadConfig(path, "AIMENV_SHARE", &share); err == nil {
		t.Fatal("placeholder share secret should fail")
	}

	t.Setenv("SHARE_SECRET", "a-real-share-secret-for-test")
	t.Setenv("IM_ADMIN_USER_ID", "admin-one,admin-two")
	var okShare Share
	if err := LoadConfig(path, "AIMENV_SHARE", &okShare); err != nil {
		t.Fatalf("valid share secret should load: %v", err)
	}
	if len(okShare.IMAdminUserID) != 2 || okShare.IMAdminUserID[0] != "admin-one" || okShare.IMAdminUserID[1] != "admin-two" {
		t.Fatalf("IM_ADMIN_USER_ID list override failed: %+v", okShare.IMAdminUserID)
	}
}

func TestConfigCronTaskJSONListAndValidation(t *testing.T) {
	clearEnv(t, "AIM_CRON_EXECUTE_TIME", "AIM_CRON_DELETE_OBJECT_TYPES", "AIM_CRON_SDKLOG_OBJECT_TYPES")
	path := writeTempConfig(t, "aim-crontask.yml", "cronExecuteTime: \"0 2 * * *\"\n")
	var cron CronTask
	if err := LoadConfig(path, "AIMENV_AIM_CRONTASK", &cron); err != nil {
		t.Fatalf("load cron: %v", err)
	}
	if cron.RetainChatRecords != 365 || len(cron.DeleteObjectType) == 0 {
		t.Fatalf("cron defaults missing: %+v", cron)
	}
	t.Setenv("AIM_CRON_DELETE_OBJECT_TYPES", `["msg-file","sdklog"]`)
	t.Setenv("AIM_CRON_EXECUTE_TIME", "0 3 * * *")
	var overridden CronTask
	if err := LoadConfig(path, "AIMENV_AIM_CRONTASK", &overridden); err != nil {
		t.Fatalf("load cron env: %v", err)
	}
	if overridden.CronExecuteTime != "0 3 * * *" || len(overridden.DeleteObjectType) != 2 || overridden.DeleteObjectType[0] != "msg-file" {
		t.Fatalf("cron env override failed: %+v", overridden)
	}
}
