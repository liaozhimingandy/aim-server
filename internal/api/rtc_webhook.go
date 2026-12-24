package api

import (
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"aim/aim-server/internal/rtc"
	"github.com/aim-im/aim-tools/log"
)

// LiveKitWebhook 接收 LiveKit 服务端 Webhook（POST /rtc/webhook/livekit）。
// 该接口不经过 AIM 用户 token 鉴权（已加入 router.Whitelist），而是严格使用 LiveKit API Secret
// 校验请求头 JWT 签名与请求体哈希；验签失败 401、超限 413、非法 JSON 400。
// 请求体限制由 http.MaxBytesReader 强制执行；处理并发由 rtc.Service.webhookSem 控制。
func (a *RTCApi) LiveKitWebhook(c *gin.Context) {
	if !a.svc.WebhookEnabled() {
		c.JSON(http.StatusNotFound, gin.H{"error": "rtc webhook disabled"})
		return
	}
	maxBytes := a.svc.WebhookMaxBodyBytes()
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, int64(maxBytes))
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			log.ZWarn(c.Request.Context(), "rtc livekit webhook body too large", err,
				"errorCode", "webhook_body_too_large", "maxBodyBytes", maxBytes)
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "payload too large"})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": "read body failed"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), a.svc.WebhookTimeout())
	defer cancel()
	res, err := a.svc.HandleLiveKitWebhook(ctx, c.Request.Header.Get("Authorization"), body)
	if err != nil {
		switch {
		case errors.Is(err, rtc.ErrWebhookDisabled):
			c.JSON(http.StatusNotFound, gin.H{"error": "rtc webhook disabled"})
		case errors.Is(err, rtc.ErrWebhookUnauthorized):
			c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		case errors.Is(err, rtc.ErrWebhookInvalidPayload):
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid payload"})
		default:
			log.ZWarn(ctx, "rtc livekit webhook handle failed", err, "errorCode", "webhook_internal_error")
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"status": res.Status, "duplicate": res.Duplicate,
		"eventID": res.EventID, "eventType": res.EventType, "outcome": res.Outcome,
	})
}
