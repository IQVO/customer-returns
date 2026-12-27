package kafka

import (
	"context"
	"errors"
	"fmt"
	"time"

	segmentio "github.com/segmentio/kafka-go"

	"github.com/IQVO/customer-returns/internal/adapters/kafka/producerspan"
	"github.com/IQVO/customer-returns/internal/application/outbox"
)

// syncWriterBatchTimeout is the relay writer's BatchTimeout, a bound on how
// long an unfilled batch may wait (kafka-go's default is 1s). With
// syncWriterBatchSize at 1 no write waits for it.
const syncWriterBatchTimeout = 10 * time.Millisecond

// syncWriterBatchSize is 1 because the relay writes one row per WriteMessages
// call, so it can stop at the first failure. A larger batch never fills, and
// each call then waits out the whole BatchTimeout.
const syncWriterBatchSize = 1

// syncWriterRequiredAcks makes every write wait for the broker's
// acknowledgement; kafka-go's default (RequireNone) would let the relay mark
// rows published that the broker never stored.
const syncWriterRequiredAcks = segmentio.RequireAll

// Writer is the subset of *segmentio.Writer RelaySink depends on, so unit
// tests can substitute a fake.
type Writer interface {
	WriteMessages(ctx context.Context, msgs ...segmentio.Message) error
}

// RelaySink writes already-encoded outbox messages to the topic each names.
// Its Writer has NO fixed Topic (kafka-go requires exactly one of
// Writer.Topic / Message.Topic). Settings follow the fleet's sync writer:
// RequireAll acks, a batch size of 1, the Hash balancer on the key (the
// aggregate id, so one aggregate's events stay ordered on one partition) and
// AllowAutoTopicCreation. Constructing it never dials.
type RelaySink struct {
	writer Writer
}

// NewRelaySink constructs a RelaySink over brokers. It does not dial.
func NewRelaySink(brokers []string) *RelaySink {
	return NewRelaySinkWithWriter(&segmentio.Writer{
		Addr:                   segmentio.TCP(brokers...),
		Balancer:               &segmentio.Hash{},
		BatchTimeout:           syncWriterBatchTimeout,
		BatchSize:              syncWriterBatchSize,
		RequiredAcks:           syncWriterRequiredAcks,
		AllowAutoTopicCreation: true,
	})
}

// NewRelaySinkWithWriter constructs a RelaySink over an explicit Writer (a
// fake in tests). The writer must NOT have a Topic set.
func NewRelaySinkWithWriter(w Writer) *RelaySink { return &RelaySink{writer: w} }

// Send writes msgs in one WriteMessages call.
func (s *RelaySink) Send(ctx context.Context, msgs ...outbox.Message) error {
	if len(msgs) == 0 {
		return nil
	}
	out := make([]segmentio.Message, len(msgs))
	ends := make([]func(error), 0, len(msgs))
	for i, m := range msgs {
		if m.Topic == "" {
			endAll(ends, errNoTopic)
			return fmt.Errorf("kafka relay sink: message %d (%s) has no topic", i, m.EventType)
		}
		headers := make([]segmentio.Header, len(m.Headers))
		for j, h := range m.Headers {
			headers[j] = segmentio.Header{Key: h.Key, Value: []byte(h.Value)}
		}
		out[i] = segmentio.Message{Topic: m.Topic, Key: m.Key, Value: m.Value, Headers: headers}
		ends = append(ends, producerspan.Start(producerspan.Stored(ctx, &out[i]), m.Topic, &out[i]))
	}
	err := s.writer.WriteMessages(ctx, out...)
	endAll(ends, err)
	if err != nil {
		return fmt.Errorf("kafka relay sink: write %d message(s): %w", len(out), err)
	}
	return nil
}

// errNoTopic marks the spans of a batch refused before it was written.
var errNoTopic = errors.New("message without a topic")

func endAll(ends []func(error), err error) {
	for _, end := range ends {
		end(err)
	}
}

// Close releases the underlying Kafka writer.
func (s *RelaySink) Close() error {
	if w, ok := s.writer.(*segmentio.Writer); ok {
		return w.Close()
	}
	return nil
}
