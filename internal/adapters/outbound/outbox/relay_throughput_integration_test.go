//go:build integration

package outbox_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	outboundkafka "github.com/IQVO/customer-returns/internal/adapters/outbound/kafka"
	relay "github.com/IQVO/customer-returns/internal/adapters/outbound/outbox"
	"github.com/IQVO/customer-returns/internal/adapters/outbound/postgres"
	"github.com/IQVO/customer-returns/internal/testing/kafkatest"
	"github.com/IQVO/customer-returns/internal/testing/pgtest"
)

// The relay sends one message per WriteMessages call (that is what keeps the
// stop-at-first-failure order), so the production writer must not linger on a
// batch that will never fill: with kafka-go's 1s default BatchTimeout the
// backlog drains at one event per second.
func TestRelayDrainsABacklogThroughTheProductionWriter(t *testing.T) {
	const rows = 50
	ctx := context.Background()
	pool := pgtest.NewPool(t)
	topic := kafkatest.Topic(t, "relay-throughput")
	for i := range rows {
		pgtest.InsertOutboxRow(t, pool, "Stub", fmt.Sprintf("key-%d", i))
	}
	if _, err := pool.Exec(ctx, `UPDATE outbox_events SET topic = $1`, topic); err != nil {
		t.Fatal(err)
	}
	sink := outboundkafka.NewRelaySink(kafkatest.Brokers(t))
	t.Cleanup(func() { _ = sink.Close() })
	r := relay.NewRelay(postgres.NewOutboxRepo(pool), sink, nil)

	start := time.Now()
	n, err := r.RelayOnce(ctx)
	took := time.Since(start)

	if err != nil || n != rows {
		t.Fatalf("published %d of %d: %v", n, rows, err)
	}
	t.Logf("published %d rows in %s (%.1f events/s)", n, took, float64(n)/took.Seconds())
	if took > 10*time.Second {
		t.Fatalf("draining %d rows took %s, want under 10s", rows, took)
	}
	kafkatest.ReadN(t, topic, rows, 30*time.Second)
}
