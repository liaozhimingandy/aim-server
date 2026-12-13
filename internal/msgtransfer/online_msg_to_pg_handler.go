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
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/IBM/sarama"
	pbmsg "github.com/aim-im/aim-protocol/msg"
	"github.com/aim-im/aim-server/v3/pkg/common/config"
	"github.com/aim-im/aim-server/v3/pkg/common/prommetrics"
	"github.com/aim-im/aim-server/v3/pkg/common/storage/controller"
	"github.com/aim-im/aim-server/v3/pkg/common/storage/kafka"
	"github.com/aim-im/aim-tools/log"
	"google.golang.org/protobuf/proto"
)

// pgWriteMaxRetry 是单条消息写入 PostgreSQL 的最多尝试次数。
// 超过后不再 Mark offset，而是中止本次 ConsumeClaim，由消费组重新投递（至少一次语义）。
const pgWriteMaxRetry = 3

// pgWriteRetryBackoff 是重试间隔基数，实际间隔为 attempt * backoff。
const pgWriteRetryBackoff = 300 * time.Millisecond

// dlqWriteMaxRetry 是毒消息写入死信队列的最多尝试次数。
const dlqWriteMaxRetry = 3

type OnlineHistoryPGConsumerHandler struct {
	historyConsumerGroup *kafka.MConsumerGroup
	msgTransferDatabase  controller.MsgTransferDatabase

	kafkaConf   *config.Kafka
	dlqTopic    string
	dlqOnce     sync.Once
	dlqProducer sarama.SyncProducer
	dlqErr      error
}

func NewOnlineHistoryPGConsumerHandler(kafkaConf *config.Kafka, database controller.MsgTransferDatabase) (*OnlineHistoryPGConsumerHandler, error) {
	historyConsumerGroup, err := kafka.NewMConsumerGroup(kafkaConf.Build(), kafkaConf.ToPGGroupID, []string{kafkaConf.ToPGTopic}, true)
	if err != nil {
		return nil, err
	}

	mc := &OnlineHistoryPGConsumerHandler{
		historyConsumerGroup: historyConsumerGroup,
		msgTransferDatabase:  database,
		kafkaConf:            kafkaConf,
		dlqTopic:             resolveDLQTopic(kafkaConf),
	}
	return mc, nil
}

// resolveDLQTopic 返回死信队列 topic；未单独配置时退化为 "<toPGTopic>.dlq"。
func resolveDLQTopic(kafkaConf *config.Kafka) string {
	if kafkaConf.ToDLQTopic != "" {
		return kafkaConf.ToDLQTopic
	}
	return kafkaConf.ToPGTopic + ".dlq"
}

// ensureDLQProducer 懒加载死信生产者，避免正常路径为 DLQ 付出额外连接成本。
func (mc *OnlineHistoryPGConsumerHandler) ensureDLQProducer() error {
	mc.dlqOnce.Do(func() {
		conf := mc.kafkaConf.Build()
		saramaConf, err := kafka.BuildProducerConfig(*conf)
		if err != nil {
			mc.dlqErr = err
			return
		}
		producer, err := kafka.NewProducer(saramaConf, conf.Addr)
		if err != nil {
			mc.dlqErr = err
			return
		}
		mc.dlqProducer = producer
	})
	return mc.dlqErr
}

// sendToDLQ 把无法处理的原消息写入死信队列，并附带来源与原因元信息。
// 返回 error 表示投递失败，调用方必须保持 offset 未提交，避免消息被静默丢弃。
func (mc *OnlineHistoryPGConsumerHandler) sendToDLQ(ctx context.Context, cMsg *sarama.ConsumerMessage, reason string) error {
	if mc.dlqTopic == "" {
		return fmt.Errorf("dlq topic is empty, cannot route poison message")
	}
	if err := mc.ensureDLQProducer(); err != nil {
		return fmt.Errorf("init dlq producer: %w", err)
	}
	pMsg := &sarama.ProducerMessage{
		Topic:     mc.dlqTopic,
		Key:       sarama.ByteEncoder(cMsg.Key),
		Value:     sarama.ByteEncoder(cMsg.Value),
		Timestamp: cMsg.Timestamp,
		Headers: []sarama.RecordHeader{
			{Key: []byte("dlq-reason"), Value: []byte(reason)},
			{Key: []byte("origin-topic"), Value: []byte(cMsg.Topic)},
			{Key: []byte("origin-partition"), Value: []byte(fmt.Sprintf("%d", cMsg.Partition))},
			{Key: []byte("origin-offset"), Value: []byte(fmt.Sprintf("%d", cMsg.Offset))},
		},
	}
	var lastErr error
	for attempt := 1; attempt <= dlqWriteMaxRetry; attempt++ {
		_, _, lastErr = mc.dlqProducer.SendMessage(pMsg)
		if lastErr == nil {
			return nil
		}
		log.ZWarn(ctx, "send poison message to dlq failed, will retry", lastErr,
			"attempt", attempt, "maxAttempt", dlqWriteMaxRetry, "topic", mc.dlqTopic,
			"offset", cMsg.Offset, "partition", cMsg.Partition)
		if attempt < dlqWriteMaxRetry {
			time.Sleep(time.Duration(attempt) * pgWriteRetryBackoff)
		}
	}
	return fmt.Errorf("send poison message to dlq %s failed after %d attempts: %w", mc.dlqTopic, dlqWriteMaxRetry, lastErr)
}

// isMsgSeqInvalid 判断错误是否属于"数据本身非法"（批内 Seq 不连续）。
// 这类错误重试不会成功，应作为毒消息跳过并记录，避免永久阻塞分区。
func isMsgSeqInvalid(err error) bool {
	return err != nil && strings.Contains(err.Error(), "seq is invalid")
}

// handleChatWs2Mongo 处理单条 toMongo 消息。
// poison=true 表示消息无法通过重试修好，应跳过并提交 offset；
// err!=nil 表示基础设施类失败，调用方不得 Mark offset，必须中止消费让消息重投。
func (mc *OnlineHistoryPGConsumerHandler) handleChatWs2Mongo(ctx context.Context, cMsg *sarama.ConsumerMessage, key string) (poison bool, err error) {
	msg := cMsg.Value
	msgFromMQ := pbmsg.MsgDataToMongoByMQ{}
	if uerr := proto.Unmarshal(msg, &msgFromMQ); uerr != nil {
		log.ZError(ctx, "unmarshall failed", uerr, "key", key, "len", len(msg))
		if dlqErr := mc.sendToDLQ(ctx, cMsg, "unmarshal failed: "+uerr.Error()); dlqErr != nil {
			return true, dlqErr
		}
		prommetrics.MsgTransferPoisonCounter.Inc()
		return true, nil
	}
	if len(msgFromMQ.MsgData) == 0 {
		log.ZError(ctx, "msgFromMQ.MsgData is empty", nil, "cMsg", cMsg)
		if dlqErr := mc.sendToDLQ(ctx, cMsg, "empty msg data"); dlqErr != nil {
			return true, dlqErr
		}
		prommetrics.MsgTransferPoisonCounter.Inc()
		return true, nil
	}
	log.ZDebug(ctx, "pg consumer recv msg", "msgs", msgFromMQ.String())

	var lastErr error
	for attempt := 1; attempt <= pgWriteMaxRetry; attempt++ {
		lastErr = mc.msgTransferDatabase.BatchInsertChat2DB(ctx, msgFromMQ.ConversationID, msgFromMQ.MsgData, msgFromMQ.LastSeq)
		if lastErr == nil {
			mc.msgTransferDatabase.MarkMsgIdempotencyPersisted(ctx, msgFromMQ.ConversationID, msgFromMQ.MsgData)
			prommetrics.MsgInsertPGSuccessCounter.Inc()
			return false, nil
		}
		if isMsgSeqInvalid(lastErr) {
			log.ZError(ctx, "poison message: invalid seq block, routing to dlq", lastErr,
				"conversationID", msgFromMQ.ConversationID, "offset", cMsg.Offset, "partition", cMsg.Partition)
			if dlqErr := mc.sendToDLQ(ctx, cMsg, "invalid seq block: "+lastErr.Error()); dlqErr != nil {
				return true, dlqErr
			}
			prommetrics.MsgTransferPoisonCounter.Inc()
			return true, nil
		}
		log.ZWarn(ctx, "batch insert to pg failed, will retry", lastErr,
			"attempt", attempt, "maxAttempt", pgWriteMaxRetry,
			"conversationID", msgFromMQ.ConversationID, "offset", cMsg.Offset, "partition", cMsg.Partition)
		if attempt < pgWriteMaxRetry {
			time.Sleep(time.Duration(attempt) * pgWriteRetryBackoff)
		}
	}
	prommetrics.MsgInsertPGFailedCounter.Inc()
	return false, fmt.Errorf("insert %d msgs of conversation %s into pg failed after %d attempts: %w",
		len(msgFromMQ.MsgData), msgFromMQ.ConversationID, pgWriteMaxRetry, lastErr)
}

func (*OnlineHistoryPGConsumerHandler) Setup(_ sarama.ConsumerGroupSession) error { return nil }

func (mc *OnlineHistoryPGConsumerHandler) Cleanup(_ sarama.ConsumerGroupSession) error {
	if mc.dlqProducer != nil {
		return mc.dlqProducer.Close()
	}
	return nil
}

func (mc *OnlineHistoryPGConsumerHandler) ConsumeClaim(sess sarama.ConsumerGroupSession, claim sarama.ConsumerGroupClaim) error { // an instance in the consumer group
	log.ZDebug(context.Background(), "online new session msg come", "highWaterMarkOffset",
		claim.HighWaterMarkOffset(), "topic", claim.Topic(), "partition", claim.Partition())
	for msg := range claim.Messages() {
		ctx := mc.historyConsumerGroup.GetContextFromMsg(msg)
		if len(msg.Value) == 0 {
			log.ZError(ctx, "pg msg get from kafka but is nil", nil, "conversationID", msg.Key)
			sess.MarkMessage(msg, "")
			continue
		}
		poison, err := mc.handleChatWs2Mongo(ctx, msg, string(msg.Key))
		if err != nil {
			// 不 Mark：该 offset 保持未提交，中止本次 claim 触发重投（至少一次语义）。
			log.ZError(ctx, "pg write failed, aborting claim to force redelivery", err,
				"offset", msg.Offset, "partition", msg.Partition, "topic", msg.Topic)
			return err
		}
		if poison {
			log.ZWarn(ctx, "poison message skipped", nil,
				"offset", msg.Offset, "partition", msg.Partition, "conversationID", string(msg.Key))
		}
		sess.MarkMessage(msg, "")
	}
	return nil
}
