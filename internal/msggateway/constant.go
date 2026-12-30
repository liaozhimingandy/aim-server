// Copyright © 2023 OpenIM. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package msggateway

import "time"

// KickReasonMetadataKey 由 API 通过 gRPC metadata 传入踢线原因，避免修改 protobuf 字段。
const KickReasonMetadataKey = "x-aim-kick-reason"

const (
	WsUserID                = "sendID"
	CommonUserID            = "userID"
	PlatformID              = "platformID"
	ConnID                  = "connID"
	Token                   = "token"
	OperationID             = "operationID"
	Compression             = "compression"
	GzipCompressionProtocol = "gzip"
	BackgroundStatus        = "isBackground"
	SendResponse            = "isMsgResp"
	SDKType                 = "sdkType"
)

const (
	GoSDK = "go"
	JsSDK = "js"
)

// WebSocket 子协议（WEB-02）：浏览器无法设置自定义请求头，改用子协议承载 token。
//   - WebSocketSubprotocol：握手协商的固定子协议，服务端必须在响应里回显它；
//   - SubprotocolTokenPrefix：形如 "aim.token.<jwt>"，服务端剥离前缀得到 token。
const (
	WebSocketSubprotocol   = "aim.v1"
	SubprotocolTokenPrefix = "aim.token."
)

const (
	WebSocket = iota + 1
)

const (
	// Websocket Protocol.
	WSGetNewestSeq        = 1001
	WSPullMsgBySeqList    = 1002
	WSSendMsg             = 1003
	WSSendSignalMsg       = 1004
	WSPullMsg             = 1005
	WSGetConvMaxReadSeq   = 1006
	WsPullConvLastMessage = 1007
	WSPushMsg             = 2001
	WSKickOnlineMsg       = 2002
	WsLogoutMsg           = 2003
	WsSetBackgroundStatus = 2004
	WsSubUserOnlineStatus = 2005
	WSDataError           = 3001
)

const (
	// Time allowed to write a message to the peer.
	writeWait = 10 * time.Second

	// Web 端：服务端每 27s 主动 Ping，浏览器由网络栈自动回 Pong，30s 读超时保持不变。
	// Time allowed to read the next pong message from the peer.
	pongWait = 30 * time.Second

	// Send pings to peer with this period. Must be less than pongWait.
	pingPeriod = (pongWait * 9) / 10

	// 原生端（Android/iOS/桌面）：客户端负责心跳，前台固定 120s，
	// 后台 10 分钟后按 120→180→240→300s 自适应探测，最大间隔叠加 ±10% 抖动为 330s。
	// 服务端读超时必须覆盖最大心跳并留出网络余量，与 SDK 的 pongWait=360s 保持一致。
	nativePongWait = 360 * time.Second

	// Maximum message size allowed from peer.
	// 必须与 SDK 侧 internal/interaction/long_conn_mgr.go 的 maxMessageSize 保持一致：
	// 两边都是 1 MiB。历史上服务端是 51200（50 KiB）而 SDK 是 1 MiB，
	// 造成"SDK 能发、服务端收下就 close 1009"的隐性断链，已统一。
	maxMessageSize = 1024 * 1024
)
