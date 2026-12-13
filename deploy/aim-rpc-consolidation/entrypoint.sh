#!/bin/sh
# AIM 七个 RPC 的统一进程管理器（POSIX sh / busybox ash）
#
# 职责：
#   1. 启动 Kafka 回环中继（127.0.0.1:19194 -> docker 网关 19194），解决 advertised listener 固定为
#      127.0.0.1 时容器内不可达的问题（不改 Kafka 部署、不改消息协议）
#   2. 在同一容器内并行启动 7 个 RPC 进程，每个进程独立日志文件（/aim/logs/<svc>.log）
#   3. 启动后逐个校验端口监听，任一失败则整体失败退出（不会出现"容器健康但服务没起来"）
#   4. 运行期轮询子进程存活，任一退出即打印失败原因、终止其余进程并以非 0 退出
#   5. 收到 TERM/INT 时向全部子进程转发 TERM，等待优雅退出，超时后 KILL

set -u

CONFIG_DIR="${AIM_CONFIG_DIR:-/aim/config}"
LOG_DIR="${AIM_LOG_DIR:-/aim/logs}"
BIN_DIR="${AIM_BIN_DIR:-/aim/bin}"
PID_DIR="${AIM_PID_DIR:-/run/aim-rpc}"
START_TIMEOUT="${AIM_START_TIMEOUT:-60}"
STOP_TIMEOUT="${AIM_STOP_TIMEOUT:-25}"

KAFKA_RELAY_LISTEN_PORT="${AIM_KAFKA_RELAY_LISTEN_PORT:-19194}"
KAFKA_RELAY_TARGET_HOST="${AIM_KAFKA_RELAY_TARGET_HOST:-172.18.0.1}"
KAFKA_RELAY_TARGET_PORT="${AIM_KAFKA_RELAY_TARGET_PORT:-19194}"

# name:port —— 端口与各 RPC 配置文件里的 rpc.ports 一致
SERVICES="auth:10402 user:10408 friend:10404 group:10405 conversation:10403 msg:10406 third:10407"

SUP_LOG="$LOG_DIR/supervisor.log"

mkdir -p "$LOG_DIR" "$PID_DIR"

log() {
    printf '%s [supervisor] %s\n' "$(date -u '+%Y-%m-%dT%H:%M:%SZ')" "$*"
    printf '%s [supervisor] %s\n' "$(date -u '+%Y-%m-%dT%H:%M:%SZ')" "$*" >> "$SUP_LOG"
}

kill_all() {
    # $1 = signal
    for item in $SERVICES; do
        name="${item%%:*}"
        pidfile="$PID_DIR/$name.pid"
        [ -f "$pidfile" ] || continue
        pid="$(cat "$pidfile" 2>/dev/null || true)"
        if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
            kill "-$1" "$pid" 2>/dev/null || true
        fi
    done
    if [ -f "$PID_DIR/relay.pid" ]; then
        rpid="$(cat "$PID_DIR/relay.pid" 2>/dev/null || true)"
        if [ -n "$rpid" ] && kill -0 "$rpid" 2>/dev/null; then
            kill "-$1" "$rpid" 2>/dev/null || true
        fi
    fi
}

any_alive() {
    for item in $SERVICES; do
        name="${item%%:*}"
        pidfile="$PID_DIR/$name.pid"
        [ -f "$pidfile" ] || continue
        pid="$(cat "$pidfile" 2>/dev/null || true)"
        [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null && return 0
    done
    return 1
}

graceful_stop() {
    log "received stop signal, sending TERM to all RPC processes"
    kill_all TERM

    waited=0
    while [ "$waited" -lt "$STOP_TIMEOUT" ]; do
        if ! any_alive; then
            log "all RPC processes exited gracefully"
            exit 0
        fi
        sleep 1
        waited=$((waited + 1))
    done

    log "graceful stop timed out after ${STOP_TIMEOUT}s, sending KILL"
    kill_all KILL
    sleep 1
    exit 0
}

trap 'graceful_stop' TERM INT QUIT

log "starting RPC bundle, config=$CONFIG_DIR bin=$BIN_DIR"

# ---------- 0. Kafka 回环中继 ----------
if [ -x "$BIN_DIR/relay" ]; then
    AIM_RPC_BACKEND="$KAFKA_RELAY_TARGET_HOST" AIM_RPC_PORTS="$KAFKA_RELAY_TARGET_PORT" \
        "$BIN_DIR/relay" > "$LOG_DIR/kafka-relay.log" 2>&1 &
    echo $! > "$PID_DIR/relay.pid"
    log "started kafka loopback relay, container 127.0.0.1:$KAFKA_RELAY_LISTEN_PORT -> $KAFKA_RELAY_TARGET_HOST:$KAFKA_RELAY_TARGET_PORT (pid=$(cat "$PID_DIR/relay.pid"))"
fi

# ---------- 1. 启动 ----------
for item in $SERVICES; do
    name="${item%%:*}"
    port="${item#*:}"
    bin="$BIN_DIR/aim-rpc-$name"
    if [ ! -x "$bin" ]; then
        log "FATAL: binary missing or not executable: $bin"
        exit 1
    fi
    # 每个 RPC 独立日志文件，日志内以 [<svc>] 前缀标识来源
    "$bin" -c "$CONFIG_DIR" > "$LOG_DIR/$name.log" 2>&1 &
    pid=$!
    echo "$pid" > "$PID_DIR/$name.pid"
    log "started aim-rpc-$name pid=$pid port=$port log=$LOG_DIR/$name.log"
done

# ---------- 2. 启动就绪校验 ----------
deadline=$(( $(date +%s) + START_TIMEOUT ))
for item in $SERVICES; do
    name="${item%%:*}"
    port="${item#*:}"
    pidfile="$PID_DIR/$name.pid"
    pid="$(cat "$pidfile" 2>/dev/null || true)"

    while :; do
        if [ -z "$pid" ] || ! kill -0 "$pid" 2>/dev/null; then
            log "FATAL: aim-rpc-$name exited during startup (see $LOG_DIR/$name.log)"
            tail -n 20 "$LOG_DIR/$name.log" 2>/dev/null || true
            kill_all TERM
            exit 1
        fi
        if nc -z -w 1 127.0.0.1 "$port" 2>/dev/null; then
            log "aim-rpc-$name ready on $port"
            break
        fi
        if [ "$(date +%s)" -ge "$deadline" ]; then
            log "FATAL: aim-rpc-$name did not listen on $port within ${START_TIMEOUT}s"
            tail -n 20 "$LOG_DIR/$name.log" 2>/dev/null || true
            kill_all TERM
            exit 1
        fi
        sleep 1
    done
done

log "all 7 RPC services are listening, supervision active"

# ---------- 3. 运行期监督 ----------
while :; do
    sleep 3

    # relay 掉线：Kafka 会不可用，直接视为故障
    if [ -f "$PID_DIR/relay.pid" ]; then
        rpid="$(cat "$PID_DIR/relay.pid" 2>/dev/null || true)"
        if [ -z "$rpid" ] || ! kill -0 "$rpid" 2>/dev/null; then
            log "CRITICAL: kafka loopback relay is not running"
            printf '%s\n' "kafka-relay exited" > "$LOG_DIR/LAST_FAILURE"
            kill_all TERM
            sleep 2
            kill_all KILL
            exit 1
        fi
    fi

    for item in $SERVICES; do
        name="${item%%:*}"
        pidfile="$PID_DIR/$name.pid"
        pid="$(cat "$pidfile" 2>/dev/null || true)"
        if [ -z "$pid" ] || ! kill -0 "$pid" 2>/dev/null; then
            log "CRITICAL: aim-rpc-$name is not running (pid=$pid), shutting down bundle"
            tail -n 20 "$LOG_DIR/$name.log" 2>/dev/null || true
            printf '%s\n' "aim-rpc-$name exited" > "$LOG_DIR/LAST_FAILURE"
            kill_all TERM
            waited=0
            while [ "$waited" -lt 10 ]; do
                any_alive || break
                sleep 1
                waited=$((waited + 1))
            done
            kill_all KILL
            exit 1
        fi
    done
done
