package msg

import (
	"errors"

	"aim/aim-server/pkg/common/msgcontent"
	"aim/aim-server/pkg/common/servererrs"
	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-protocol/sdkws"
)

// verifyGroupAtTextMessage 校验群聊 AtText 结构、被 @ 成员、@所有人 权限，
// 并用服务端解析结果覆盖客户端传入的 AtUserIDList。
func verifyGroupAtTextMessage(data *sdkws.MsgData, roleLevel int32, memberIDs map[string]struct{}) error {
	if data.ContentType != constant.AtText {
		return nil
	}
	payload, err := msgcontent.ParseAtText(data.Content)
	if err != nil {
		return servererrs.ErrArgs.WrapMsg(err.Error())
	}
	allowAll := roleLevel == constant.GroupOwner || roleLevel == constant.GroupAdmin
	targets, err := payload.ValidateTargets(memberIDs, allowAll)
	if err != nil {
		if errors.Is(err, msgcontent.ErrAtAllPermission) {
			return servererrs.ErrNoPermission.WrapMsg(err.Error())
		}
		return servererrs.ErrArgs.WrapMsg(err.Error())
	}
	data.AtUserIDList = targets
	return nil
}
