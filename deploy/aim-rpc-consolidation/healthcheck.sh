#!/bin/sh
# AIM RPC 整合容器健康检查
# 判定标准：7 个 RPC 全部"进程存活 + 端口可连接"才算 healthy，任一不满足即 unhealthy。
# 与 supervisor 的运行期监督形成双层保障：
#   supervisor 负责发现进程退出并让容器停止；
#   healthcheck 负责在进程"假活"（进程在但端口不通）时也能暴露为 unhealthy。

set -u

PID_DIR="${AIM_PID_DIR:-/run/aim-rpc}"
SERVICES="auth:10402 user:10408 friend:10404 group:10405 conversation:10403 msg:10406 third:10407"

fail=0
detail=""
ok_count=0

for item in $SERVICES; do
    name="${item%%:*}"
    port="${item#*:}"
    pidfile="$PID_DIR/$name.pid"

    pid=""
    [ -f "$pidfile" ] && pid="$(cat "$pidfile" 2>/dev/null || true)"

    if [ -z "$pid" ] || ! kill -0 "$pid" 2>/dev/null; then
        detail="$detail $name(process-down)"
        fail=1
        continue
    fi

    if ! nc -z -w 2 127.0.0.1 "$port" 2>/dev/null; then
        detail="$detail $name(port-$port-down)"
        fail=1
        continue
    fi

    ok_count=$((ok_count + 1))
done

if [ "$fail" -eq 0 ]; then
    echo "HEALTHY: ${ok_count}/7 rpc alive and listening"
    exit 0
fi

echo "UNHEALTHY:${detail}"
exit 1
