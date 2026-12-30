#!/bin/sh
# 镜像默认入口。
# 配置优先级固定为：程序默认值 < /aim-server/config/*.yml（镜像内置仓库 config/）< ENV 环境变量。
# 入口脚本只校验并启动服务，不再把 ENV 渲染成 YAML，也不再要求配置目录可写。
set -eu

SERVER_DIR=${SERVER_DIR:-/aim-server}
CONFIG_DIR=$SERVER_DIR/config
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

[ -d "$CONFIG_DIR" ] || die "配置目录不存在：$CONFIG_DIR"
for _cfg in postgres.yml redis.yml kafka.yml object-storage.yml share.yml log.yml \
  discovery.yml local-cache.yml notification.yml webhooks.yml \
  aim-api.yml aim-msggateway.yml aim-msgtransfer.yml aim-push.yml aim-rtc.yml aim-crontask.yml \
  aim-rpc-auth.yml aim-rpc-conversation.yml aim-rpc-friend.yml aim-rpc-group.yml \
  aim-rpc-msg.yml aim-rpc-qr.yml aim-rpc-third.yml aim-rpc-user.yml; do
  [ -r "$CONFIG_DIR/$_cfg" ] || die "配置文件不存在或不可读：$CONFIG_DIR/$_cfg"
done

find_check_component() {
  for _bin in "$SERVER_DIR"/_output/bin/tools/*/*/check-component; do
    [ -x "$_bin" ] && { printf '%s' "$_bin"; return 0; }
  done
  return 1
}

CHECK_BIN=$(find_check_component || true)
[ -n "$CHECK_BIN" ] || die "找不到配置校验工具 check-component"

# 仅校验配置并打印生效结果（敏感字段只显示 set/empty），不连接任何外部依赖。
# 可用于 CI 或上线前验证 ENV 是否覆盖了正确配置项。
if [ "${AIM_CONFIG_ONLY:-0}" = "1" ]; then
  log "AIM_CONFIG_ONLY=1，仅校验配置并打印生效配置"
  "$CHECK_BIN" -config-only -c "$CONFIG_DIR"
  exit $?
fi

# 启动前先做纯配置校验：配置解析失败、缺失凭据、非法 ENV 类型会立即失败。
log "校验配置目录：$CONFIG_DIR（优先级：程序默认值 < config < ENV）"
"$CHECK_BIN" -config-only -c "$CONFIG_DIR"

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
# 防止 StartTools 失败时 mage 正常返回导致容器空转。
"$MAGE_BIN" check
log "AIM 服务已启动，容器保持运行"

while :; do
  sleep 3600 &
  wait $! || true
done
