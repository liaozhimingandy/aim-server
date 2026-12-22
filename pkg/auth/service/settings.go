package service

import (
	"context"
	"encoding/json"
	"errors"

	"aim/aim-server/pkg/common/storage/model"
)

// ErrInvalidSettings 表示客户端提交的同步配置不是合法的 JSON 对象或超出大小限制。
var ErrInvalidSettings = errors.New("auth: invalid user settings")

// MaxUserSettingsBytes 限制 im_user.ex.settings 的大小，避免把扩展字段当对象存储滥用。
const MaxUserSettingsBytes = 16 << 10

// GetUserSettings 读取当前用户的多端同步配置（保存在 im_user.ex.settings）。
func (s *Service) GetUserSettings(ctx context.Context, userID string) (*model.UserSettings, error) {
	doc, err := s.store.TakeUserSettings(ctx, userID)
	if err != nil {
		if errors.Is(err, model.ErrNotFound) {
			// 用户尚未写过 ex：返回空配置，客户端据此决定是否上传本机设置。
			return &model.UserSettings{Version: 1, Values: map[string]any{}}, nil
		}
		return nil, err
	}
	if doc == nil {
		return &model.UserSettings{Version: 1, Values: map[string]any{}}, nil
	}
	return doc, nil
}

// SaveUserSettings 保存当前用户的多端同步配置；updated_at 由服务端统一生成，
// 客户端登录后比较该时间与本机修改时间决定拉取还是上传。
func (s *Service) SaveUserSettings(ctx context.Context, userID string, values map[string]any) (*model.UserSettings, error) {
	if values == nil {
		values = map[string]any{}
	}
	raw, err := json.Marshal(values)
	if err != nil {
		return nil, ErrInvalidSettings
	}
	if len(raw) > MaxUserSettingsBytes {
		return nil, ErrInvalidSettings
	}
	// 再解一次确认是纯 JSON 对象，拒绝把数组/字符串混进 values。
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, ErrInvalidSettings
	}
	return s.store.SaveUserSettings(ctx, userID, obj, s.now().UnixMilli())
}
