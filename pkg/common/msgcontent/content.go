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

// Package msgcontent 定义 AIM 消息体和 contentType 的绑定关系。
//
// 存储层只保存两个东西：contentType 和 content（不透明字节的文本形态），
// 语义完全由 contentType 决定：
//   - 文本类（101 Text）：content 就是 UTF-8 原文，不做 JSON 包装；
//   - @ 消息（106 AtText）：content 是 JSON 对象 {"text":"...","atUserList":["..."]}，
//     text 必须是纯文本，被 @ 的用户列表放在 atUserList；
//   - 媒体与结构化消息（102 Picture / 103 Voice / 104 Video / 105 File /
//     108 Card / 109 Location）：content 是一个 JSON 对象，
//     字段名按本文档固定的 schema；
//   - 自定义消息（110 Custom / 107 Merger / 114 Quote）：content 是 JSON 对象，
//     结构由业务自行约定；
//   - 通话记录（123 VoiceCall / 124 VideoCall）：content 是服务端生成的通话终态快照，
//     只在通话结束后由 AIM Server 写入，客户端不能自行构造发送。
//   - 通知类（1000+）、以及 111/113/121/122 等协议类消息不在本包校验范围内。
//
// 校验放在 SendMsg 入口，避免「文本被塞进图片消息」「纯文字冒充结构化消息」这类
// 脏数据写进库里——一旦入库，历史消息会长期带着错误的类型语义。
package msgcontent

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/aim-im/aim-protocol/constant"
)

// 内容大小上限，与存储层的 text 字段能力保持一致，避免单条消息把库撑爆。
const MaxContentBytes = 1 << 20 // 1 MiB

type kind int

const (
	kindRawText kind = iota // UTF-8 原文
	kindJSON                // JSON 对象
	kindOpaque              // 不校验
)

// contentTypeName 只用于错误信息，方便定位是哪种消息被拒绝。
var contentTypeName = map[int32]string{
	constant.Text:      "text",
	constant.Picture:   "picture",
	constant.Voice:     "voice",
	constant.Video:     "video",
	constant.File:      "file",
	constant.AtText:    "at_text",
	constant.Merger:    "merger",
	constant.Card:      "card",
	constant.Location:  "location",
	constant.Custom:    "custom",
	constant.Quote:     "quote",
	constant.VoiceCall: "voice_call",
	constant.VideoCall: "video_call",
}

// IsCallRecord 判定该内容类型是否为服务端生成的通话记录消息。
// 通话记录只允许 AIM Server 内部链路写入，客户端伪造必须被拒绝。
func IsCallRecord(contentType int32) bool {
	return contentType == constant.VoiceCall || contentType == constant.VideoCall
}

// requiredAny 描述某类消息必须命中的字段（支持 sourcePicture.url 这种路径写法）。
var requiredAny = map[int32][][]string{
	constant.Picture: {
		{"url"}, {"sourcePicture.url"}, {"sourcePicture.sourceUrl"}, {"sourceUrl"},
	},
	constant.Voice: {
		{"url"}, {"sourceUrl"}, {"voiceUrl"}, {"soundPath"},
	},
	constant.Video: {
		{"videoUrl"}, {"url"}, {"sourceUrl"}, {"sourceVideo.url"}, {"sourceVideo.sourceUrl"},
	},
	constant.File: {
		{"url"}, {"fileUrl"}, {"sourceUrl"}, {"filePath"},
	},
	constant.Card: {
		{"userID"}, {"nickname"},
	},
	constant.AtText: {
		{"text"},
	},
	constant.VoiceCall: {
		{"callID"},
	},
	constant.VideoCall: {
		{"callID"},
	},
}

func kindOf(contentType int32) kind {
	switch contentType {
	case constant.Text:
		return kindRawText
	case constant.AtText, constant.Picture, constant.Voice, constant.Video, constant.File,
		constant.Card, constant.Location, constant.Custom, constant.Merger, constant.Quote,
		constant.VoiceCall, constant.VideoCall:
		return kindJSON
	default:
		return kindOpaque
	}
}

func nameOf(contentType int32) string {
	if n, ok := contentTypeName[contentType]; ok {
		return n
	}
	return "contentType " + strconv.Itoa(int(contentType))
}

// Validate 校验 content 是否与 contentType 匹配。返回 nil 表示通过。
// 调用方负责把错误包装成业务错误码（ArgsError）。
func Validate(contentType int32, content []byte) error {
	if len(content) > MaxContentBytes {
		return fmt.Errorf("%s content too large: %d bytes > %d", nameOf(contentType), len(content), MaxContentBytes)
	}
	switch kindOf(contentType) {
	case kindRawText:
		text := string(content)
		if strings.TrimSpace(text) == "" {
			return fmt.Errorf("%s content is empty", nameOf(contentType))
		}
		if !utf8.ValidString(text) {
			return fmt.Errorf("%s content is not valid UTF-8", nameOf(contentType))
		}
		return nil
	case kindJSON:
		obj, err := decodeObject(content)
		if err != nil {
			return fmt.Errorf("%s content must be a JSON object: %w", nameOf(contentType), err)
		}
		if contentType == constant.Custom {
			if err := ValidateCustom(content); err != nil {
				return fmt.Errorf("custom content invalid: %w", err)
			}
			return nil
		}
		if contentType == constant.Merger || contentType == constant.Quote {
			return nil
		}
		if contentType == constant.AtText {
			if _, err := ParseAtText(content); err != nil {
				return fmt.Errorf("at_text content invalid: %w", err)
			}
			return nil
		}
		if contentType == constant.Location {
			// 位置消息必须同时带经纬度，缺一个客户端就无法渲染地图。
			lat, latOK := number(lookup(obj, "latitude"))
			lng, lngOK := number(lookup(obj, "longitude"))
			if !latOK || !lngOK {
				return fmt.Errorf("location content must carry numeric latitude and longitude")
			}
			if lat < -90 || lat > 90 || lng < -180 || lng > 180 {
				return fmt.Errorf("location content out of range: latitude=%v longitude=%v", lat, lng)
			}
			// 坐标系必须显式且可识别；缺省视为 WGS84（Android/iOS 定位原始坐标系）。
			if raw, ok := lookup(obj, "coordinateSystem").(string); ok && raw != "" {
				switch strings.ToUpper(strings.TrimSpace(raw)) {
				case "WGS84", "WGS-84", "GCJ02", "GCJ-02", "BD09", "BD-09":
				default:
					return fmt.Errorf("location coordinateSystem unsupported: %s", raw)
				}
			}
			if acc, ok := number(lookup(obj, "horizontalAccuracy")); ok && acc < 0 {
				return fmt.Errorf("location horizontalAccuracy must be non-negative: %v", acc)
			}
			if lt, ok := lookup(obj, "locationType").(string); ok && lt != "" && lt != "static" && lt != "live" {
				return fmt.Errorf("location locationType unsupported: %s", lt)
			}
			return nil
		}
		if IsCallRecord(contentType) {
			// 通话记录没有"等价字段"，callID/callType/status 必须同时存在：
			// 少了任何一个，客户端都无法判断这是哪通电话、是语音还是视频、最终是什么结果。
			for _, field := range []string{"callID", "callType", "status"} {
				if isEmpty(lookup(obj, field)) {
					return fmt.Errorf("%s content requires %s", nameOf(contentType), field)
				}
			}
			return nil
		}
		for _, group := range requiredAny[contentType] {
			for _, path := range group {
				if !isEmpty(lookup(obj, path)) {
					return nil
				}
			}
		}
		return fmt.Errorf("%s content requires at least one of %s", nameOf(contentType), joinPaths(requiredAny[contentType]))
	default:
		return nil
	}
}

func decodeObject(content []byte) (map[string]any, error) {
	trimmed := strings.TrimSpace(string(content))
	if trimmed == "" {
		return nil, fmt.Errorf("empty content")
	}
	if !strings.HasPrefix(trimmed, "{") {
		return nil, fmt.Errorf("content does not start with '{'")
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return nil, err
	}
	if obj == nil {
		return nil, fmt.Errorf("content decoded to null")
	}
	return obj, nil
}

// lookup 支持 a.b 形式的字段路径。
func lookup(obj map[string]any, path string) any {
	var current any = obj
	for _, segment := range strings.Split(path, ".") {
		m, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current, ok = m[segment]
		if !ok {
			return nil
		}
	}
	return current
}

// number 接受 JSON 数字，也兼容字符串形式的数值（部分客户端会把经纬度写成字符串）。
func number(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func isEmpty(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(v) == ""
	case float64:
		return false
	case bool:
		return false
	case map[string]any:
		return len(v) == 0
	case []any:
		return len(v) == 0
	default:
		return false
	}
}

func joinPaths(groups [][]string) string {
	flat := make([]string, 0, len(groups))
	for _, group := range groups {
		flat = append(flat, group[0])
	}
	return strings.Join(flat, " / ")
}
