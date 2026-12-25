package tools

import (
	"fmt"
	"github.com/aim-im/aim-protocol/third"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/mcontext"
	"os"
	"time"

	"aim/aim-server/pkg/common/config"
)

// emptyGroupMarker 用于把「历史上未携带分组」的对象纳入清理范围。
// im_object.group_name 是 not null default ''，早期客户端的通用上传接口（头像、
// 旧版图片/语音）没有传 cause，分组即空串；只查 msg-* 分组会永久漏掉这些对象。
const emptyGroupMarker = ""

// cleanupPass 描述一轮清理：哪些分组、保留多少天。
type cleanupPass struct {
	name string
	days int
	// groups 交给 DeleteOutdatedData 的分组列表。
	groups []string
}

// cleanupPasses 根据配置拆出两轮清理：
//  1. 聊天媒体（图片/文件/语音/视频/视频封面），保留 fileExpireTime 天，且把空分组一起纳入；
//  2. SDK 日志，单独保留 sdklogExpireTime 天，不纳入空分组。
//
// 任意一轮天数为 0 或分组为空即跳过，允许只开其中一轮。
func cleanupPasses(cfg config.CronTask) []cleanupPass {
	chatGroups := make([]string, 0, len(cfg.DeleteObjectType)+1)
	if len(cfg.DeleteObjectType) > 0 {
		chatGroups = append(chatGroups, cfg.DeleteObjectType...)
		hasEmpty := false
		for _, g := range chatGroups {
			if g == emptyGroupMarker {
				hasEmpty = true
				break
			}
		}
		if !hasEmpty {
			chatGroups = append(chatGroups, emptyGroupMarker)
		}
	}
	candidates := []cleanupPass{
		{name: "chat-media", days: cfg.FileExpireTime, groups: chatGroups},
		{name: "sdklog", days: cfg.SdklogExpireTime, groups: cfg.SdklogObjectType},
	}
	passes := make([]cleanupPass, 0, len(candidates))
	for _, p := range candidates {
		if p.days <= 0 || len(p.groups) == 0 {
			continue
		}
		passes = append(passes, p)
	}
	return passes
}

func (c *cronServer) clearS3() {
	for _, pass := range cleanupPasses(c.config.CronTask) {
		c.clearS3Pass(pass)
	}
}

func (c *cronServer) clearS3Pass(pass cleanupPass) {
	start := time.Now()
	deleteTime := start.Add(-time.Hour * 24 * time.Duration(pass.days))
	operationID := fmt.Sprintf("cron_s3_%s_%d_%d", pass.name, os.Getpid(), deleteTime.UnixMilli())
	ctx := mcontext.SetOperationID(c.ctx, operationID)
	log.ZDebug(ctx, "deleteoutDatedData", "pass", pass.name, "groups", pass.groups, "deletetime", deleteTime, "timestamp", deleteTime.UnixMilli())
	const (
		deleteCount = 10000
		deleteLimit = 100
	)

	var count int
	for i := 1; i <= deleteCount; i++ {
		resp, err := c.thirdClient.DeleteOutdatedData(ctx, &third.DeleteOutdatedDataReq{ExpireTime: deleteTime.UnixMilli(), ObjectGroup: pass.groups, Limit: deleteLimit})
		if err != nil {
			log.ZError(ctx, "cron deleteoutDatedData failed", err, "pass", pass.name)
			return
		}
		count += int(resp.Count)
		if resp.Count < deleteLimit {
			break
		}
	}
	log.ZDebug(ctx, "cron deleteoutDatedData success", "pass", pass.name, "deltime", deleteTime, "cont", time.Since(start), "count", count)
}

//	var req *third.DeleteOutdatedDataReq
//	count1, err := ExtractField(ctx, c.thirdClient.DeleteOutdatedData, req, (*third.DeleteOutdatedDataResp).GetCount)
//
//	c.thirdClient.DeleteOutdatedData(ctx, &third.DeleteOutdatedDataReq{})
//	msggateway.GetUsersOnlineStatusCaller.Invoke(ctx, &msggateway.GetUsersOnlineStatusReq{})
//
//	var cli ThirdClient
//
//	c111, err := cli.DeleteOutdatedData(ctx, 100)
//
//	cli.ThirdClient.DeleteOutdatedData(ctx, &third.DeleteOutdatedDataReq{})
//
//	cli.AuthSign(ctx, &third.AuthSignReq{})
//
//	cli.SetAppBadge()
//
//}
//
//func extractField[A, B, C any](ctx context.Context, fn func(ctx context.Context, req *A, opts ...grpc.CallOption) (*B, error), req *A, get func(*B) C) (C, error) {
//	resp, err := fn(ctx, req)
//	if err != nil {
//		var c C
//		return c, err
//	}
//	return get(resp), nil
//}
//
//func ignore(_ any, err error) error {
//	return err
//}
//
//type ThirdClient struct {
//	third.ThirdClient
//}
//
//func (c *ThirdClient) DeleteOutdatedData(ctx context.Context, expireTime int64) (int32, error) {
//	return extractField(ctx, c.ThirdClient.DeleteOutdatedData, &third.DeleteOutdatedDataReq{ExpireTime: expireTime}, (*third.DeleteOutdatedDataResp).GetCount)
//}
//
//func (c *ThirdClient) DeleteOutdatedData1(ctx context.Context, expireTime int64) error {
//	return ignore(c.ThirdClient.DeleteOutdatedData(ctx, &third.DeleteOutdatedDataReq{ExpireTime: expireTime}))
//}
