package rtc

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// 群权限常量沿用 AIM 现有群体系（aim-protocol constant + group_members.role_level）：
// 不新建群角色表，不复制群成员数据，只读 AIM 现有的 groups / group_members。
const (
	groupStatusDismissed = 2 // constant.GroupStatusDismissed
	groupStatusMuted     = 3 // constant.GroupStatusMuted

	groupRoleOwner    = 100 // constant.GroupOwner
	groupRoleAdmin    = 60  // constant.GroupAdmin
	groupRoleOrdinary = 20  // constant.GroupOrdinaryUsers
)

var errGroupNotFound = errors.New("group not found")

// rowsQuerier 抽象 pgxpool.Pool 与 pgx.Tx 的 Query，让同一套扫描逻辑既能读连接池也能读事务。
type rowsQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// GroupInfo 是群组主记录的只读视图（复用现有 groups 表）。
type GroupInfo struct {
	GroupID   string
	Status    int32
	GroupType int32
	OwnerID   string
}

// IsDismissed 判断群是否已解散。
func (g *GroupInfo) IsDismissed() bool { return g != nil && g.Status == groupStatusDismissed }

// GroupMemberInfo 是群成员权限的只读视图（复用现有 group_members 表）。
type GroupMemberInfo struct {
	UserID    string
	RoleLevel int32
	Muted     bool // mute_end_time > now()，由数据库直接比较，避免时区转换误差
}

// IsOwnerOrAdmin 判断成员是否为群主或管理员。
func (m *GroupMemberInfo) IsOwnerOrAdmin() bool {
	return m != nil && (m.RoleLevel == groupRoleOwner || m.RoleLevel == groupRoleAdmin)
}

func getGroupInfoFrom(ctx context.Context, q rowQuerier, groupID string) (*GroupInfo, error) {
	var g GroupInfo
	err := q.QueryRow(ctx, `
		SELECT group_id, status, group_type, creator_user_id
		  FROM im_group WHERE group_id = $1`, groupID).Scan(&g.GroupID, &g.Status, &g.GroupType, &g.OwnerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errGroupNotFound
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

// getGroupMemberInfoFrom 返回成员信息；不是群成员时返回 (nil, nil)。
func getGroupMemberInfoFrom(ctx context.Context, q rowQuerier, groupID, userID string) (*GroupMemberInfo, error) {
	var m GroupMemberInfo
	err := q.QueryRow(ctx, `
		SELECT user_id, role_level, (mute_end_time IS NOT NULL AND mute_end_time > now())
		  FROM group_member WHERE group_id = $1 AND user_id = $2`, groupID, userID).Scan(&m.UserID, &m.RoleLevel, &m.Muted)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func listGroupMemberIDsFrom(ctx context.Context, q rowsQuerier, groupID string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT user_id FROM group_member WHERE group_id = $1 ORDER BY user_id`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// groupMemberIDs 读取群成员列表；失败返回 nil（事件投递是尽力而为，不影响主流程）。
func (s *Service) groupMemberIDs(ctx context.Context, groupID string) []string {
	if s.db == nil {
		return nil
	}
	ids, err := listGroupMemberIDsFrom(ctx, s.db.Pool, groupID)
	if err != nil {
		return nil
	}
	return ids
}
