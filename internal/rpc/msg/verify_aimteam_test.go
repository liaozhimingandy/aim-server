package msg

import (
	"testing"

	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-protocol/sdkws"
)

// 官方系统账号的放行规则必须是「团队 user_id + 服务端代发」同时成立：
// 只要客户端能构造 MsgFrom 以外的字段（SendID 可伪造），就不能被当成官方账号。
func TestIsAimTeamServerMsg(t *testing.T) {
	const team = "u_aim_team"
	cases := []struct {
		name   string
		teamID string
		msg    *sdkws.MsgData
		want   bool
	}{
		{"服务端代发的团队消息", team, &sdkws.MsgData{SendID: team, MsgFrom: constant.SysMsgType}, true},
		{"客户端伪造 SendID", team, &sdkws.MsgData{SendID: team, MsgFrom: constant.UserMsgType}, false},
		{"普通用户消息", team, &sdkws.MsgData{SendID: "u_other", MsgFrom: constant.SysMsgType}, false},
		{"功能关闭（空配置）", "", &sdkws.MsgData{SendID: team, MsgFrom: constant.SysMsgType}, false},
		{"配置带空格", " " + team + " ", &sdkws.MsgData{SendID: team, MsgFrom: constant.SysMsgType}, true},
	}
	for _, c := range cases {
		if got := isAimTeamServerMsg(c.teamID, c.msg); got != c.want {
			t.Fatalf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}