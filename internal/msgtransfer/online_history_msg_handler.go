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

package msgtransfer

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"aim/aim-server/pkg/rpcli"
	"github.com/aim-im/aim-tools/discovery"

	"github.com/go-redis/redis"
	"google.golang.org/protobuf/proto"

	"aim/aim-server/pkg/common/prommetrics"

	"aim/aim-server/pkg/common/storage/controller"
	"aim/aim-server/pkg/common/storage/kafka"
	"aim/aim-server/pkg/msgprocessor"
	"aim/aim-server/pkg/tools/batcher"
	"github.com/IBM/sarama"
	"github.com/aim-im/aim-protocol/constant"
	pbconv "github.com/aim-im/aim-protocol/conversation"
	"github.com/aim-im/aim-protocol/sdkws"
	"github.com/aim-im/aim-tools/errs"
	"github.com/aim-im/aim-tools/log"
	"github.com/aim-im/aim-tools/mcontext"
)

const (
	size              = 500
	mainDataBuffer    = 500
	subChanBuffer     = 50
	worker            = 50
	interval          = 100 * time.Millisecond
	hasReadChanBuffer = 1000
)

type ContextMsg struct {
	message *sdkws.MsgData
	ctx     context.Context
}

// This structure is used for asynchronously writing the sender’s read sequence (seq) regarding a message into PostgreSQL.
// For example, if the sender sends a message with a seq of 10, then their own read seq for this conversation should be set to 10.
type userHasReadSeq struct {
	conversationID string
	userHasReadMap map[string]int64
}

type OnlineHistoryRedisConsumerHandler struct {
	historyConsumerGroup *kafka.MConsumerGroup

	msgTransferDatabase         controller.MsgTransferDatabase
	conversationUserHasReadChan chan *userHasReadSeq
	wg                          sync.WaitGroup

	groupClient        *rpcli.GroupClient
	conversationClient *rpcli.ConversationClient
}

func NewOnlineHistoryRedisConsumerHandler(ctx context.Context, client discovery.SvcDiscoveryRegistry, config *Config, database controller.MsgTransferDatabase) (*OnlineHistoryRedisConsumerHandler, error) {
	kafkaConf := config.KafkaConfig
	historyConsumerGroup, err := kafka.NewMConsumerGroup(kafkaConf.Build(), kafkaConf.ToRedisGroupID, []string{kafkaConf.ToRedisTopic}, false)
	if err != nil {
		return nil, err
	}
	groupConn, err := client.GetConn(ctx, config.Share.RpcRegisterName.Group)
	if err != nil {
		return nil, err
	}
	conversationConn, err := client.GetConn(ctx, config.Share.RpcRegisterName.Conversation)
	if err != nil {
		return nil, err
	}
	var och OnlineHistoryRedisConsumerHandler
	och.msgTransferDatabase = database
	och.conversationUserHasReadChan = make(chan *userHasReadSeq, hasReadChanBuffer)
	och.groupClient = rpcli.NewGroupClient(groupConn)
	och.conversationClient = rpcli.NewConversationClient(conversationConn)
	och.wg.Add(1)
	och.historyConsumerGroup = historyConsumerGroup

	return &och, nil
}
func (och *OnlineHistoryRedisConsumerHandler) do(ctx context.Context, channelID int, val *batcher.Msg[sarama.ConsumerMessage]) error {
	ctx = mcontext.WithTriggerIDContext(ctx, val.TriggerID())
	ctxMessages := och.parseConsumerMessages(ctx, val.Val())
	ctx = withAggregationCtx(ctx, ctxMessages)
	log.ZInfo(ctx, "msg arrived channel", "channel id", channelID, "msgList length", len(ctxMessages), "key", val.Key())
	if len(ctxMessages) == 0 {
		// 全部消息都反序列化失败：按毒消息处理，返回 nil 让调用方提交 offset。
		return nil
	}
	if err := och.doSetReadSeq(ctx, ctxMessages); err != nil {
		return err
	}

	storageMsgList, notStorageMsgList, storageNotificationList, notStorageNotificationList :=
		och.categorizeMessageLists(ctxMessages)
	log.ZDebug(ctx, "number of categorized messages", "storageMsgList", len(storageMsgList), "notStorageMsgList",
		len(notStorageMsgList), "storageNotificationList", len(storageNotificationList), "notStorageNotificationList", len(notStorageNotificationList))

	conversationIDMsg := msgprocessor.GetChatConversationIDByMsg(ctxMessages[0].message)
	conversationIDNotification := msgprocessor.GetNotificationConversationIDByMsg(ctxMessages[0].message)
	if err := och.handleMsg(ctx, val.Key(), conversationIDMsg, storageMsgList, notStorageMsgList); err != nil {
		return err
	}
	if err := och.handleNotification(ctx, val.Key(), conversationIDNotification, storageNotificationList, notStorageNotificationList); err != nil {
		return err
	}
	return nil
}

func (och *OnlineHistoryRedisConsumerHandler) doSetReadSeq(ctx context.Context, msgs []*ContextMsg) error {

	// Outer map: conversationID -> (userID -> maxHasReadSeq)
	conversationUserSeq := make(map[string]map[string]int64)

	for _, msg := range msgs {
		if msg.message.ContentType != constant.HasReadReceipt {
			continue
		}
		var elem sdkws.NotificationElem
		if err := json.Unmarshal(msg.message.Content, &elem); err != nil {
			log.ZWarn(ctx, "Unmarshal NotificationElem error", err, "msg", msg)
			continue
		}
		var tips sdkws.MarkAsReadTips
		if err := json.Unmarshal([]byte(elem.Detail), &tips); err != nil {
			log.ZWarn(ctx, "Unmarshal MarkAsReadTips error", err, "msg", msg)
			continue
		}
		if len(tips.ConversationID) == 0 || tips.HasReadSeq < 0 {
			continue
		}

		// Calculate the max seq from tips.Seqs
		for _, seq := range tips.Seqs {
			if tips.HasReadSeq < seq {
				tips.HasReadSeq = seq
			}
		}

		if _, ok := conversationUserSeq[tips.ConversationID]; !ok {
			conversationUserSeq[tips.ConversationID] = make(map[string]int64)
		}
		if conversationUserSeq[tips.ConversationID][tips.MarkAsReadUserID] < tips.HasReadSeq {
			conversationUserSeq[tips.ConversationID][tips.MarkAsReadUserID] = tips.HasReadSeq
		}
	}
	log.ZInfo(ctx, "doSetReadSeq", "conversationUserSeq", conversationUserSeq)

	// persist to db
	var firstErr error
	for convID, userSeqMap := range conversationUserSeq {
		if err := och.msgTransferDatabase.SetHasReadSeqToDB(ctx, convID, userSeqMap); err != nil {
			log.ZWarn(ctx, "SetHasReadSeqToDB error", err, "conversationID", convID, "userSeqMap", userSeqMap)
			if firstErr == nil {
				firstErr = errs.WrapMsg(err, "set read seq to db failed", "conversationID", convID)
			}
		}
	}
	return firstErr
}

func (och *OnlineHistoryRedisConsumerHandler) parseConsumerMessages(ctx context.Context, consumerMessages []*sarama.ConsumerMessage) []*ContextMsg {
	var ctxMessages []*ContextMsg
	for i := 0; i < len(consumerMessages); i++ {
		ctxMsg := &ContextMsg{}
		msgFromMQ := &sdkws.MsgData{}
		err := proto.Unmarshal(consumerMessages[i].Value, msgFromMQ)
		if err != nil {
			log.ZWarn(ctx, "msg_transfer Unmarshal msg err", err, string(consumerMessages[i].Value))
			continue
		}
		var arr []string
		for i, header := range consumerMessages[i].Headers {
			arr = append(arr, strconv.Itoa(i), string(header.Key), string(header.Value))
		}
		log.ZDebug(ctx, "consumer.kafka.GetContextWithMQHeader", "len", len(consumerMessages[i].Headers),
			"header", strings.Join(arr, ", "))
		ctxMsg.ctx = kafka.GetContextWithMQHeader(consumerMessages[i].Headers)
		ctxMsg.message = msgFromMQ
		log.ZDebug(ctx, "message parse finish", "message", msgFromMQ, "key",
			string(consumerMessages[i].Key))
		ctxMessages = append(ctxMessages, ctxMsg)
	}
	return ctxMessages
}

// Get messages/notifications stored message list, not stored and pushed message list.
func (och *OnlineHistoryRedisConsumerHandler) categorizeMessageLists(totalMsgs []*ContextMsg) (storageMsgList,
	notStorageMsgList, storageNotificationList, notStorageNotificationList []*ContextMsg) {
	for _, v := range totalMsgs {
		options := msgprocessor.Options(v.message.Options)
		if !options.IsNotNotification() {
			// clone msg from notificationMsg
			if options.IsSendMsg() {
				msg := proto.Clone(v.message).(*sdkws.MsgData)
				// message
				if v.message.Options != nil {
					msg.Options = msgprocessor.NewMsgOptions()
				}
				msg.Options = msgprocessor.WithOptions(msg.Options,
					msgprocessor.WithOfflinePush(options.IsOfflinePush()),
					msgprocessor.WithUnreadCount(options.IsUnreadCount()),
				)
				v.message.Options = msgprocessor.WithOptions(
					v.message.Options,
					msgprocessor.WithOfflinePush(false),
					msgprocessor.WithUnreadCount(false),
				)
				ctxMsg := &ContextMsg{
					message: msg,
					ctx:     v.ctx,
				}
				storageMsgList = append(storageMsgList, ctxMsg)
			}
			if options.IsHistory() {
				storageNotificationList = append(storageNotificationList, v)
			} else {
				notStorageNotificationList = append(notStorageNotificationList, v)
			}
		} else {
			if options.IsHistory() {
				storageMsgList = append(storageMsgList, v)
			} else {
				notStorageMsgList = append(notStorageMsgList, v)
			}
		}
	}
	return
}

func (och *OnlineHistoryRedisConsumerHandler) handleMsg(ctx context.Context, key, conversationID string, storageList, notStorageList []*ContextMsg) error {
	log.ZInfo(ctx, "handle storage msg")
	for _, storageMsg := range storageList {
		log.ZDebug(ctx, "handle storage msg", "msg", storageMsg.message.String())
	}

	if err := och.toPushTopic(ctx, key, conversationID, notStorageList); err != nil {
		return err
	}
	var storageMessageList []*sdkws.MsgData
	for _, msg := range storageList {
		storageMessageList = append(storageMessageList, msg.message)
	}
	if len(storageMessageList) > 0 {
		msg := storageMessageList[0]
		lastSeq, isNewConversation, userSeqMap, err := och.msgTransferDatabase.BatchInsertChat2Cache(ctx, conversationID, storageMessageList)
		if err != nil && !errors.Is(errs.Unwrap(err), redis.Nil) {
			log.ZWarn(ctx, "batch data insert to redis err", err, "storageMsgList", storageMessageList)
			return errs.WrapMsg(err, "batch insert chat to redis cache failed", "conversationID", conversationID)
		}
		log.ZInfo(ctx, "BatchInsertChat2Cache end")
		err = och.msgTransferDatabase.SetHasReadSeqs(ctx, conversationID, userSeqMap)
		if err != nil {
			log.ZWarn(ctx, "SetHasReadSeqs error", err, "userSeqMap", userSeqMap, "conversationID", conversationID)
			prommetrics.SeqSetFailedCounter.Inc()
			return errs.WrapMsg(err, "set has read seqs failed", "conversationID", conversationID)
		}
		och.conversationUserHasReadChan <- &userHasReadSeq{
			conversationID: conversationID,
			userHasReadMap: userSeqMap,
		}

		if isNewConversation {
			ctx := storageList[0].ctx
			switch msg.SessionType {
			case constant.ReadGroupChatType:
				log.ZDebug(ctx, "group chat first create conversation", "conversationID",
					conversationID)

				userIDs, err := och.groupClient.GetGroupMemberUserIDs(ctx, msg.GroupID)
				if err != nil {
					log.ZWarn(ctx, "get group member ids error", err, "conversationID",
						conversationID)
				} else {
					log.ZInfo(ctx, "GetGroupMemberIDs end")

					if err := och.conversationClient.CreateGroupChatConversations(ctx, msg.GroupID, userIDs); err != nil {
						log.ZWarn(ctx, "single chat first create conversation error", err,
							"conversationID", conversationID)
					}
				}
			case constant.SingleChatType, constant.NotificationChatType:
				req := &pbconv.CreateSingleChatConversationsReq{
					RecvID:           msg.RecvID,
					SendID:           msg.SendID,
					ConversationID:   conversationID,
					ConversationType: msg.SessionType,
				}
				if err := och.conversationClient.CreateSingleChatConversations(ctx, req); err != nil {
					log.ZWarn(ctx, "single chat or notification first create conversation error", err,
						"conversationID", conversationID, "sessionType", msg.SessionType)
				}
			default:
				log.ZWarn(ctx, "unknown session type", nil, "sessionType",
					msg.SessionType)
			}
		}

		log.ZInfo(ctx, "success incr to next topic")
		err = och.msgTransferDatabase.MsgToPGMQ(ctx, key, conversationID, storageMessageList, lastSeq)
		if err != nil {
			log.ZError(ctx, "Msg To PostgreSQL MQ error", err, "conversationID",
				conversationID, "storageList", storageMessageList, "lastSeq", lastSeq)
			return errs.WrapMsg(err, "produce to toMongo topic failed", "conversationID", conversationID)
		}
		log.ZInfo(ctx, "MsgToPGMQ end")

		if err := och.toPushTopic(ctx, key, conversationID, storageList); err != nil {
			return err
		}
		log.ZInfo(ctx, "toPushTopic end")
	}
	return nil
}

func (och *OnlineHistoryRedisConsumerHandler) handleNotification(ctx context.Context, key, conversationID string,
	storageList, notStorageList []*ContextMsg) error {
	if err := och.toPushTopic(ctx, key, conversationID, notStorageList); err != nil {
		return err
	}
	var storageMessageList []*sdkws.MsgData
	for _, msg := range storageList {
		storageMessageList = append(storageMessageList, msg.message)
	}
	if len(storageMessageList) > 0 {
		lastSeq, _, _, err := och.msgTransferDatabase.BatchInsertChat2Cache(ctx, conversationID, storageMessageList)
		if err != nil {
			log.ZError(ctx, "notification batch insert to redis error", err, "conversationID", conversationID,
				"storageList", storageMessageList)
			return errs.WrapMsg(err, "notification batch insert to redis failed", "conversationID", conversationID)
		}
		log.ZDebug(ctx, "success to next topic", "conversationID", conversationID)
		err = och.msgTransferDatabase.MsgToPGMQ(ctx, key, conversationID, storageMessageList, lastSeq)
		if err != nil {
			log.ZError(ctx, "Msg To PostgreSQL MQ error", err, "conversationID",
				conversationID, "storageList", storageMessageList, "lastSeq", lastSeq)
			return errs.WrapMsg(err, "notification produce to toMongo failed", "conversationID", conversationID)
		}
		if err := och.toPushTopic(ctx, key, conversationID, storageList); err != nil {
			return err
		}
	}
	return nil
}
func (och *OnlineHistoryRedisConsumerHandler) HandleUserHasReadSeqMessages(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			log.ZPanic(ctx, "HandleUserHasReadSeqMessages Panic", errs.ErrPanic(r))
		}
	}()

	defer och.wg.Done()

	for msg := range och.conversationUserHasReadChan {
		if err := och.msgTransferDatabase.SetHasReadSeqToDB(ctx, msg.conversationID, msg.userHasReadMap); err != nil {
			log.ZWarn(ctx, "set read seq to db error", err, "conversationID", msg.conversationID, "userSeqMap", msg.userHasReadMap)
		}
	}

	log.ZInfo(ctx, "Channel closed, exiting handleUserHasReadSeqMessages")
}
func (och *OnlineHistoryRedisConsumerHandler) Close() {
	close(och.conversationUserHasReadChan)
	och.wg.Wait()
}

func (och *OnlineHistoryRedisConsumerHandler) toPushTopic(ctx context.Context, key, conversationID string, msgs []*ContextMsg) error {
	for _, v := range msgs {
		log.ZDebug(ctx, "push msg to topic", "msg", v.message.String())
		if _, _, err := och.msgTransferDatabase.MsgToPushMQ(v.ctx, key, conversationID, v.message); err != nil {
			log.ZError(ctx, "push msg to topic failed", err,
				"conversationID", conversationID, "serverMsgID", v.message.ServerMsgID)
			return errs.WrapMsg(err, "produce to push topic failed", "conversationID", conversationID)
		}
	}
	return nil
}

func withAggregationCtx(ctx context.Context, values []*ContextMsg) context.Context {
	var allMessageOperationID string
	for i, v := range values {
		if opid := mcontext.GetOperationID(v.ctx); opid != "" {
			if i == 0 {
				allMessageOperationID += opid
			} else {
				allMessageOperationID += "$" + opid
			}
		}
	}
	return mcontext.SetOperationID(ctx, allMessageOperationID)
}

func (och *OnlineHistoryRedisConsumerHandler) Setup(_ sarama.ConsumerGroupSession) error { return nil }
func (och *OnlineHistoryRedisConsumerHandler) Cleanup(_ sarama.ConsumerGroupSession) error {
	return nil
}

// partitionAckState 保存单个 Kafka 分区的确认状态。
// 每个 ConsumeClaim（即每个分区）独享一份，不与其它分区共享任何字段。
type partitionAckState struct {
	mu sync.Mutex
	// msgs 记录本分区尚未确认的消息，offset -> 消息本体，仅用于 MarkMessage。
	msgs map[int64]*sarama.ConsumerMessage
	// results 记录已经处理完成但尚未确认的 offset 结果：true 成功，false 失败。
	results map[int64]bool
	// nextAck 是下一个待确认的 offset，-1 表示尚未收到任何消息。
	nextAck int64
	// markedOffset 是已经 Mark（可提交）的最大 offset，-1 表示尚未确认任何消息。
	markedOffset int64
}

func newPartitionAckState() *partitionAckState {
	return &partitionAckState{msgs: make(map[int64]*sarama.ConsumerMessage), results: make(map[int64]bool), nextAck: -1, markedOffset: -1}
}

func (st *partitionAckState) record(msg *sarama.ConsumerMessage) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.msgs[msg.Offset] = msg
	if st.nextAck < 0 {
		st.nextAck = msg.Offset
	}
}

// ackPrefix 依据一批的分组结果推进"连续成功前缀"。
// 只能从 nextAck 起连续向后确认：跨批次、乱序到达的成功结果都会先缓存，
// 只有当前 nextAck 之前的结果全部成功时才推进；遇到失败立即停止。
// 返回值 blocked=true 表示前缀头部的消息处理失败，调用方应中止本次 claim 以触发重投。
func (st *partitionAckState) ackPrefix(session sarama.ConsumerGroupSession, groups []*batcher.GroupResult[sarama.ConsumerMessage]) (marked int, blocked bool) {
	st.mu.Lock()
	defer st.mu.Unlock()

	for _, g := range groups {
		ok := g.Err == nil
		for _, m := range g.Val {
			st.results[m.Offset] = ok
			if st.nextAck < 0 || m.Offset < st.nextAck {
				st.nextAck = m.Offset
			}
		}
	}
	for {
		ok, exists := st.results[st.nextAck]
		if !exists {
			break
		}
		if !ok {
			blocked = true
			break
		}
		if msg, has := st.msgs[st.nextAck]; has {
			session.MarkMessage(msg, "")
			st.markedOffset = st.nextAck
			marked++
		}
		delete(st.results, st.nextAck)
		delete(st.msgs, st.nextAck)
		st.nextAck++
	}
	if marked > 0 {
		session.Commit()
	}
	return marked, blocked
}

func (och *OnlineHistoryRedisConsumerHandler) ConsumeClaim(session sarama.ConsumerGroupSession,
	claim sarama.ConsumerGroupClaim) error { // a instance in the consumer group
	partition := claim.Partition()
	log.ZDebug(context.Background(), "online new session msg come", "highWaterMarkOffset",
		claim.HighWaterMarkOffset(), "topic", claim.Topic(), "partition", partition)

	st := newPartitionAckState()
	// 每个分区独立一个 batcher：确认状态、错误状态、worker 均不跨分区共享。
	b := batcher.New[sarama.ConsumerMessage](
		batcher.WithSize(size),
		batcher.WithWorker(1),
		batcher.WithInterval(interval),
		batcher.WithDataBuffer(mainDataBuffer),
		batcher.WithSyncWait(true),
		batcher.WithBuffer(subChanBuffer),
	)
	b.Sharding = func(key string) int { return 0 }
	b.Key = func(consumerMessage *sarama.ConsumerMessage) string {
		return string(consumerMessage.Key)
	}
	b.Do = och.do
	results := make(chan *batcher.BatchResult[sarama.ConsumerMessage], 64)
	b.OnComplete = func(result *batcher.BatchResult[sarama.ConsumerMessage]) {
		select {
		case results <- result:
		default:
			// 结果通道满（不应发生），丢弃结果会导致 offset 不推进，交由重投兜底。
			log.ZWarn(context.Background(), "batch result channel full, drop batch result", nil, "partition", partition)
		}
	}
	if err := b.Start(); err != nil {
		return err
	}
	defer b.Close()

	for {
		select {
		case result := <-results:
			marked, blocked := st.ackPrefix(session, result.Groups)
			log.ZInfo(context.Background(), "batch acknowledged", "partition", partition,
				"total", result.TotalCount, "marked", marked, "blocked", blocked)
			if blocked {
				log.ZError(context.Background(), "batch has failed group, stop claim to force redelivery", nil,
					"partition", partition, "markedOffset", st.markedOffset)
				return errs.New("message processing failed in partition, redelivery required", "partition", partition)
			}
		case msg, ok := <-claim.Messages():
			if !ok {
				return nil
			}
			if len(msg.Value) == 0 {
				session.MarkMessage(msg, "")
				continue
			}
			st.record(msg)
			if err := b.Put(context.Background(), msg); err != nil {
				log.ZWarn(context.Background(), "put msg to batcher error", err, "partition", partition)
				return err
			}
		case <-session.Context().Done():
			return nil
		}
	}
}
