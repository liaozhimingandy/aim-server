package pg

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aim-im/aim-protocol/constant"
	"github.com/aim-im/aim-protocol/msg"
	"github.com/aim-im/aim-protocol/sdkws"
	"aim/aim-server/pkg/common/storage/database"
	"aim/aim-server/pkg/common/storage/model"
	"github.com/aim-im/aim-tools/errs"
	"github.com/jackc/pgx/v5"
)

const msgChunk = 100

const revokeIDPrefix = "revoke:"

// MsgStore 是 database.Msg 的 PostgreSQL 实现。
// 物理模型为 (conversation_id, seq) 行；docID 仍沿用 “会话:块号” 以保持上层契约。
type MsgStore struct {
	db *DB
}

func NewMsg(db *DB) database.Msg {
	return &MsgStore{db: db}
}

func parseDocID(docID string) (string, int64, error) {
	i := strings.LastIndex(docID, ":")
	if i <= 0 {
		return "", 0, errs.ErrArgs.WrapMsg("invalid docID", "docID", docID)
	}
	chunk, err := strconv.ParseInt(docID[i+1:], 10, 64)
	if err != nil {
		return "", 0, errs.ErrArgs.WrapMsg("invalid docID chunk", "docID", docID)
	}
	return docID[:i], chunk, nil
}

func seqOfIndex(chunk, index int64) int64 { return chunk*msgChunk + index + 1 }

const msgColumns = `server_msg_id, conversation_id, seq, client_msg_id, sender_id, recv_id, group_id, session_type,
 msg_from, content_type, content, sender_platform_id, sender_nickname, sender_face_url, status, is_read,
 options, offline_push, at_user_id_list, attached_info, ex, send_time, create_time, revoke, del_list`

type msgRow struct {
	ServerMsgID      string
	ConversationID   string
	Seq              int64
	ClientMsgID      string
	SenderID         string
	RecvID           string
	GroupID          string
	SessionType      int32
	MsgFrom          int32
	ContentType      int32
	Content          string
	SenderPlatformID int32
	SenderNickname   string
	SenderFaceURL    string
	Status           int32
	IsRead           bool
	Options          []byte
	OfflinePush      []byte
	AtUserIDList     []string
	AttachedInfo     string
	Ex               string
	SendTime         int64
	CreateTime       int64
	Revoke           []byte
	DelList          []string
}

func (r *msgRow) hasMessage() bool {
	return !strings.HasPrefix(r.ServerMsgID, revokeIDPrefix) && r.SendTime != 0
}

func (r *msgRow) toModelMsg() *model.MsgDataModel {
	m := &model.MsgDataModel{
		SendID: r.SenderID, RecvID: r.RecvID, GroupID: r.GroupID, ClientMsgID: r.ClientMsgID,
		ServerMsgID: r.ServerMsgID, SenderPlatformID: r.SenderPlatformID, SenderNickname: r.SenderNickname,
		SenderFaceURL: r.SenderFaceURL, SessionType: r.SessionType, MsgFrom: r.MsgFrom, ContentType: r.ContentType,
		Content: r.Content, Seq: r.Seq, SendTime: r.SendTime, CreateTime: r.CreateTime, Status: r.Status,
		IsRead: r.IsRead, AtUserIDList: r.AtUserIDList, AttachedInfo: r.AttachedInfo, Ex: r.Ex,
	}
	if len(r.Options) > 0 {
		_ = json.Unmarshal(r.Options, &m.Options)
	}
	if len(r.OfflinePush) > 0 {
		_ = json.Unmarshal(r.OfflinePush, &m.OfflinePush)
	}
	return m
}

func (r *msgRow) revokeModel() *model.RevokeModel {
	if len(r.Revoke) == 0 {
		return nil
	}
	rv := &model.RevokeModel{}
	if err := json.Unmarshal(r.Revoke, rv); err != nil {
		return nil
	}
	return rv
}

func scanFullMsgRows(rs pgx.Rows) ([]*msgRow, error) {
	var out []*msgRow
	for rs.Next() {
		r := &msgRow{}
		if err := rs.Scan(&r.ServerMsgID, &r.ConversationID, &r.Seq, &r.ClientMsgID, &r.SenderID, &r.RecvID, &r.GroupID,
			&r.SessionType, &r.MsgFrom, &r.ContentType, &r.Content, &r.SenderPlatformID, &r.SenderNickname,
			&r.SenderFaceURL, &r.Status, &r.IsRead, &r.Options, &r.OfflinePush, &r.AtUserIDList, &r.AttachedInfo,
			&r.Ex, &r.SendTime, &r.CreateTime, &r.Revoke, &r.DelList); err != nil {
			return nil, errs.Wrap(err)
		}
		out = append(out, r)
	}
	return out, errs.Wrap(rs.Err())
}

func (m *MsgStore) Create(ctx context.Context, doc *model.MsgDocModel) error {
	conversationID, chunk, err := parseDocID(doc.DocID)
	if err != nil {
		return err
	}
	inserted, total := 0, 0
	for i, info := range doc.Msg {
		if info == nil {
			continue
		}
		if info.Msg != nil {
			md := info.Msg
			total++
			ct := md.CreateTime
			if ct == 0 {
				ct = time.Now().UnixMilli()
			}
			seq := md.Seq
			if seq <= 0 {
				seq = seqOfIndex(chunk, int64(i))
			}
			opts := string(marshalJSON(md.Options))
			push := string(marshalJSON(md.OfflinePush))
			tag, err := m.db.conn(ctx).Exec(ctx,
				`insert into im_message(`+msgColumns+`)
				 values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,null,'{}'::text[])
				 on conflict (server_msg_id) do nothing`,
				md.ServerMsgID, conversationID, seq, md.ClientMsgID, md.SendID, md.RecvID, md.GroupID,
				md.SessionType, md.MsgFrom, md.ContentType, md.Content, md.SenderPlatformID, md.SenderNickname,
				md.SenderFaceURL, md.Status, md.IsRead, opts, push, md.AtUserIDList,
				md.AttachedInfo, md.Ex, md.SendTime, ct)
			if err != nil {
				return errs.Wrap(err)
			}
			if tag.RowsAffected() > 0 {
				inserted++
			}
			continue
		}
		if info.Revoke != nil {
			total++
			seq := seqOfIndex(chunk, int64(i))
			rv := marshalJSON(info.Revoke)
			if tag, err := m.db.conn(ctx).Exec(ctx,
				`insert into im_message(server_msg_id, conversation_id, seq, revoke) values($1,$2,$3,$4)
				 on conflict (server_msg_id) do nothing`,
				fmt.Sprintf("%s%s:%d", revokeIDPrefix, conversationID, seq), conversationID, seq, string(rv)); err != nil {
				return errs.Wrap(err)
			} else {
				inserted += int(tag.RowsAffected())
			}
		}
	}
	if inserted < total {
		return database.ErrDuplicateKey
	}
	return nil
}

func (m *MsgStore) UpdateMsg(ctx context.Context, docID string, index int64, key string, value any) (*database.UpdateResult, error) {
	conversationID, chunk, err := parseDocID(docID)
	if err != nil {
		return nil, err
	}
	seq := seqOfIndex(chunk, index)
	tag, err := m.updateOne(ctx, conversationID, seq, key, value)
	if err != nil {
		return nil, err
	}
	res := &database.UpdateResult{MatchedCount: tag.RowsAffected(), ModifiedCount: tag.RowsAffected()}
	return res, nil
}

func (m *MsgStore) updateOne(ctx context.Context, conversationID string, seq int64, key string, value any) (interface{ RowsAffected() int64 }, error) {
	switch key {
	case "msg":
		md, ok := value.(*model.MsgDataModel)
		if !ok || md == nil {
			return nil, errs.ErrArgs.WrapMsg("invalid msg value")
		}
		ct := md.CreateTime
		if ct == 0 {
			ct = time.Now().UnixMilli()
		}
		tag, err := m.db.conn(ctx).Exec(ctx,
			`update im_message set client_msg_id=$3, sender_id=$4, recv_id=$5, group_id=$6, session_type=$7, msg_from=$8,
			 content_type=$9, content=$10, sender_platform_id=$11, sender_nickname=$12, sender_face_url=$13,
			 status=$14, is_read=$15, options=$16::jsonb, offline_push=$17::jsonb, at_user_id_list=$18,
			 attached_info=$19, ex=$20, send_time=$21, create_time=$22
			 where conversation_id=$1 and seq=$2`,
			conversationID, seq, md.ClientMsgID, md.SendID, md.RecvID, md.GroupID, md.SessionType, md.MsgFrom,
			md.ContentType, md.Content, md.SenderPlatformID, md.SenderNickname, md.SenderFaceURL, md.Status,
			md.IsRead, string(marshalJSON(md.Options)), string(marshalJSON(md.OfflinePush)), md.AtUserIDList,
			md.AttachedInfo, md.Ex, md.SendTime, ct)
		if err != nil {
			return nil, errs.Wrap(err)
		}
		return tag, nil
	case "revoke":
		rv, ok := value.(*model.RevokeModel)
		if !ok || rv == nil {
			return nil, errs.ErrArgs.WrapMsg("invalid revoke value")
		}
		return m.db.conn(ctx).Exec(ctx, `update im_message set revoke=$3::jsonb where conversation_id=$1 and seq=$2`,
			conversationID, seq, string(marshalJSON(rv)))
	default:
		return nil, errs.ErrArgs.WrapMsg("unsupported update key", "key", key)
	}
}

func (m *MsgStore) PushUnique(ctx context.Context, docID string, index int64, key string, value any) (*database.UpdateResult, error) {
	conversationID, chunk, err := parseDocID(docID)
	if err != nil {
		return nil, err
	}
	seq := seqOfIndex(chunk, index)
	if key != "del_list" {
		return nil, errs.ErrArgs.WrapMsg("unsupported push key", "key", key)
	}
	var tags []string
	switch v := value.(type) {
	case []string:
		for _, t := range v {
			tags = append(tags, t)
		}
	case string:
		tags = append(tags, v)
	default:
		return nil, errs.ErrArgs.WrapMsg("invalid del_list value")
	}
	tag, err := m.db.conn(ctx).Exec(ctx,
		`update im_message set del_list = (
		    select array_agg(distinct x) from unnest(del_list || $3::text[]) as x
		 ) where conversation_id=$1 and seq=$2`, conversationID, seq, tags)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return &database.UpdateResult{MatchedCount: tag.RowsAffected(), ModifiedCount: tag.RowsAffected()}, nil
}

func (m *MsgStore) FindOneByDocID(ctx context.Context, docID string) (*model.MsgDocModel, error) {
	conversationID, chunk, err := parseDocID(docID)
	if err != nil {
		return nil, err
	}
	lo, hi := chunk*msgChunk+1, chunk*msgChunk+msgChunk
	rs, err := m.db.conn(ctx).Query(ctx, `select `+msgColumns+` from im_message where conversation_id=$1 and seq between $2 and $3 order by seq`,
		conversationID, lo, hi)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	rows, err := scanFullMsgRows(rs)
	if err != nil {
		return nil, err
	}
	doc := &model.MsgDocModel{DocID: docID, Msg: make([]*model.MsgInfoModel, msgChunk)}
	for _, r := range rows {
		idx := (r.Seq - 1) % msgChunk
		doc.Msg[idx] = &model.MsgInfoModel{Msg: r.toModelMsg(), Revoke: r.revokeModel(), DelList: r.DelList, IsRead: r.IsRead}
	}
	return doc, nil
}

func (m *MsgStore) loadRange(ctx context.Context, conversationID string, seqs []int64) (map[int64]*msgRow, error) {
	if len(seqs) == 0 {
		return map[int64]*msgRow{}, nil
	}
	rs, err := m.db.conn(ctx).Query(ctx, `select `+msgColumns+` from im_message where conversation_id=$1 and seq = any($2)`, conversationID, seqs)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	rows, err := scanFullMsgRows(rs)
	if err != nil {
		return nil, err
	}
	res := make(map[int64]*msgRow, len(rows))
	for _, r := range rows {
		res[r.Seq] = r
	}
	return res, nil
}

func applyRevoke(md *model.MsgDataModel, rv *model.RevokeModel) {
	if md == nil || rv == nil {
		return
	}
	content := sdkws.MessageRevokedContent{
		RevokerID:                   rv.UserID,
		RevokerRole:                 rv.Role,
		ClientMsgID:                 md.ClientMsgID,
		RevokerNickname:             rv.Nickname,
		RevokeTime:                  rv.Time,
		SourceMessageSendTime:       md.SendTime,
		SourceMessageSendID:         md.SendID,
		SourceMessageSenderNickname: md.SenderNickname,
		SessionType:                 md.SessionType,
		Seq:                         md.Seq,
		Ex:                          md.Ex,
	}
	data, _ := json.Marshal(&content)
	elem := sdkws.NotificationElem{Detail: string(data)}
	b, _ := json.Marshal(&elem)
	md.ContentType = constant.MsgRevokeNotification
	md.Content = string(b)
}

func (m *MsgStore) GetMsgBySeqIndexIn1Doc(ctx context.Context, userID, docID string, seqs []int64) ([]*model.MsgInfoModel, error) {
	conversationID, _, err := parseDocID(docID)
	if err != nil {
		return nil, err
	}
	rows, err := m.loadRange(ctx, conversationID, seqs)
	if err != nil {
		return nil, err
	}
	res := make([]*model.MsgInfoModel, 0, len(seqs))
	for _, seq := range seqs {
		r, ok := rows[seq]
		if !ok || !r.hasMessage() {
			res = append(res, &model.MsgInfoModel{Msg: &model.MsgDataModel{Seq: seq}})
			continue
		}
		md := r.toModelMsg()
		rv := r.revokeModel()
		if containsString(r.DelList, userID) {
			md.Content = ""
			md.Status = constant.MsgDeleted
		}
		applyRevoke(md, rv)
		res = append(res, &model.MsgInfoModel{Msg: md, Revoke: rv, DelList: r.DelList, IsRead: r.IsRead})
	}
	return res, nil
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

func (m *MsgStore) FindSeqs(ctx context.Context, conversationID string, seqs []int64) ([]*model.MsgInfoModel, error) {
	rows, err := m.loadRange(ctx, conversationID, seqs)
	if err != nil {
		return nil, err
	}
	res := make([]*model.MsgInfoModel, 0, len(seqs))
	for _, seq := range seqs {
		r, ok := rows[seq]
		if !ok || !r.hasMessage() {
			continue
		}
		md := r.toModelMsg()
		rv := r.revokeModel()
		applyRevoke(md, rv)
		res = append(res, &model.MsgInfoModel{Msg: md, Revoke: rv, DelList: r.DelList, IsRead: r.IsRead})
	}
	// 与 Mongo 语义保持一致：整段 seq 都没有消息时返回空列表而不是错误，
	// 由上层（拉取/同步）用"已删除占位"补位，避免把正常的历史空洞当成故障。
	return res, nil
}

func (m *MsgStore) newestOrOldest(ctx context.Context, conversationID string, newest bool) (*model.MsgInfoModel, error) {
	order := "asc"
	if newest {
		order = "desc"
	}
	rs, err := m.db.conn(ctx).Query(ctx, `select `+msgColumns+` from im_message
		 where conversation_id=$1 and status < $2 and server_msg_id not like '`+revokeIDPrefix+`%'
		 order by seq `+order+` limit 1`, conversationID, constant.MsgStatusHasDeleted)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	rows, err := scanFullMsgRows(rs)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errs.Wrap(model.ErrMsgListNotExist)
	}
	r := rows[0]
	md := r.toModelMsg()
	rv := r.revokeModel()
	applyRevoke(md, rv)
	return &model.MsgInfoModel{Msg: md, Revoke: rv, DelList: r.DelList, IsRead: r.IsRead}, nil
}

func (m *MsgStore) GetNewestMsg(ctx context.Context, conversationID string) (*model.MsgInfoModel, error) {
	return m.newestOrOldest(ctx, conversationID, true)
}

func (m *MsgStore) GetOldestMsg(ctx context.Context, conversationID string) (*model.MsgInfoModel, error) {
	return m.newestOrOldest(ctx, conversationID, false)
}

func (m *MsgStore) DeleteMsgsInOneDocByIndex(ctx context.Context, docID string, indexes []int) error {
	conversationID, chunk, err := parseDocID(docID)
	if err != nil {
		return err
	}
	seqs := make([]int64, 0, len(indexes))
	for _, idx := range indexes {
		seqs = append(seqs, seqOfIndex(chunk, int64(idx)))
	}
	if len(seqs) == 0 {
		return nil
	}
	_, err = m.db.conn(ctx).Exec(ctx, `update im_message set content='', status=$3 where conversation_id=$1 and seq = any($2)`,
		conversationID, seqs, constant.MsgStatusHasDeleted)
	return errs.Wrap(err)
}

func (m *MsgStore) MarkSingleChatMsgsAsRead(ctx context.Context, userID, docID string, indexes []int64) error {
	conversationID, chunk, err := parseDocID(docID)
	if err != nil {
		return err
	}
	seqs := make([]int64, 0, len(indexes))
	for _, idx := range indexes {
		seqs = append(seqs, seqOfIndex(chunk, idx))
	}
	if len(seqs) == 0 {
		return nil
	}
	_, err = m.db.conn(ctx).Exec(ctx, `update im_message set is_read=true where conversation_id=$1 and seq = any($2) and sender_id<>$3`,
		conversationID, seqs, userID)
	return errs.Wrap(err)
}

func (m *MsgStore) SearchMessage(ctx context.Context, req *msg.SearchMessageReq) (int64, []*model.MsgInfoModel, error) {
	where := []string{"1=1"}
	args := []any{}
	// singleConv 为真表示按会话检索：条件已经限定到 conversation_id，
	// 此时不能再叠加 sender_id 过滤，否则只能查到"我发出的"，对方发来的消息会丢。
	singleConv := false
	if req.SessionType == 1 && req.SendID != "" && req.RecvID != "" {
		singleConv = true
		args = append(args, singleConversationID(req.SendID, req.RecvID))
		where = append(where, fmt.Sprintf("conversation_id=$%d", len(args)))
	} else if req.RecvID != "" {
		args = append(args, req.RecvID)
		where = append(where, fmt.Sprintf("group_id=$%d", len(args)))
	}
	if req.SendID != "" && !singleConv {
		args = append(args, req.SendID)
		where = append(where, fmt.Sprintf("sender_id=$%d", len(args)))
	}
	if req.ContentType != 0 {
		args = append(args, req.ContentType)
		where = append(where, fmt.Sprintf("content_type=$%d", len(args)))
	}
	if req.SendTime != "" {
		args = append(args, mustInt64(req.SendTime))
		where = append(where, fmt.Sprintf("send_time >= $%d", len(args)))
	}
	// 没有任何条件时不能放行，否则 SQL 退化成全表倒序，任意用户都能拉到全站最新消息。
	if len(where) == 1 {
		return 0, nil, errs.ErrArgs.WrapMsg("search condition is empty, need conversation or sender condition")
	}
	cond := strings.Join(where, " and ")
	var total int64
	if err := m.db.conn(ctx).QueryRow(ctx, `select count(*) from im_message where `+cond, args...).Scan(&total); err != nil {
		return 0, nil, errs.Wrap(err)
	}
	page, show := int32(1), int32(20)
	if req.Pagination != nil {
		page, show = req.Pagination.PageNumber, req.Pagination.ShowNumber
	}
	if page < 1 {
		page = 1
	}
	if show <= 0 {
		show = 20
	}
	args = append(args, show, (page-1)*show)
	rs, err := m.db.conn(ctx).Query(ctx, `select `+msgColumns+` from im_message where `+cond+
		fmt.Sprintf(" order by send_time desc limit $%d offset $%d", len(args)-1, len(args)), args...)
	if err != nil {
		return 0, nil, errs.Wrap(err)
	}
	defer rs.Close()
	rows, err := scanFullMsgRows(rs)
	if err != nil {
		return 0, nil, err
	}
	res := make([]*model.MsgInfoModel, 0, len(rows))
	for _, r := range rows {
		md := r.toModelMsg()
		applyRevoke(md, r.revokeModel())
		res = append(res, &model.MsgInfoModel{Msg: md, DelList: r.DelList, IsRead: r.IsRead})
	}
	return total, res, nil
}

func singleConversationID(a, b string) string {
	if a > b {
		a, b = b, a
	}
	return "si_" + a + "_" + b
}

func mustInt64(s string) int64 {
	v, _ := strconv.ParseInt(s, 10, 64)
	return v
}

func (m *MsgStore) RangeUserSendCount(ctx context.Context, start, end time.Time, group bool, asc bool, pageNumber, showNumber int32) (int64, int64, []*model.UserCount, map[string]int64, error) {
	filter := `send_time >= $1 and send_time < $2`
	if group {
		filter += ` and group_id <> ''`
	} else {
		filter += ` and session_type = 1`
	}
	args := []any{start.UnixMilli(), end.UnixMilli()}

	var msgCount, userCount int64
	if err := m.db.conn(ctx).QueryRow(ctx, `select count(*) from im_message where `+filter, args...).Scan(&msgCount); err != nil {
		return 0, 0, nil, nil, errs.Wrap(err)
	}
	if err := m.db.conn(ctx).QueryRow(ctx, `select count(distinct sender_id) from im_message where `+filter, args...).Scan(&userCount); err != nil {
		return 0, 0, nil, nil, errs.Wrap(err)
	}
	dir := "desc"
	if asc {
		dir = "asc"
	}
	if showNumber <= 0 {
		showNumber = 20
	}
	if pageNumber < 1 {
		pageNumber = 1
	}
	args = append(args, showNumber, (pageNumber-1)*showNumber)
	rs, err := m.db.conn(ctx).Query(ctx, `select sender_id, count(*) c from im_message where `+filter+
		fmt.Sprintf(" group by sender_id order by c %s limit $%d offset $%d", dir, len(args)-1, len(args)), args...)
	if err != nil {
		return 0, 0, nil, nil, errs.Wrap(err)
	}
	users, err := scanUserCounts(rs)
	rs.Close()
	if err != nil {
		return 0, 0, nil, nil, err
	}
	dateCount, err := m.dateCount(ctx, filter, args[:2])
	return msgCount, userCount, users, dateCount, err
}

func (m *MsgStore) RangeGroupSendCount(ctx context.Context, start, end time.Time, asc bool, pageNumber, showNumber int32) (int64, int64, []*model.GroupCount, map[string]int64, error) {
	filter := `send_time >= $1 and send_time < $2 and group_id <> ''`
	args := []any{start.UnixMilli(), end.UnixMilli()}

	var msgCount, groupCount int64
	if err := m.db.conn(ctx).QueryRow(ctx, `select count(*) from im_message where `+filter, args...).Scan(&msgCount); err != nil {
		return 0, 0, nil, nil, errs.Wrap(err)
	}
	if err := m.db.conn(ctx).QueryRow(ctx, `select count(distinct group_id) from im_message where `+filter, args...).Scan(&groupCount); err != nil {
		return 0, 0, nil, nil, errs.Wrap(err)
	}
	dir := "desc"
	if asc {
		dir = "asc"
	}
	if showNumber <= 0 {
		showNumber = 20
	}
	if pageNumber < 1 {
		pageNumber = 1
	}
	args = append(args, showNumber, (pageNumber-1)*showNumber)
	rs, err := m.db.conn(ctx).Query(ctx, `select group_id, count(*) c from im_message where `+filter+
		fmt.Sprintf(" group by group_id order by c %s limit $%d offset $%d", dir, len(args)-1, len(args)), args...)
	if err != nil {
		return 0, 0, nil, nil, errs.Wrap(err)
	}
	groups := make([]*model.GroupCount, 0)
	for rs.Next() {
		g := &model.GroupCount{}
		if err := rs.Scan(&g.GroupID, &g.Count); err != nil {
			rs.Close()
			return 0, 0, nil, nil, errs.Wrap(err)
		}
		groups = append(groups, g)
	}
	rs.Close()
	dateCount, err := m.dateCount(ctx, filter, args[:2])
	return msgCount, groupCount, groups, dateCount, err
}

func scanUserCounts(rs pgx.Rows) ([]*model.UserCount, error) {
	out := make([]*model.UserCount, 0)
	for rs.Next() {
		u := &model.UserCount{}
		if err := rs.Scan(&u.UserID, &u.Count); err != nil {
			return nil, errs.Wrap(err)
		}
		out = append(out, u)
	}
	return out, errs.Wrap(rs.Err())
}

func (m *MsgStore) dateCount(ctx context.Context, filter string, args []any) (map[string]int64, error) {
	rs, err := m.db.conn(ctx).Query(ctx,
		`select to_char(date_trunc('day', to_timestamp(send_time::double precision / 1000)), 'YYYY-MM-DD') d, count(*)
		 from im_message where `+filter+` group by d`, args...)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	res := make(map[string]int64)
	for rs.Next() {
		var (
			d string
			c int64
		)
		if err := rs.Scan(&d, &c); err != nil {
			return nil, errs.Wrap(err)
		}
		res[d] = c
	}
	return res, errs.Wrap(rs.Err())
}

func (m *MsgStore) DeleteDoc(ctx context.Context, docID string) error {
	conversationID, chunk, err := parseDocID(docID)
	if err != nil {
		return err
	}
	if chunk == 0 {
		_, err = m.db.conn(ctx).Exec(ctx, `delete from im_message where conversation_id=$1`, conversationID)
	} else {
		_, err = m.db.conn(ctx).Exec(ctx, `delete from im_message where conversation_id=$1 and seq between $2 and $3`,
			conversationID, chunk*msgChunk+1, chunk*msgChunk+msgChunk)
	}
	return errs.Wrap(err)
}

func (m *MsgStore) GetRandBeforeMsg(ctx context.Context, ts int64, limit int) ([]*model.MsgDocModel, error) {
	rs, err := m.db.conn(ctx).Query(ctx,
		`select distinct conversation_id from im_message where send_time <= $1 limit $2`, ts, limit)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	defer rs.Close()
	ids, err := scanStrings(rs)
	if err != nil {
		return nil, err
	}
	res := make([]*model.MsgDocModel, 0, len(ids))
	for _, id := range ids {
		res = append(res, &model.MsgDocModel{DocID: id + ":0"})
	}
	return res, nil
}

func (m *MsgStore) GetLastMessageSeqByTime(ctx context.Context, conversationID string, ts int64) (int64, error) {
	var seq int64
	err := m.db.conn(ctx).QueryRow(ctx,
		`select coalesce(max(seq),0) from im_message where conversation_id=$1 and send_time <= $2`, conversationID, ts).Scan(&seq)
	if err != nil {
		return 0, errs.Wrap(err)
	}
	if seq == 0 {
		return 0, errs.Wrap(model.ErrMsgListNotExist)
	}
	return seq, nil
}

func (m *MsgStore) GetLastMessage(ctx context.Context, conversationID string) (*model.MsgInfoModel, error) {
	return m.newestOrOldest(ctx, conversationID, true)
}
