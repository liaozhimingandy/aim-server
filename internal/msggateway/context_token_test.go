package msggateway

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// WEB-02：token 允许通过 Sec-WebSocket-Protocol 承载，URL query 里不再需要 token。

func gatewayTestContext(rawQuery string, protocols ...string) *UserConnContext {
	header := http.Header{}
	for _, p := range protocols {
		header.Add("Sec-WebSocket-Protocol", p)
	}
	_ = rawQuery
	return &UserConnContext{
		Req:  &http.Request{URL: &url.URL{RawQuery: rawQuery}, Header: header},
		info: &UserConnContextInfo{},
	}
}

func TestTokenFromSubprotocols(t *testing.T) {
	header := http.Header{}
	header.Add("Sec-WebSocket-Protocol", "aim.v1, aim.token.abc.def.ghi")
	assert.Equal(t, "abc.def.ghi", tokenFromSubprotocols(header))

	// 没有 token 子协议时返回空串，调用方继续走原来的 query 逻辑。
	assert.Equal(t, "", tokenFromSubprotocols(http.Header{}))
	header2 := http.Header{}
	header2.Add("Sec-WebSocket-Protocol", "aim.v1")
	assert.Equal(t, "", tokenFromSubprotocols(header2))
}

func TestParseByQueryTokenFromSubprotocol(t *testing.T) {
	// query 不带 token，token 来自子协议
	ctx := gatewayTestContext(
		"sendID=u1&platformID=5&operationID=op1&isBackground=false&sdkType=js",
		"aim.v1, aim.token.header-token",
	)
	require.NoError(t, ctx.ParseEssentialArgs())
	assert.Equal(t, "header-token", ctx.GetToken())
	assert.Equal(t, "u1", ctx.GetUserID())

	// query 带 token 的老客户端行为不变
	ctx = gatewayTestContext(
		"sendID=u1&platformID=5&operationID=op1&isBackground=false&sdkType=js&token=query-token",
		"aim.v1, aim.token.header-token",
	)
	require.NoError(t, ctx.ParseEssentialArgs())
	assert.Equal(t, "query-token", ctx.GetToken())

	// 两边都没有 token 仍然报错，不能因为新增通道放宽校验
	ctx = gatewayTestContext("sendID=u1&platformID=5&operationID=op1&isBackground=false&sdkType=js", "aim.v1")
	assert.Error(t, ctx.ParseEssentialArgs())
}
