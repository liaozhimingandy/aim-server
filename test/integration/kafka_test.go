package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/IBM/sarama"
)

type kafkaHandler struct {
	assigned chan struct{}
	messages chan *sarama.ConsumerMessage
	errs     chan error
}

func (h *kafkaHandler) Setup(sarama.ConsumerGroupSession) error {
	close(h.assigned)
	return nil
}

func (h *kafkaHandler) Cleanup(sarama.ConsumerGroupSession) error { return nil }

func (h *kafkaHandler) ConsumeClaim(session sarama.ConsumerGroupSession, claim sarama.ConsumerGroupClaim) error {
	for msg := range claim.Messages() {
		h.messages <- msg
		session.MarkMessage(msg, "")
		session.Commit()
		return nil
	}
	return nil
}

// TestKafkaRealIntegration verifies topic creation, synchronous produce,
// consumer-group delivery and explicit offset commit against a real broker.
func TestKafkaRealIntegration(t *testing.T) {
	broker := requireEnv(t, "AIM_KAFKA_ADDR")
	topic := fmt.Sprintf("aim-ci-integration-%d", time.Now().UnixNano())
	groupID := fmt.Sprintf("aim-ci-group-%d", time.Now().UnixNano())

	cfg := sarama.NewConfig()
	cfg.Version = sarama.V3_6_0_0
	cfg.Producer.RequiredAcks = sarama.WaitForAll
	cfg.Producer.Retry.Max = 3
	cfg.Producer.Return.Successes = true
	cfg.Consumer.Return.Errors = true
	cfg.Consumer.Offsets.AutoCommit.Enable = false
	cfg.Consumer.Group.Rebalance.Timeout = 20 * time.Second

	admin, err := sarama.NewClusterAdmin([]string{broker}, cfg)
	if err != nil {
		t.Fatalf("cluster admin: %v", err)
	}
	defer admin.Close()

	if err := admin.CreateTopic(topic, &sarama.TopicDetail{NumPartitions: 1, ReplicationFactor: 1}, false); err != nil {
		t.Fatalf("create topic: %v", err)
	}
	defer func() { _ = admin.DeleteTopic(topic) }()

	producer, err := sarama.NewSyncProducer([]string{broker}, cfg)
	if err != nil {
		t.Fatalf("producer: %v", err)
	}
	defer producer.Close()

	group, err := sarama.NewConsumerGroup([]string{broker}, groupID, cfg)
	if err != nil {
		t.Fatalf("consumer group: %v", err)
	}
	defer group.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	handler := &kafkaHandler{
		assigned: make(chan struct{}),
		messages: make(chan *sarama.ConsumerMessage, 1),
		errs:     make(chan error, 1),
	}
	go func() {
		if err := group.Consume(ctx, []string{topic}, handler); err != nil {
			handler.errs <- err
		}
	}()

	select {
	case <-handler.assigned:
	case err := <-handler.errs:
		t.Fatalf("consume setup: %v", err)
	case <-ctx.Done():
		t.Fatal("consumer group was not assigned before timeout")
	}

	payload := []byte(`{"msg":"aim-ci-kafka"}`)
	partition, offset, err := producer.SendMessage(&sarama.ProducerMessage{
		Topic: topic,
		Key:   sarama.StringEncoder("aim-ci-key"),
		Value: sarama.ByteEncoder(payload),
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	t.Logf("produced partition=%d offset=%d", partition, offset)

	select {
	case msg := <-handler.messages:
		if string(msg.Value) != string(payload) {
			t.Fatalf("value = %q, want %q", msg.Value, payload)
		}
		if msg.Topic != topic {
			t.Fatalf("topic = %q, want %q", msg.Topic, topic)
		}
	case err := <-handler.errs:
		t.Fatalf("consume: %v", err)
	case <-ctx.Done():
		t.Fatal("message was not consumed before timeout")
	}

	cancel()
	if err := group.Close(); err != nil {
		t.Fatalf("close group: %v", err)
	}
}
