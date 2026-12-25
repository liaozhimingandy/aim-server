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

package api

import (
	"context"
	"google.golang.org/grpc"
	"math/rand"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/aim-im/aim-protocol/third"
	"github.com/aim-im/aim-tools/a2r"
	"github.com/aim-im/aim-tools/errs"
	"github.com/aim-im/aim-tools/mcontext"
	"github.com/gin-gonic/gin"
)

type ThirdApi struct {
	GrafanaUrl string
	Client     third.ThirdClient
}

func NewThirdApi(client third.ThirdClient, grafanaUrl string) ThirdApi {
	return ThirdApi{Client: client, GrafanaUrl: grafanaUrl}
}

func (o *ThirdApi) FcmUpdateToken(c *gin.Context) {
	a2r.Call(c, third.ThirdClient.FcmUpdateToken, o.Client)
}

func (o *ThirdApi) SetAppBadge(c *gin.Context) {
	a2r.Call(c, third.ThirdClient.SetAppBadge, o.Client)
}

// #################### s3 ####################

func setURLPrefixOption[A, B, C any](_ func(client C, ctx context.Context, req *A, options ...grpc.CallOption) (*B, error), fn func(*A) error) *a2r.Option[A, B] {
	return &a2r.Option[A, B]{
		BindAfter: fn,
	}
}

// objectURLPrefix 是写进消息体的媒体对象外部访问前缀（例如
// https://api.aim.alsoapp.com/object/）。
//
// 为什么不能直接用 c.Request.Host：客户端可以用任意入口访问（内网 IP、局域网
// 地址、公网域名），把请求 Host 持久化进消息会让同一条消息跟入口绑定，
// 换网络后立刻失效（历史上已写入过 http://192.168.0.105:10002/object/...）。
// 因此优先使用部署侧配置的稳定前缀，仅在未配置时才按请求头推导。
var objectURLPrefix string

// SetObjectURLPrefix 由路由初始化时注入稳定的媒体访问前缀。
// 传入空字符串表示回到"按请求头推导"的兼容模式。
func SetObjectURLPrefix(prefix string) {
	p := strings.TrimSpace(prefix)
	if p == "" {
		objectURLPrefix = ""
		return
	}
	if !strings.HasSuffix(p, "/") {
		p += "/"
	}
	objectURLPrefix = p
}

func setURLPrefix(c *gin.Context, urlPrefix *string) error {
	// 1) 部署配置的稳定前缀优先（推荐，AIM_OBJECT_URL_PREFIX）。
	if objectURLPrefix != "" {
		*urlPrefix = objectURLPrefix
		return nil
	}
	// 2) 兼容：客户端显式声明自己的对外 API 地址。
	if host := strings.TrimSpace(c.GetHeader("X-Request-Api")); host != "" {
		if strings.HasSuffix(host, "/") {
			*urlPrefix = host + "object/"
		} else {
			*urlPrefix = host + "/object/"
		}
		return nil
	}
	// 3) 最后兜底：按请求推导（识别反向代理头，避免把内部 Host 写进去）。
	scheme := "http"
	if c.Request.TLS != nil {
		scheme = "https"
	}
	if p := strings.TrimSpace(c.GetHeader("X-Forwarded-Proto")); p == "https" || p == "http" {
		scheme = p
	}
	host := c.Request.Host
	if fwd := strings.TrimSpace(c.GetHeader("X-Forwarded-Host")); fwd != "" {
		host = fwd
	}
	u := url.URL{
		Scheme: scheme,
		Host:   host,
		Path:   "/object/",
	}
	*urlPrefix = u.String()
	return nil
}

func (o *ThirdApi) PartLimit(c *gin.Context) {
	a2r.Call(c, third.ThirdClient.PartLimit, o.Client)
}

func (o *ThirdApi) PartSize(c *gin.Context) {
	a2r.Call(c, third.ThirdClient.PartSize, o.Client)
}

func (o *ThirdApi) InitiateMultipartUpload(c *gin.Context) {
	opt := setURLPrefixOption(third.ThirdClient.InitiateMultipartUpload, func(req *third.InitiateMultipartUploadReq) error {
		return setURLPrefix(c, &req.UrlPrefix)
	})
	a2r.Call(c, third.ThirdClient.InitiateMultipartUpload, o.Client, opt)
}

func (o *ThirdApi) AuthSign(c *gin.Context) {
	a2r.Call(c, third.ThirdClient.AuthSign, o.Client)
}

func (o *ThirdApi) CompleteMultipartUpload(c *gin.Context) {
	opt := setURLPrefixOption(third.ThirdClient.CompleteMultipartUpload, func(req *third.CompleteMultipartUploadReq) error {
		return setURLPrefix(c, &req.UrlPrefix)
	})
	a2r.Call(c, third.ThirdClient.CompleteMultipartUpload, o.Client, opt)
}

func (o *ThirdApi) AccessURL(c *gin.Context) {
	a2r.Call(c, third.ThirdClient.AccessURL, o.Client)
}

func (o *ThirdApi) InitiateFormData(c *gin.Context) {
	a2r.Call(c, third.ThirdClient.InitiateFormData, o.Client)
}

func (o *ThirdApi) CompleteFormData(c *gin.Context) {
	opt := setURLPrefixOption(third.ThirdClient.CompleteFormData, func(req *third.CompleteFormDataReq) error {
		return setURLPrefix(c, &req.UrlPrefix)
	})
	a2r.Call(c, third.ThirdClient.CompleteFormData, o.Client, opt)
}

func (o *ThirdApi) ObjectRedirect(c *gin.Context) {
	// gin 的通配参数带前导 "/"（重复斜杠时会带多个），对象 key 本身不会以 "/" 开头，统一剥掉。
	name := strings.TrimLeft(c.Param("name"), "/")
	if name == "" {
		c.String(http.StatusBadRequest, "name is empty")
		return
	}
	// 对象 key 不会以 "/" 结尾，这种请求（典型来源是浏览器或代理自动补的尾斜杠）一定取不到对象。
	// 以前会拿 "xxx.png/" 去查元数据，查不到后一路被当成服务端故障返回 500；
	// 这里直接按「没有这个对象」返回 404，既省掉一次必然失败的 RPC，也不再污染 5xx 指标。
	if strings.HasSuffix(name, "/") {
		c.String(http.StatusNotFound, "object not found")
		return
	}
	operationID := c.Query("operationID")
	if operationID == "" {
		operationID = strconv.Itoa(rand.Int())
	}
	ctx := mcontext.SetOperationID(c, operationID)
	query := make(map[string]string)
	for key, values := range c.Request.URL.Query() {
		if len(values) == 0 {
			continue
		}
		query[key] = values[0]
	}
	resp, err := o.Client.AccessURL(ctx, &third.AccessURLReq{Name: name, Query: query})
	if err != nil {
		if errs.ErrArgs.Is(err) {
			c.String(http.StatusBadRequest, err.Error())
			return
		}
		if errs.ErrRecordNotFound.Is(err) {
			c.String(http.StatusNotFound, err.Error())
			return
		}
		c.String(http.StatusInternalServerError, err.Error())
		return
	}
	c.Redirect(http.StatusFound, resp.Url)
}

// #################### logs ####################.
func (o *ThirdApi) UploadLogs(c *gin.Context) {
	a2r.Call(c, third.ThirdClient.UploadLogs, o.Client)
}

func (o *ThirdApi) DeleteLogs(c *gin.Context) {
	a2r.Call(c, third.ThirdClient.DeleteLogs, o.Client)
}

func (o *ThirdApi) SearchLogs(c *gin.Context) {
	a2r.Call(c, third.ThirdClient.SearchLogs, o.Client)
}

func (o *ThirdApi) GetPrometheus(c *gin.Context) {
	c.Redirect(http.StatusFound, o.GrafanaUrl)
}
