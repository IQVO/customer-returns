package kafka_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	kafkago "github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	kafkaconsumer "github.com/IQVO/customer-returns/internal/adapters/inbound/kafka"
	"github.com/IQVO/customer-returns/internal/adapters/outbound/telemetry"
)

const secret = "quoted-payload-value"

type dlqRecorder struct{ msgs []kafkago.Message }

func (d *dlqRecorder) WriteMessages(_ context.Context, msgs ...kafkago.Message) error {
	d.msgs = append(d.msgs, msgs...)
	return nil
}
func (d *dlqRecorder) Close() error { return nil }

func recordSpans(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		otel.SetTracerProvider(noop.NewTracerProvider())
		otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())
	})
	return rec
}

func header(msg kafkago.Message, key string) (values []string) {
	for _, h := range msg.Headers {
		if h.Key == key {
			values = append(values, string(h.Value))
		}
	}
	return values
}

func spanDump(spans []sdktrace.ReadOnlySpan) string {
	var b strings.Builder
	for _, s := range spans {
		fmt.Fprint(&b, s.Name(), s.Status().Description, s.Events(), s.Attributes())
	}
	return b.String()
}

// A payload that cannot be decoded is quoted by the SDK's own error; none of it
// may reach the log, the spans or x-dlq-error. The failed attempt's log lines
// and the dead-letter publish join the consume trace.
func TestPoisonPayloadIsNeverQuotedAndStaysInItsTrace(t *testing.T) {
	handlers := kafkaconsumer.NewTopologyConsumer([]string{"localhost:1"}, "g", nil, nil).Handlers
	orders := kafkaconsumer.NewOrderConsumer([]string{"localhost:1"}, "g", nil, nil).Handlers
	for name, tc := range map[string]struct {
		handlers map[string]kafkaconsumer.HandlerFunc
		value    []byte
		reason   string
	}{
		"wrong type": {handlers, event("e1", "com.retailnetwork.logistics.node-topology.node.NodeRegistered", "n", map[string]any{"nodeId": 5, "nodeType": secret}), `\"nodeId\"`},
		"bad time":   {orders, event("e2", "com.retailnetwork.commerce.customer-ordering.customerorder.CustomerOrderPlaced", "o", map[string]any{"placedAt": secret}), "invalid timestamp"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := recordSpans(t)
			var logs bytes.Buffer
			dlq := &dlqRecorder{}
			c := &kafkaconsumer.Consumer{
				Name: "probe", Topic: "t", Handlers: tc.handlers, DLQ: dlq, Retry: fastRetry,
				Logger: slog.New(telemetry.WithTraceContext(slog.NewJSONHandler(&logs, nil))),
			}
			reader := newFakeReader(tc.value)
			reader.msgs[0].Headers = []kafkago.Header{{Key: "traceparent", Value: []byte(publisherTraceparent)}}
			_ = runUntilCommits(t, c, reader, 1)

			if len(dlq.msgs) != 1 {
				t.Fatalf("dead letters = %d, want 1", len(dlq.msgs))
			}
			reason := strings.Join(header(dlq.msgs[0], "x-dlq-error"), "")
			for where, text := range map[string]string{"log": logs.String(), "spans": spanDump(rec.Ended()), "x-dlq-error": reason} {
				if strings.Contains(text, secret) {
					t.Errorf("%s quotes the payload: %s", where, text)
				}
			}
			if !strings.Contains(logs.String(), tc.reason) {
				t.Errorf("log does not say why (%s): %s", tc.reason, logs.String())
			}
			assertEveryLineInTheTrace(t, logs.String())
			assertDeadLetterSpan(t, rec.Ended(), dlq.msgs[0])
		})
	}
}

func assertEveryLineInTheTrace(t *testing.T, logs string) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		if !strings.Contains(line, `"trace_id":"4bf92f3577b34da6a3ce929d0e0e4736"`) {
			t.Errorf("log line outside the trace: %s", line)
		}
	}
}

func assertDeadLetterSpan(t *testing.T, spans []sdktrace.ReadOnlySpan, msg kafkago.Message) {
	t.Helper()
	byKind := map[trace.SpanKind]sdktrace.ReadOnlySpan{}
	for _, s := range spans {
		byKind[s.SpanKind()] = s
	}
	consume, publish := byKind[trace.SpanKindConsumer], byKind[trace.SpanKindProducer]
	if consume == nil || publish == nil || publish.Parent().SpanID() != consume.SpanContext().SpanID() {
		t.Fatalf("want a dead-letter producer span under the consume span, got %v", spans)
	}
	got := header(msg, "traceparent")
	if len(got) != 1 || !strings.Contains(got[0], publish.SpanContext().SpanID().String()) {
		t.Errorf("traceparent = %v, want the producer span's only", got)
	}
}

func TestAnalyticsPoisonIsNeverQuoted(t *testing.T) {
	rec := recordSpans(t)
	var logs bytes.Buffer
	dlq := &dlqRecorder{}
	c := kafkaconsumer.NewAnalyticsConsumer([]string{"localhost:1"}, kafkaconsumer.OwnEventsTopic, kafkaconsumer.AnalyticsDLQTopic, "g", nil,
		slog.New(slog.NewJSONHandler(&logs, nil)))
	c.DLQ = dlq
	const typ = "com.retailnetwork.commerce.customer-returns.returnauthorization.ReturnAuthorized"
	for _, data := range []map[string]any{{"authorizedAt": secret}, {"authorizationId": secret}} {
		if err := c.HandleMessage(context.Background(), kafkago.Message{Value: event("e1", typ, "ret-1", data)}); err != nil {
			t.Fatal(err)
		}
	}
	if len(dlq.msgs) != 2 {
		t.Fatalf("dead letters = %d, want 2", len(dlq.msgs))
	}
	text := logs.String() + spanDump(rec.Ended())
	for _, m := range dlq.msgs {
		text += strings.Join(header(m, "x-dlq-error"), "")
	}
	if strings.Contains(text, secret) {
		t.Errorf("payload quoted: %s", text)
	}
}
