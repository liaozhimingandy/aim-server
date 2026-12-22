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
