package config

import (
	"encoding/json"
	"os"
	"strings"

	"github.com/spf13/viper"
)

// bindEnvAliases 按顺序为配置键绑定第一个非空环境变量。
//
// Viper 默认会把空环境变量视为未设置，但这里显式忽略空字符串和纯空白，
// 以保证“ENV 为空 = 未设置 = 保留 config 文件值”的行为不依赖 Viper 细节。
// 同时支持两种写法：
//   - 任意普通标量：交给 Viper 按 config 目标字段类型转换；
//   - JSON 数组：例如 ["sdklog"]，直接写入 typed slice，避免被当成单个字符串。
func bindEnvAliases(v *viper.Viper, key string, envNames ...string) {
	for _, name := range envNames {
		raw, ok := os.LookupEnv(name)
		if !ok {
			continue
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			var arr []any
			if err := json.Unmarshal([]byte(trimmed), &arr); err == nil {
				v.Set(key, arr)
				return
			}
		}
		// 使用 v.Set 而不是仅 BindEnv：Viper 的 AutomaticEnv 优先级高于显式 BindEnv，
		// 而部署变量（如 POSTGRES_HOST）必须高于旧前缀变量（AIMENV_POSTGRES_HOST）。
		// v.Set 处于 override 层，是唯一最高优先级；字符串仍由 Unmarshal 按目标类型转换。
		v.Set(key, trimmed)
		return
	}
}

// BindEnv 把部署常用环境变量映射到 log.yml 的配置键。
// 旧的 AIMENV_LOG_* 仍然兼容；同名字段以不带前缀的部署变量优先。
func (l *Log) BindEnv(v *viper.Viper) {
	bindEnvAliases(v, "storageLocation", "LOG_STORAGE_LOCATION", "AIMENV_LOG_STORAGELOCATION")
	bindEnvAliases(v, "rotationTime", "LOG_ROTATION_TIME", "AIMENV_LOG_ROTATIONTIME")
	bindEnvAliases(v, "remainRotationCount", "LOG_REMAIN_ROTATION_COUNT", "AIMENV_LOG_REMAINROTATIONCOUNT")
	bindEnvAliases(v, "remainLogLevel", "LOG_LEVEL", "AIMENV_LOG_REMAINLOGLEVEL")
	bindEnvAliases(v, "isStdout", "LOG_STDOUT", "AIMENV_LOG_ISSTDOUT")
	bindEnvAliases(v, "isJson", "LOG_JSON", "AIMENV_LOG_ISJSON")
	bindEnvAliases(v, "isSimplify", "LOG_IS_SIMPLIFY", "AIMENV_LOG_ISSIMPLIFY")
}

// BindEnv 把部署常用环境变量映射到 redis.yml 的配置键。
func (r *Redis) BindEnv(v *viper.Viper) {
	bindEnvAliases(v, "address", "REDIS_ADDRESS", "AIMENV_REDIS_ADDRESS")
	bindEnvAliases(v, "username", "REDIS_USERNAME", "AIMENV_REDIS_USERNAME")
	bindEnvAliases(v, "password", "REDIS_PASSWORD", "AIMENV_REDIS_PASSWORD")
	bindEnvAliases(v, "redisMode", "REDIS_MODE", "AIMENV_REDIS_REDISMODE")
	bindEnvAliases(v, "db", "REDIS_DB", "AIMENV_REDIS_DB")
	bindEnvAliases(v, "maxRetry", "REDIS_MAX_RETRY", "AIMENV_REDIS_MAXRETRY")
	bindEnvAliases(v, "poolSize", "REDIS_POOL_SIZE", "AIMENV_REDIS_POOLSIZE")
}

// BindEnv 把部署常用环境变量映射到 kafka.yml 的配置键。
func (k *Kafka) BindEnv(v *viper.Viper) {
	bindEnvAliases(v, "username", "KAFKA_USERNAME", "AIMENV_KAFKA_USERNAME")
	bindEnvAliases(v, "password", "KAFKA_PASSWORD", "AIMENV_KAFKA_PASSWORD")
	bindEnvAliases(v, "producerAck", "KAFKA_PRODUCER_ACK", "AIMENV_KAFKA_PRODUCERACK")
	bindEnvAliases(v, "compressType", "KAFKA_COMPRESS_TYPE", "AIMENV_KAFKA_COMPRESSTYPE")
	bindEnvAliases(v, "address", "KAFKA_ADDRESS", "AIMENV_KAFKA_ADDRESS")
	bindEnvAliases(v, "toRedisTopic", "KAFKA_TO_REDIS_TOPIC", "AIMENV_KAFKA_TOREDISTOPIC")
	bindEnvAliases(v, "toPGTopic", "KAFKA_TO_PG_TOPIC", "AIMENV_KAFKA_TOPGTOPIC")
	bindEnvAliases(v, "toDLQTopic", "KAFKA_TO_DLQ_TOPIC", "AIMENV_KAFKA_TODLQTOPIC")
	bindEnvAliases(v, "toPushTopic", "KAFKA_TO_PUSH_TOPIC", "AIMENV_KAFKA_TOPUSHTOPIC")
	bindEnvAliases(v, "toOfflinePushTopic", "KAFKA_TO_OFFLINE_PUSH_TOPIC", "AIMENV_KAFKA_TOOFFLINEPUSHTOPIC")
	bindEnvAliases(v, "toRedisGroupID", "KAFKA_TO_REDIS_GROUP_ID", "AIMENV_KAFKA_TOREDISGROUPID")
	bindEnvAliases(v, "toPGGroupID", "KAFKA_TO_PG_GROUP_ID", "AIMENV_KAFKA_TOPGGROUPID")
	bindEnvAliases(v, "toPushGroupID", "KAFKA_TO_PUSH_GROUP_ID", "AIMENV_KAFKA_TOPUSHGROUPID")
	bindEnvAliases(v, "toOfflinePushGroupID", "KAFKA_TO_OFFLINE_PUSH_GROUP_ID", "AIMENV_KAFKA_TOOFFLINEPUSHGROUPID")
	bindEnvAliases(v, "tls.enableTLS", "KAFKA_TLS_ENABLE", "AIMENV_KAFKA_TLS_ENABLETLS")
	bindEnvAliases(v, "tls.caCrt", "KAFKA_TLS_CA_CRT", "AIMENV_KAFKA_TLS_CACRT")
	bindEnvAliases(v, "tls.clientCrt", "KAFKA_TLS_CLIENT_CRT", "AIMENV_KAFKA_TLS_CLIENTCRT")
	bindEnvAliases(v, "tls.clientKey", "KAFKA_TLS_CLIENT_KEY", "AIMENV_KAFKA_TLS_CLIENTKEY")
	bindEnvAliases(v, "tls.clientKeyPwd", "KAFKA_TLS_CLIENT_KEY_PWD", "AIMENV_KAFKA_TLS_CLIENTKEYPWD")
	bindEnvAliases(v, "tls.insecureSkipVerify", "KAFKA_TLS_INSECURE_SKIP_VERIFY", "AIMENV_KAFKA_TLS_INSECURESKIPVERIFY")
}

// BindEnv 把部署常用环境变量映射到 object-storage.yml 的配置键。
func (o *ObjectStorage) BindEnv(v *viper.Viper) {
	bindEnvAliases(v, "provider", "S3_PROVIDER", "AIMENV_OBJECT_STORAGE_PROVIDER")
	bindEnvAliases(v, "endpoint", "S3_ENDPOINT", "AIMENV_OBJECT_STORAGE_ENDPOINT")
	bindEnvAliases(v, "publicEndpoint", "S3_PUBLIC_ENDPOINT", "AIMENV_OBJECT_STORAGE_PUBLICENDPOINT")
	bindEnvAliases(v, "region", "S3_REGION", "AIMENV_OBJECT_STORAGE_REGION")
	bindEnvAliases(v, "bucket", "S3_BUCKET", "AIMENV_OBJECT_STORAGE_BUCKET")
	bindEnvAliases(v, "accessKeyID", "S3_ACCESS_KEY", "AIMENV_OBJECT_STORAGE_ACCESSKEYID")
	bindEnvAliases(v, "secretAccessKey", "S3_SECRET_KEY", "AIMENV_OBJECT_STORAGE_SECRETACCESSKEY")
	bindEnvAliases(v, "sessionToken", "S3_SESSION_TOKEN", "AIMENV_OBJECT_STORAGE_SESSIONTOKEN")
	bindEnvAliases(v, "forcePathStyle", "S3_FORCE_PATH_STYLE", "AIMENV_OBJECT_STORAGE_FORCEPATHSTYLE")
	bindEnvAliases(v, "publicRead", "S3_PUBLIC_READ", "AIMENV_OBJECT_STORAGE_PUBLICREAD")
}

// BindEnv 把部署常用环境变量映射到 aim-rtc.yml 的配置键。
func (r *RTC) BindEnv(v *viper.Viper) {
	bindEnvAliases(v, "enable", "RTC_ENABLE")
	bindEnvAliases(v, "livekitURL", "RTC_LIVEKITURL")
	bindEnvAliases(v, "livekitAPIURL", "RTC_LIVEKITAPIURL")
	bindEnvAliases(v, "livekitAPIKey", "RTC_LIVEKITAPIKEY")
	bindEnvAliases(v, "livekitAPISecret", "RTC_LIVEKITAPISECRET")
	bindEnvAliases(v, "roomPrefix", "RTC_ROOM_PREFIX")
	bindEnvAliases(v, "callTimeoutSeconds", "RTC_CALL_TIMEOUT_SECONDS")
	bindEnvAliases(v, "tokenTTLSeconds", "RTC_TOKEN_TTL_SECONDS")
}

// BindEnv 把部署常用环境变量映射到 share.yml 的配置键。
func (s *Share) BindEnv(v *viper.Viper) {
	bindEnvAliases(v, "secret", "SHARE_SECRET", "AIMENV_SHARE_SECRET")
	bindEnvAliases(v, "imAdminUserID", "IM_ADMIN_USER_ID", "AIMENV_SHARE_IMADMINUSERID")
	bindEnvAliases(v, "aimTeamUserID", "AIM_TEAM_USER_ID", "AIMENV_SHARE_AIMTEAMUSERID")
	bindEnvAliases(v, "multiLogin.policy", "MULTI_LOGIN_POLICY", "AIMENV_SHARE_MULTILOGIN_POLICY")
	bindEnvAliases(v, "multiLogin.maxNumOneEnd", "MULTI_LOGIN_MAX_NUM_ONE_END", "AIMENV_SHARE_MULTILOGIN_MAXNUMONEEND")
}

// BindEnv 把部署常用环境变量映射到 aim-crontask.yml 的配置键。
func (c *CronTask) BindEnv(v *viper.Viper) {
	bindEnvAliases(v, "cronExecuteTime", "AIM_CRON_EXECUTE_TIME", "AIMENV_AIM_CRONTASK_CRONEXECUTETIME")
	bindEnvAliases(v, "retainChatRecords", "AIM_CRON_RETAIN_CHAT_RECORDS", "AIMENV_AIM_CRONTASK_RETAINCHATRECORDS")
	bindEnvAliases(v, "fileExpireTime", "AIM_CRON_FILE_EXPIRE_TIME", "AIMENV_AIM_CRONTASK_FILEEXPIRETIME")
	bindEnvAliases(v, "sdklogExpireTime", "AIM_CRON_SDKLOG_EXPIRE_TIME", "AIMENV_AIM_CRONTASK_SDKLOGEXPIRETIME")
	bindEnvAliases(v, "deleteObjectType", "AIM_CRON_DELETE_OBJECT_TYPES", "AIMENV_AIM_CRONTASK_DELETEOBJECTTYPE")
	bindEnvAliases(v, "sdklogObjectType", "AIM_CRON_SDKLOG_OBJECT_TYPES", "AIMENV_AIM_CRONTASK_SDKLOGOBJECTTYPE")
}
