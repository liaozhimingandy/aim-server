package msgcontent

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf16"

	"github.com/aim-im/aim-protocol/constant"
)

const (
	MentionTypeUser = "user"
	MentionTypeAll  = "all"
	MentionAllName  = "所有人"
	MaxMentionCount = 10
)

// ErrAtAllPermission 表示 @所有人 需要群主或管理员权限。
var ErrAtAllPermission = errors.New("only group owner or admin can mention all")

// AtMention 是 AtText content.mentions 中的一段结构化 @。
// Start/Length 单位是 UTF-16 code unit，跨 Android/iOS/Web 一致。
type AtMention struct {
	Type        string `json:"type"`
	UserID      string `json:"userID,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
	Start       int32  `json:"start"`
	Length      int32  `json:"length"`
	Order       int32  `json:"order"`
}

type AtUserInfo struct {
	AtUserID      string `json:"atUserID,omitempty"`
	GroupNickname string `json:"groupNickname,omitempty"`
}

// AtTextPayload 是服务端解析后的 AtText 消息体。
type AtTextPayload struct {
	Text        string
	AtUserList  []string
	AtUsersInfo []AtUserInfo
	Mentions    []*AtMention
	HasMentions bool
}

// ParseAtText 解析并校验 AtText content。存在 mentions 时执行严格结构校验，
// 并与 atUserList/atUsersInfo 交叉校验；不存在 mentions 时保留历史消息兼容。
func ParseAtText(content []byte) (*AtTextPayload, error) {
	trimmed := strings.TrimSpace(string(content))
	if !strings.HasPrefix(trimmed, "{") {
		return nil, fmt.Errorf("at_text content must be a JSON object")
	}
	var raw struct {
		Text        string          `json:"text"`
		AtUserList  []string        `json:"atUserList"`
		AtUsersInfo []AtUserInfo    `json:"atUsersInfo"`
		Mentions    json.RawMessage `json:"mentions"`
	}
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		return nil, err
	}
	if strings.TrimSpace(raw.Text) == "" {
		return nil, fmt.Errorf("at_text content requires text")
	}
	payload := &AtTextPayload{Text: raw.Text}
	hasMentionsField := len(raw.Mentions) > 0 && strings.TrimSpace(string(raw.Mentions)) != "null"
	if hasMentionsField {
		var mentions []*AtMention
		if err := json.Unmarshal(raw.Mentions, &mentions); err != nil {
			return nil, fmt.Errorf("mentions is invalid: %w", err)
		}
		if len(mentions) == 0 {
			return nil, fmt.Errorf("mentions must not be empty")
		}
		if err := validateMentions(raw.Text, mentions); err != nil {
			return nil, err
		}
		derivedList, derivedInfo := deriveAtFields(mentions)
		if !sameStrings(raw.AtUserList, derivedList) {
			return nil, fmt.Errorf("atUserList does not match mentions")
		}
		if len(raw.AtUsersInfo) > 0 {
			if len(raw.AtUsersInfo) != len(derivedInfo) {
				return nil, fmt.Errorf("atUsersInfo does not match mentions")
			}
			for i := range derivedInfo {
				if raw.AtUsersInfo[i].AtUserID != derivedInfo[i].AtUserID ||
					raw.AtUsersInfo[i].GroupNickname != derivedInfo[i].GroupNickname {
					return nil, fmt.Errorf("atUsersInfo[%d] does not match mentions", i)
				}
			}
		}
		payload.Mentions = mentions
		payload.HasMentions = true
		payload.AtUserList = derivedList
		payload.AtUsersInfo = derivedInfo
		return payload, nil
	}

	if len(raw.AtUserList) > MaxMentionCount {
		return nil, fmt.Errorf("atUserList exceeds limit of %d", MaxMentionCount)
	}
	seen := make(map[string]struct{}, len(raw.AtUserList))
	for i, u := range raw.AtUserList {
		u = strings.TrimSpace(u)
		if u == "" {
			return nil, fmt.Errorf("atUserList[%d] is empty", i)
		}
		if _, ok := seen[u]; ok {
			return nil, fmt.Errorf("atUserList[%d] duplicates %s", i, u)
		}
		seen[u] = struct{}{}
		raw.AtUserList[i] = u
	}
	payload.AtUserList = raw.AtUserList
	payload.AtUsersInfo = raw.AtUsersInfo
	return payload, nil
}

// ValidateTargets 校验被 @ 用户属于当前群，并校验 @所有人 权限。
// 返回可直接写入 MsgData.AtUserIDList 的目标列表（不信任客户端传入值）。
func (p *AtTextPayload) ValidateTargets(memberIDs map[string]struct{}, allowAll bool) ([]string, error) {
	targets := make([]string, 0, len(p.AtUserList))
	for _, u := range p.AtUserList {
		if u == constant.AtAllString {
			if !allowAll {
				return nil, ErrAtAllPermission
			}
			targets = append(targets, u)
			continue
		}
		if _, ok := memberIDs[u]; !ok {
			return nil, fmt.Errorf("mention user %s is not a group member", u)
		}
		targets = append(targets, u)
	}
	return targets, nil
}

func validateMentions(text string, mentions []*AtMention) error {
	if len(mentions) > MaxMentionCount {
		return fmt.Errorf("mentions exceeds limit of %d", MaxMentionCount)
	}
	units := utf16.Encode([]rune(text))
	seenUsers := make(map[string]struct{}, len(mentions))
	sawAll := false
	prevEnd := int32(-1)
	for i, m := range mentions {
		if m == nil {
			return fmt.Errorf("mentions[%d] is nil", i)
		}
		if m.Order != int32(i) {
			return fmt.Errorf("mentions[%d].order must be %d", i, i)
		}
		if m.Start < 0 || m.Length <= 0 {
			return fmt.Errorf("mentions[%d] has invalid range", i)
		}
		start := int(m.Start)
		end := start + int(m.Length)
		if end > len(units) {
			return fmt.Errorf("mentions[%d] range exceeds text length", i)
		}
		if isUTF16LowSurrogate(units[start]) || (end < len(units) && isUTF16LowSurrogate(units[end])) {
			return fmt.Errorf("mentions[%d] splits a surrogate pair", i)
		}
		if m.Start < prevEnd {
			return fmt.Errorf("mentions[%d] overlaps or is out of order", i)
		}
		prevEnd = int32(end)
		segment := string(utf16.Decode(units[start:end]))
		switch m.Type {
		case MentionTypeAll:
			if sawAll {
				return fmt.Errorf("mention all is duplicated")
			}
			sawAll = true
			if m.UserID != "" && m.UserID != constant.AtAllString {
				return fmt.Errorf("mentions[%d] @all must not carry a userID", i)
			}
			if m.DisplayName == "" {
				m.DisplayName = MentionAllName
			}
			if m.DisplayName != MentionAllName {
				return fmt.Errorf("mentions[%d] @all displayName must be %q", i, MentionAllName)
			}
			if segment != "@"+m.DisplayName {
				return fmt.Errorf("mentions[%d] segment does not match displayName", i)
			}
		case MentionTypeUser:
			userID := strings.TrimSpace(m.UserID)
			if userID == "" {
				return fmt.Errorf("mentions[%d] userID is required", i)
			}
			if userID == constant.AtAllString {
				return fmt.Errorf("mentions[%d] user mention must not use AtAllTag", i)
			}
			if _, ok := seenUsers[userID]; ok {
				return fmt.Errorf("mentions[%d] duplicates user %s", i, userID)
			}
			seenUsers[userID] = struct{}{}
			m.UserID = userID
			if strings.TrimSpace(m.DisplayName) == "" {
				return fmt.Errorf("mentions[%d] displayName is required", i)
			}
			if segment != "@"+m.DisplayName {
				return fmt.Errorf("mentions[%d] segment does not match displayName", i)
			}
		default:
			return fmt.Errorf("mentions[%d] has unsupported type %q", i, m.Type)
		}
	}
	return nil
}

func deriveAtFields(mentions []*AtMention) ([]string, []AtUserInfo) {
	list := make([]string, 0, len(mentions))
	info := make([]AtUserInfo, 0, len(mentions))
	for _, m := range mentions {
		if m.Type == MentionTypeAll {
			list = append(list, constant.AtAllString)
			info = append(info, AtUserInfo{AtUserID: constant.AtAllString, GroupNickname: MentionAllName})
			continue
		}
		list = append(list, m.UserID)
		info = append(info, AtUserInfo{AtUserID: m.UserID, GroupNickname: m.DisplayName})
	}
	return list, info
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func isUTF16LowSurrogate(u uint16) bool { return u >= 0xDC00 && u <= 0xDFFF }
