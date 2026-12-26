package kafka

import (
	"context"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/IQVO/customer-returns/internal/application/outbox"
)

// Each published message gets a producer span continuing the trace stored in
// the outbox row, and carries that span's context.
func TestRelaySink_OpensAProducerSpanPerMessage(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		otel.SetTracerProvider(noop.NewTracerProvider())
		otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())
	})

	w := &fakeWriter{}
	stored := outbox.Header{Key: "traceparent", Value: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"}
	msg := outbox.Message{Topic: "t", Value: []byte("v"), Headers: []outbox.Header{stored}}
	if err := NewRelaySinkWithWriter(w).Send(context.Background(), msg, msg); err != nil {
		t.Fatal(err)
	}

	spans := rec.Ended()
	if len(spans) != 2 {
		t.Fatalf("spans = %d, want 2", len(spans))
	}
	for i, s := range spans {
		if s.SpanKind() != trace.SpanKindProducer || s.Name() != "t publish" || s.Parent().SpanID().String() != "00f067aa0ba902b7" {
			t.Errorf("span %d = %v %q parent %s", i, s.SpanKind(), s.Name(), s.Parent().SpanID())
		}
		h := w.got[i].Headers
		if len(h) != 1 || !strings.Contains(string(h[0].Value), s.SpanContext().SpanID().String()) {
			t.Errorf("headers %d = %v, want the producer span's traceparent", i, h)
		}
	}
}
