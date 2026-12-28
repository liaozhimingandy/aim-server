package pg

import (
	"context"
	"fmt"
	"time"

	"aim/aim-server/pkg/common/storage/database"
	"aim/aim-server/pkg/common/storage/model"
	"github.com/aim-im/aim-tools/db/pagination"
	"github.com/aim-im/aim-tools/errs"
	"github.com/jackc/pgx/v5"
)

type ConversationStore struct {
	db      *DB
	version database.VersionLog
}

func NewConversation(db *DB) database.Conversation {
	return &ConversationStore{db: db, version: NewVersionLog(db, "conv")}
}

const conversationSelectSQL = `select owner_user_id, conversation_id, conversation_type, user_id, group_id, recv_msg_opt,
 is_pinned, is_private_chat, burn_duration, group_at_type, attached_info, ex, max_seq, min_seq, create_time,
 is_msg_destruct, msg_destruct_time, latest_msg_destruct_time from im_conversation`

func scanConversations(rs pgx.Rows) ([]*model.Conversation, error) {
	var out []*model.Conversation
	for rs.Next() {
		v := &model.Conversation{}
		var latest *time.Time
		if err := rs.Scan(&v.OwnerUserID, &v.ConversationID, &v.ConversationType, &v.UserID, &v.GroupID, &v.RecvMsgOpt,
			&v.IsPinned, &v.IsPrivateChat, &v.BurnDuration, &v.GroupAtType, &v.AttachedInfo, &v.Ex, &v.MaxSeq, &v.MinSeq,
			&v.CreateTime, &v.IsMsgDestruct, &v.MsgDestructTime, &latest); err != nil {
			return nil, errs.Wrap(err)
		}
		if latest != nil {
			v.LatestMsgDestructTime = *latest
		}
		out = append(out, v)
	}
	return out, errs.Wrap(rs.Err())
}

func (c *ConversationStore) Create(ctx context.Context, conversations []*model.Conversation) error {
	for _, v := range conversations {
		ct := v.CreateTime
		if ct.IsZero() {
			ct = time.Now()
		}
		var latest any
		if !v.LatestMsgDestructTime.IsZero() {
			latest = v.LatestMsgDestructTime
		}
		if _, err := c.db.conn(ctx).Exec(ctx,
			`insert into im_conversation(owner_user_id, conversation_id, conversation_type, user_id, group_id, recv_msg_opt,
			 is_pinned, is_private_chat, burn_duration, group_at_type, attached_info, ex, max_seq, min_seq, create_time,
			 is_msg_destruct, msg_destruct_time, latest_msg_destruct_time)
			 values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
			 on conflict (owner_user_id, conversation_id) do nothing`,
			v.OwnerUserID, v.ConversationID, v.ConversationType, v.UserID, v.GroupID, v.RecvMsgOpt,
			v.IsPinned, v.IsPrivateChat, v.BurnDuration, v.GroupAtType, v.AttachedInfo, v.Ex, v.MaxSeq, v.MinSeq, ct,
			v.IsMsgDestruct, v.MsgDestructTime, latest); err != nil {
			return errs.Wrap(err)
		}
	}
	byUser := make(map[string][]string)
	for _, v := range conversations {
		byUser[v.OwnerUserID] = append(byUser[v.OwnerUserID], v.ConversationID)
	}
	for userID, ids := range byUser {
		if err := c.version.IncrVersion(ctx, userID, ids, model.VersionStateInsert); err != nil {
			return err
		}
	}
	return nil
}

var conversationColumns = map[string]bool{
	"recv_msg_opt": true, "is_pinned": true, "is_private_chat": true, "burn_duration": true, "group_at_type": true,
	"attached_info": true, "ex": true, "max_seq": true, "min_seq": true, "is_msg_destruct": true,
	"msg_destruct_time": true, "latest_msg_destruct_time": true, "user_id": true, "group_id": true, "conversation_type": true,
}

func (c *ConversationStore) UpdateByMap(ctx context.Context, userIDs []string, conversationID string, args map[string]any) (int64, error) {
	if len(args) == 0 || len(userIDs) == 0 {
		return 0, nil
	}
	sets, vals, err := buildSet(args, conversationColumns)
	if err != nil {
		return 0, err
	}
	vals = append(vals, userIDs, conversationID)
	tag, err := c.db.conn(ctx).Exec(ctx, fmt.Sprintf("update im_conversation set %s, update_time=now() where owner_user_id = any($%d) and conversation_id=$%d",
		joinSets(sets), len(vals)-1, len(vals)), vals...)
	if err != nil {
		return 0, errs.Wrap(err)
	}
	for _, userID := range userIDs {
		if err := c.version.IncrVersion(ctx, userID, []string{conversationID}, model.VersionStateUpdate); err != nil {
			return tag.RowsAffected(), err
		}
	}
	return tag.RowsAffected(), nil
}

func (c *ConversationStore) Update(ctx context.Context, conversation *model.Conversation) error {
	_, err := c.db.conn(ctx).Exec(ctx,
		`insert into im_conversation(owner_user_id, conversation_id, conversation_type, user_id, group_id, recv_msg_opt,
		 is_pinned, is_private_chat, burn_duration, group_at_type, attached_info, ex, max_seq, min_seq, create_time,
		 is_msg_destruct, msg_destruct_time, latest_msg_destruct_time)
		 values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
		 on conflict (owner_user_id, conversation_id) do update set
		 conversation_type=excluded.conversation_type, user_id=excluded.user_id, group_id=excluded.group_id,
		 recv_msg_opt=excluded.recv_msg_opt, is_pinned=excluded.is_pinned, is_private_chat=excluded.is_private_chat,
		 burn_duration=excluded.burn_duration, group_at_type=excluded.group_at_type, attached_info=excluded.attached_info,
		 ex=excluded.ex, max_seq=excluded.max_seq, min_seq=excluded.min_seq, is_msg_destruct=excluded.is_msg_destruct,
		 msg_destruct_time=excluded.msg_destruct_time, latest_msg_destruct_time=excluded.latest_msg_destruct_time,
		 update_time=now()`,
		conversation.OwnerUserID, conversation.ConversationID, conversation.ConversationType, conversation.UserID,
		conversation.GroupID, conversation.RecvMsgOpt, conversation.IsPinned, conversation.IsPrivateChat,
		conversation.BurnDuration, conversation.GroupAtType, conversation.AttachedInfo, conversation.Ex,
		conversation.MaxSeq, conversation.MinSeq, conversation.CreateTime, conversation.IsMsgDestruct,
		conversation.MsgDestructTime, nullableTime(conversation.LatestMsgDestructTime))
	if err != nil {
		return errs.Wrap(err)
	}
	return c.version.IncrVersion(ctx, conversation.OwnerUserID, []string{conversation.ConversationID}, model.VersionStateUpdate)
}

func nullableTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

func (c *ConversationStore) Find(ctx context.Context, ownerUserID string, conversationIDs []string) ([]*model.Conversation, error) {
	if len(conversationIDs) == 0 {
		return nil, nil
	}
	rs, err := c.db.conn(ctx).Query(ctx, conversationSelectSQL+` where owner_user_id=$1 and conversation_id = any($2)`, ownerUserID, conversationIDs)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanConversations(rs)
}

func (c *ConversationStore) FindUserID(ctx context.Context, userIDs []string, conversationIDs []string) ([]string, error) {
	if len(userIDs) == 0 || len(conversationIDs) == 0 {
		return nil, nil
	}
	rs, err := c.db.conn(ctx).Query(ctx,
		`select distinct owner_user_id from im_conversation where owner_user_id = any($1) and conversation_id = any($2)`,
		userIDs, conversationIDs)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanStrings(rs)
}

func (c *ConversationStore) FindUserIDAllConversationID(ctx context.Context, userID string) ([]string, error) {
	rs, err := c.db.conn(ctx).Query(ctx, `select conversation_id from im_conversation where owner_user_id=$1 order by update_time desc`, userID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanStrings(rs)
}

func (c *ConversationStore) FindUserIDAllNotNotifyConversationID(ctx context.Context, userID string) ([]string, error) {
	rs, err := c.db.conn(ctx).Query(ctx, `select conversation_id from im_conversation where owner_user_id=$1 and recv_msg_opt<>0`, userID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanStrings(rs)
}

func (c *ConversationStore) FindUserIDAllPinnedConversationID(ctx context.Context, userID string) ([]string, error) {
	rs, err := c.db.conn(ctx).Query(ctx, `select conversation_id from im_conversation where owner_user_id=$1 and is_pinned`, userID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanStrings(rs)
}

func (c *ConversationStore) Take(ctx context.Context, userID, conversationID string) (*model.Conversation, error) {
	rs, err := c.db.conn(ctx).Query(ctx, conversationSelectSQL+` where owner_user_id=$1 and conversation_id=$2`, userID, conversationID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	list, err := scanConversations(rs)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, errs.Wrap(database.ErrRecordNotFound)
	}
	return list[0], nil
}

func (c *ConversationStore) FindConversationID(ctx context.Context, userID string, conversationIDs []string) ([]string, error) {
	if len(conversationIDs) == 0 {
		return nil, nil
	}
	rs, err := c.db.conn(ctx).Query(ctx,
		`select conversation_id from im_conversation where owner_user_id=$1 and conversation_id = any($2)`, userID, conversationIDs)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanStrings(rs)
}

func (c *ConversationStore) FindUserIDAllConversations(ctx context.Context, userID string) ([]*model.Conversation, error) {
	rs, err := c.db.conn(ctx).Query(ctx, conversationSelectSQL+` where owner_user_id=$1`, userID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanConversations(rs)
}

func (c *ConversationStore) FindRecvMsgUserIDs(ctx context.Context, conversationID string, recvOpts []int) ([]string, error) {
	rs, err := c.db.conn(ctx).Query(ctx,
		`select owner_user_id from im_conversation where conversation_id=$1 and recv_msg_opt = any($2)`,
		conversationID, recvOpts)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanStrings(rs)
}

func (c *ConversationStore) GetUserRecvMsgOpt(ctx context.Context, ownerUserID, conversationID string) (int, error) {
	var opt int
	err := c.db.conn(ctx).QueryRow(ctx, `select recv_msg_opt from im_conversation where owner_user_id=$1 and conversation_id=$2`,
		ownerUserID, conversationID).Scan(&opt)
	if err == pgx.ErrNoRows {
		return 0, errs.Wrap(database.ErrRecordNotFound)
	}
	return opt, errs.Wrap(err)
}

func (c *ConversationStore) GetAllConversationIDs(ctx context.Context) ([]string, error) {
	rs, err := c.db.conn(ctx).Query(ctx, `select distinct conversation_id from im_conversation`)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanStrings(rs)
}

func (c *ConversationStore) GetAllConversationIDsNumber(ctx context.Context) (int64, error) {
	var total int64
	err := c.db.conn(ctx).QueryRow(ctx, `select count(distinct conversation_id) from im_conversation`).Scan(&total)
	return total, errs.Wrap(err)
}

func (c *ConversationStore) PageConversationIDs(ctx context.Context, p pagination.Pagination) ([]string, error) {
	rs, err := c.db.conn(ctx).Query(ctx, `select distinct conversation_id from im_conversation order by conversation_id limit $1 offset $2`,
		p.GetShowNumber(), (p.GetPageNumber()-1)*p.GetShowNumber())
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanStrings(rs)
}

func (c *ConversationStore) GetConversationsByConversationID(ctx context.Context, conversationIDs []string) ([]*model.Conversation, error) {
	if len(conversationIDs) == 0 {
		return nil, nil
	}
	rs, err := c.db.conn(ctx).Query(ctx, conversationSelectSQL+` where conversation_id = any($1)`, conversationIDs)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanConversations(rs)
}

func (c *ConversationStore) GetConversationIDsNeedDestruct(ctx context.Context) ([]*model.Conversation, error) {
	rs, err := c.db.conn(ctx).Query(ctx, conversationSelectSQL+`
		 where is_msg_destruct and msg_destruct_time > 0
		   and latest_msg_destruct_time is not null
		   and latest_msg_destruct_time < now() - make_interval(secs => msg_destruct_time)`)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanConversations(rs)
}

func (c *ConversationStore) GetConversationNotReceiveMessageUserIDs(ctx context.Context, conversationID string) ([]string, error) {
	rs, err := c.db.conn(ctx).Query(ctx,
		`select owner_user_id from im_conversation where conversation_id=$1 and recv_msg_opt<>0`, conversationID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanStrings(rs)
}

func (c *ConversationStore) FindConversationUserVersion(ctx context.Context, userID string, version uint, limit int) (*model.VersionLog, error) {
	return c.version.FindChangeLog(ctx, userID, version, limit)
}

func (c *ConversationStore) FindRandConversation(ctx context.Context, ts int64, limit int) ([]*model.Conversation, error) {
	rs, err := c.db.conn(ctx).Query(ctx, conversationSelectSQL+
		` where create_time < to_timestamp($1::double precision / 1000) order by random() limit $2`, ts, limit)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	return scanConversations(rs)
}
