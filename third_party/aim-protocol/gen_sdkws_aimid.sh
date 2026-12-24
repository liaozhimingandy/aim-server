#!/bin/sh
# 仅重新生成 sdkws（新增 aimId 字段），避免全量重生成带来无关 diff。
set -e
apk add --no-cache protobuf >/dev/null 2>&1
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.10 >/dev/null 2>&1
export PATH="$PATH:/root/go/bin"
protoc --go_out=./sdkws --go_opt=module=github.com/aim-im/aim-protocol/sdkws sdkws/sdkws.proto
# 与官方 gen.sh 保持一致：去掉 omitempty，保证空值字段也出现在 JSON 里
find ./sdkws -type f -name '*.pb.go' -exec sed -i 's/,omitempty"`/"`/g' {} +
echo "GEN_OK"
grep -n 'AimID' ./sdkws/sdkws.pb.go | head -5