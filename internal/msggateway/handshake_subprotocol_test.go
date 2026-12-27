package msggateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// WEB-02 端到端握手测试：不依赖 Redis/Kafka/RPC，只验证「浏览器能不能用子协议把 token 送进来」。
//
// 用与生产相同的 Upgrader 配置（Subprotocols: aim.v1）起一个 httptest 服务，
// 再按浏览器的方式发起握手：子协议列表 = ["aim.v1", "aim.token.<jwt>"]，URL 里不带 token。
// 断言：1) 服务端协商出 aim.v1（浏览器要求服务端回显其中某一个，否则握手失败）；
// 2) ParseEssentialArgs 能从子协议里取到 token；
// 3) query 带 token 的旧客户端依旧可用。
func TestGatewaySubprotocolHandshake(t *testing.T) {
	upgrader := websocket.Upgrader{
		HandshakeTimeout: 5 * time.Second,
		CheckOrigin:      func(r *http.Request) bool { return true },
		Subprotocols:     []string{WebSocketSubprotocol},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := &UserConnContext{Req: r, info: &UserConnContextInfo{}}
		if err := ctx.ParseEssentialArgs(); err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteMessage(websocket.TextMessage, []byte(ctx.GetToken()))
	}))
	defer srv.Close()

	url := "ws" + strings.TrimPrefix(srv.URL, "http") +
		"?sendID=u1&platformID=5&operationID=op1&isBackground=false&sdkType=js"

	// 1) 子协议方式：URL 不带 token
	dialer := websocket.Dialer{Subprotocols: gatewaySubprotocolHeaders("header-token"), HandshakeTimeout: 5 * time.Second}
	conn, resp, err := dialer.Dial(url, nil)
	require.NoError(t, err)
	defer conn.Close()
	assert.Equal(t, WebSocketSubprotocol, conn.Subprotocol())
	assert.Equal(t, WebSocketSubprotocol, resp.Header.Get("Sec-WebSocket-Protocol"))
	_, payload, err := conn.ReadMessage()
	require.NoError(t, err)
	assert.Equal(t, "header-token", string(payload))

	// 2) 老客户端：token 仍在 query 里，握手照旧成功
	legacyDialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	legacyConn, _, err := legacyDialer.Dial(url+"&token=query-token", nil)
	require.NoError(t, err)
	defer legacyConn.Close()
	_, legacyPayload, err := legacyConn.ReadMessage()
	require.NoError(t, err)
	assert.Equal(t, "query-token", string(legacyPayload))

	// 3) 两边都没有 token：仍然拒绝（不能让新通道放宽鉴权）
	noTokenDialer := websocket.Dialer{Subprotocols: []string{WebSocketSubprotocol}, HandshakeTimeout: 5 * time.Second}
	_, noTokenResp, err := noTokenDialer.Dial(url, nil)
	require.Error(t, err)
	if noTokenResp != nil {
		assert.Equal(t, http.StatusUnauthorized, noTokenResp.StatusCode)
	}
}

// gatewaySubprotocolHeaders 按 Web 端 gatewaySubprotocols() 的输出顺序构造子协议列表。
func gatewaySubprotocolHeaders(token string) []string {
	return []string{WebSocketSubprotocol, SubprotocolTokenPrefix + token}
}
