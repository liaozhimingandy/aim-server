#!/bin/sh
# 重新生成 sdkws（新增 userName 字段）与 user（新增用户名相关 RPC）。
set -e
apk add --no-cache protobuf >/dev/null 2>&1
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.10 >/dev/null 2>&1
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.5.1 >/dev/null 2>&1
export PATH="$PATH:/root/go/bin"

protoc --go_out=./sdkws --go_opt=module=github.com/aim-im/aim-protocol/sdkws sdkws/sdkws.proto
protoc --go_out=./user --go_opt=module=github.com/aim-im/aim-protocol/user user/user.proto
protoc --go-grpc_out=./user --go-grpc_opt=module=github.com/aim-im/aim-protocol/user user/user.proto

# 与官方 gen.sh 保持一致：去掉 omitempty
find ./sdkws ./user -type f -name '*.pb.go' -exec sed -i 's/,omitempty"`/"`/g' {} +
echo "GEN_OK"
grep -c 'UserName' ./sdkws/sdkws.pb.go
grep -c 'SetUserName' ./user/user_grpc.pb.go