#!/usr/bin/env sh
# 对象存储桶巡检：确认全项目只有项目桶（默认 aim），没有域名桶/垃圾桶。
#
# 用法（宿主机，Docker 可用）：
#   RUSTFS_ACCESS_KEY='<access-key>' RUSTFS_SECRET_KEY='<secret-key>' \
#     sh deploy/standalone/scripts/check_object_storage.sh
#   EXPECTED=aim RUSTFS_NETWORK=aim-server_aim RUSTFS_ACCESS_KEY=... RUSTFS_SECRET_KEY=... \
#     sh deploy/standalone/scripts/check_object_storage.sh
#
# 退出码：0 = 只有一个项目桶；1 = 发现额外桶。
#
# 只读巡检，不会删除任何东西。发现多余桶时先人工确认里面是否为空再决定是否清理。
set -eu

EXPECTED="${EXPECTED:-aim}"
NETWORK="${RUSTFS_NETWORK:-aim-server_aim}"
ENDPOINT="${RUSTFS_ENDPOINT:-http://rustfs:9000}"
: "${RUSTFS_ACCESS_KEY:?缺少 RUSTFS_ACCESS_KEY，请通过环境变量提供（不要写死在脚本里）}"
: "${RUSTFS_SECRET_KEY:?缺少 RUSTFS_SECRET_KEY，请通过环境变量提供（不要写死在脚本里）}"
AWS_ACCESS_KEY_ID="$RUSTFS_ACCESS_KEY"
AWS_SECRET_ACCESS_KEY="$RUSTFS_SECRET_KEY"
AWS_DEFAULT_REGION="${RUSTFS_REGION:-us-east-1}"

echo "== 巡检对象存储桶（期望只有 ${EXPECTED}）=="
BUCKETS=$(docker run --rm --network "$NETWORK" \
  -e AWS_ACCESS_KEY_ID="$AWS_ACCESS_KEY_ID" \
  -e AWS_SECRET_ACCESS_KEY="$AWS_SECRET_ACCESS_KEY" \
  -e AWS_DEFAULT_REGION="$AWS_DEFAULT_REGION" \
  amazon/aws-cli:latest --endpoint-url "$ENDPOINT" s3 ls 2>/dev/null | awk '{print $3}')

if [ -z "$BUCKETS" ]; then
  echo "!! 没有读到任何桶：检查 RustFS 是否在线、网络名与凭证是否正确"
  exit 1
fi

echo "$BUCKETS" | sed 's/^/  - /'

EXTRA=$(echo "$BUCKETS" | grep -v "^${EXPECTED}$" || true)
if [ -n "$EXTRA" ]; then
  echo ""
  echo "!! 发现非项目桶（可能由入口域名/历史误配置创建）："
  echo "$EXTRA" | sed 's/^/  ! /'
  echo ""
  echo "处理建议："
  echo "  1) 先确认桶内对象数：aws --endpoint-url $ENDPOINT s3 ls s3://<bucket> --recursive | wc -l"
  echo "  2) 空桶且确认无业务引用后，才允许删除：aws --endpoint-url $ENDPOINT s3 rb s3://<bucket>"
  echo "  3) 确认 RUSTFS_SERVER_DOMAINS 未被设置（设置后域名会变成桶名来源）"
  exit 1
fi

echo ""
echo "OK：只有项目桶 ${EXPECTED}，对象存储与入口域名解绑。"