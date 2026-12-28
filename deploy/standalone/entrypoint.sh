#!/bin/sh
# AIM Server 镜像默认入口：把环境变量渲染成 AIM 的 YAML 配置，再启动全部服务。
# 典型用法：docker run -d --env-file .env -p 10002:10002 -p 10001:10001 <image>
# 镜像内其余默认配置（discovery、aim-api、msggateway、各 RPC 等）保持不变。
set -eu

SERVER_DIR=${SERVER_DIR:-/aim-server}
CONFIG_DIR=${AIM_CONFIG_DIR:-$SERVER_DIR/config}
MAGE_BIN=$SERVER_DIR/_output/bin/aim-mage
umask 077

log() {
  printf '[aim-server] %s\n' "$*"
}

die() {
  printf '[aim-server] ERROR: %s\n' "$*" >&2
  exit 1
}

# 传了参数就当作一次性命令执行，便于排查，例如：
#   docker run --rm <image> /bin/sh
#   docker run --rm <image> aim-mage check
if [ "$#" -gt 0 ]; then
  exec "$@"
fi

# 用 printenv 读取变量，避免 eval 被凭证里的特殊字符影响。
require() {
  _req_value=$(printenv "$1" 2>/dev/null || true)
  [ -n "$_req_value" ] || die "缺少环境变量 $1"
}

require POSTGRES_HOST
require POSTGRES_PASSWORD
require REDIS_ADDRESS
require KAFKA_ADDRESS
require S3_ENDPOINT
require S3_ACCESS_KEY
require S3_SECRET_KEY
require SHARE_SECRET

[ -d "$CONFIG_DIR" ] || die "配置目录不存在：$CONFIG_DIR"
if ! ( : > "$CONFIG_DIR/.aim-write-test" ) 2>/dev/null; then
  die "配置目录不可写：$CONFIG_DIR（只读挂载时请改为可写，或用 AIM_CONFIG_DIR 指定其他目录）"
fi
rm -f "$CONFIG_DIR/.aim-write-test"

printf '[aim-server] 渲染配置：postgres=%s redis=%s kafka=%s s3=%s\n' \
  "$POSTGRES_HOST" "$REDIS_ADDRESS" "$KAFKA_ADDRESS" "$S3_ENDPOINT"

cat > "$CONFIG_DIR/postgres.yml" <<EOF
enable: true
host: "${POSTGRES_HOST}"
port: ${POSTGRES_PORT:-5432}
database: "${POSTGRES_DATABASE:-aim}"
username: "${POSTGRES_USERNAME:-aim}"
password: "${POSTGRES_PASSWORD}"
sslMode: "${POSTGRES_SSL_MODE:-disable}"
sslRootCert: "${POSTGRES_SSL_ROOT_CERT:-}"
maxOpenConns: ${POSTGRES_MAX_OPEN_CONNS:-10}
maxIdleConns: ${POSTGRES_MAX_IDLE_CONNS:-2}
connMaxLifeTime: ${POSTGRES_CONN_MAX_LIFE_TIME:-30}
connMaxIdleTime: ${POSTGRES_CONN_MAX_IDLE_TIME:-10}
migrateOnStart: ${POSTGRES_MIGRATE_ON_START:-true}
EOF

cat > "$CONFIG_DIR/redis.yml" <<EOF
address: [ "${REDIS_ADDRESS}" ]
username: "${REDIS_USERNAME:-}"
password: "${REDIS_PASSWORD:-}"
redisMode: "${REDIS_MODE:-standalone}"
db: ${REDIS_DB:-0}
maxRetry: ${REDIS_MAX_RETRY:-10}
poolSize: ${REDIS_POOL_SIZE:-100}
EOF

cat > "$CONFIG_DIR/kafka.yml" <<EOF
username: "${KAFKA_USERNAME:-}"
password: "${KAFKA_PASSWORD:-}"
producerAck: ${KAFKA_PRODUCER_ACK:-}
compressType: "${KAFKA_COMPRESS_TYPE:-none}"
address: [ "${KAFKA_ADDRESS}" ]
toRedisTopic: "${KAFKA_TO_REDIS_TOPIC:-toRedis}"
toPGTopic: "${KAFKA_TO_PG_TOPIC:-toPG}"
toDLQTopic: "${KAFKA_TO_DLQ_TOPIC:-toPG.dlq}"
toPushTopic: "${KAFKA_TO_PUSH_TOPIC:-toPush}"
toOfflinePushTopic: "${KAFKA_TO_OFFLINE_PUSH_TOPIC:-toOfflinePush}"
toRedisGroupID: "${KAFKA_TO_REDIS_GROUP_ID:-redis}"
toPGGroupID: "${KAFKA_TO_PG_GROUP_ID:-aim-pg}"
toPushGroupID: "${KAFKA_TO_PUSH_GROUP_ID:-push}"
toOfflinePushGroupID: "${KAFKA_TO_OFFLINE_PUSH_GROUP_ID:-push}"
tls:
  enableTLS: ${KAFKA_TLS_ENABLE:-false}
  caCrt: "${KAFKA_TLS_CA_CRT:-}"
  clientCrt: "${KAFKA_TLS_CLIENT_CRT:-}"
  clientKey: "${KAFKA_TLS_CLIENT_KEY:-}"
  clientKeyPwd: "${KAFKA_TLS_CLIENT_KEY_PWD:-}"
  insecureSkipVerify: ${KAFKA_TLS_INSECURE_SKIP_VERIFY:-false}
EOF

cat > "$CONFIG_DIR/object-storage.yml" <<EOF
provider: s3
endpoint: "${S3_ENDPOINT}"
publicEndpoint: "${S3_PUBLIC_ENDPOINT:-}"
region: "${S3_REGION:-us-east-1}"
bucket: "${S3_BUCKET:-aim}"
accessKeyID: "${S3_ACCESS_KEY}"
secretAccessKey: "${S3_SECRET_KEY}"
forcePathStyle: ${S3_FORCE_PATH_STYLE:-true}
publicRead: ${S3_PUBLIC_READ:-false}
EOF

# 定时任务/对象保留策略：保留天数属于部署期策略，必须可用环境变量调整，
# 不要在运行时改镜像内的配置文件（容器重建即失效）。
cat > "$CONFIG_DIR/aim-crontask.yml" <<EOF
cronExecuteTime: ${AIM_CRON_EXECUTE_TIME:-0 2 * * *}
retainChatRecords: ${AIM_CRON_RETAIN_CHAT_RECORDS:-365}
# 聊天媒体（图片/语音/视频/视频封面/文件）保留天数；到期后消息里的媒体地址会 404。
fileExpireTime: ${AIM_CRON_FILE_EXPIRE_TIME:-15}
# SDK 日志单独保留天数。
sdklogExpireTime: ${AIM_CRON_SDKLOG_EXPIRE_TIME:-28}
# group_name 为空的历史对象（早期客户端未传 cause）随聊天媒体一起清理；
# 被 im_user/im_group 的 face_url 引用的头像对象会被服务端跳过。
deleteObjectType: ${AIM_CRON_DELETE_OBJECT_TYPES:-["msg-picture","msg-file","msg-voice","msg-video","msg-video-snapshot"]}
sdklogObjectType: ${AIM_CRON_SDKLOG_OBJECT_TYPES:-["sdklog"]}
EOF

# RTC / LiveKit：镜像内不写死 LiveKit 地址与密钥，统一通过 RTC_* 环境变量渲染。
RTC_ENABLE=$(printf '%s' "${RTC_ENABLE:-true}" | tr '[:upper:]' '[:lower:]')
case "$RTC_ENABLE" in
  false|0|no|off) RTC_ENABLE=false ;;
  *) RTC_ENABLE=true ;;
esac
if [ "$RTC_ENABLE" = "true" ]; then
  require RTC_LIVEKITURL
  require RTC_LIVEKITAPIKEY
  require RTC_LIVEKITAPISECRET
  if [ -z "${RTC_LIVEKITAPIURL:-}" ]; then
    log "提示：未设置 RTC_LIVEKITAPIURL，服务端将从 RTC_LIVEKITURL 推导；容器内不可达时请显式配置"
  fi
fi

cat > "$CONFIG_DIR/aim-rtc.yml" <<EOF
enable: ${RTC_ENABLE}
livekitURL: "${RTC_LIVEKITURL:-}"
livekitAPIURL: "${RTC_LIVEKITAPIURL:-}"
livekitAPIKey: "${RTC_LIVEKITAPIKEY:-}"
livekitAPISecret: "${RTC_LIVEKITAPISECRET:-}"
roomPrefix: "aim"
callTimeoutSeconds: 45
tokenTTLSeconds: 600
limits:
  audio:
    maxParticipants: 9
  video:
    maxParticipants: 9
  disconnectGraceSeconds: 30
webhook:
  enabled: true
  maxBodyBytes: 1048576
  timeoutSeconds: 5
  maxConcurrency: 16
  maxAttempts: 5
  retryBackoffSeconds: 5
reconcile:
  enabled: true
  intervalSeconds: 15
  queryTimeoutSeconds: 5
  missingRounds: 2
  cleanupMaxAttempts: 8
  cleanupRetrySeconds: 5
EOF

# 离线推送：默认 none 关闭；启用 getui/jpush 时才校验对应凭据。
PUSH_ENABLE=$(printf '%s' "${PUSH_ENABLE:-none}" | tr '[:upper:]' '[:lower:]')
case "$PUSH_ENABLE" in
  getui)
    require PUSH_GETUI_APPKEY
    require PUSH_GETUI_MASTERSECRET
    ;;
  jpush)
    require PUSH_JPUSH_APPKEY
    require PUSH_JPUSH_MASTERSECRET
    ;;
esac

cat > "$CONFIG_DIR/aim-push.yml" <<EOF
rpc:
  registerIP:
  listenIP: 0.0.0.0
  autoSetPorts: false
  ports: [ 10170, 10171, 10172, 10173, 10174, 10175, 10176, 10177, 10178, 10179, 10180, 10181, 10182, 10183, 10184, 10185 ]
prometheus:
  enable: true
  ports: [ 12170, 12171, 12172, 12173, 12174, 12175, 12176, 12177, 12178, 12179, 12180, 12182, 12183, 12184, 12185, 12186 ]
maxConcurrentWorkers: 3
enable: "${PUSH_ENABLE}"
geTui:
  pushUrl: "https://restapi.getui.com/v2/\$appId"
  masterSecret: "${PUSH_GETUI_MASTERSECRET:-}"
  appKey: "${PUSH_GETUI_APPKEY:-}"
  intent: "${PUSH_GETUI_INTENT:-}"
  channelID: "${PUSH_GETUI_CHANNELID:-}"
  channelName: "${PUSH_GETUI_CHANNELNAME:-}"
fcm:
  filePath: "${PUSH_FCM_FILEPATH:-}"
  authURL: "${PUSH_FCM_AUTHURL:-}"
jpush:
  appKey: "${PUSH_JPUSH_APPKEY:-}"
  masterSecret: "${PUSH_JPUSH_MASTERSECRET:-}"
  pushURL: "${PUSH_JPUSH_PUSHURL:-}"
  pushIntent: "${PUSH_JPUSH_PUSHINTENT:-}"
iosPush:
  pushSound: "${PUSH_IOS_PUSHSOUND:-xxx}"
  badgeCount: true
  production: ${PUSH_IOS_PRODUCTION:-false}
fullUserCache: ${PUSH_FULL_USER_CACHE:-false}
EOF

cat > "$CONFIG_DIR/share.yml" <<EOF
secret: "${SHARE_SECRET}"
rpcRegisterName:
  user: user
  friend: friend
  msg: msg
  push: push
  messageGateway: messageGateway
  group: group
  auth: auth
  conversation: conversation
  third: third
  qr: qr

imAdminUserID: [ "${IM_ADMIN_USER_ID:-imAdmin}" ]
aimTeamUserID: "${AIM_TEAM_USER_ID:-u_aim_team}"

multiLogin:
  policy: 1
  maxNumOneEnd: 30

rpcMaxBodySize:
  requestMaxBodySize: 8388608
  responseMaxBodySize: 8388608
EOF

cat > "$CONFIG_DIR/log.yml" <<EOF
storageLocation: /aim-server/logs/
rotationTime: 24
remainRotationCount: 2
remainLogLevel: ${LOG_LEVEL:-6}
isStdout: true
isJson: ${LOG_JSON:-false}
isSimplify: true
EOF

log "配置已生成"

if [ "${AIM_CONFIG_ONLY:-0}" = "1" ]; then
  log "AIM_CONFIG_ONLY=1，只渲染配置，不启动服务"
  exit 0
fi

[ -x "$MAGE_BIN" ] || die "找不到可执行文件：$MAGE_BIN"

# 容器收到 TERM 时先停掉 AIM 的进程，避免 docker stop 只能等超时后 SIGKILL。
on_stop() {
  trap '' TERM INT
  log "收到停止信号，正在停止 AIM 服务"
  if command -v timeout >/dev/null 2>&1; then
    timeout 25 "$MAGE_BIN" stop >/dev/null 2>&1 || true
  else
    "$MAGE_BIN" stop >/dev/null 2>&1 || true
  fi
  exit 143
}
trap on_stop TERM INT

log "启动 AIM 服务"
"$MAGE_BIN" start
log "AIM 服务已启动，容器保持运行"

while :; do
  sleep 3600 &
  wait $! || true
done
