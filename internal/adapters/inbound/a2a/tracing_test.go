package a2a

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"
)

// A client-chosen skill id never names a span and the failure is recorded
// without quoting it.
func TestSkillSpanNamesAreBounded(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(noop.NewTracerProvider()) })
	const secret = "quoted-client-input"

	msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewDataPart(map[string]any{"skill": secret}))
	answer(context.Background(), Deps{}, &a2asrv.ExecutorContext{Message: msg})

	spans := rec.Ended()
	if len(spans) != 1 || spans[0].Name() != "a2a.skill unknown" || spans[0].Status().Code != codes.Error {
		t.Fatalf("spans = %v, want one failed \"a2a.skill unknown\"", spans)
	}
	if dump := fmt.Sprint(spans[0].Status().Description, spans[0].Attributes()); strings.Contains(dump, secret) {
		t.Errorf("span quotes client input: %s", dump)
	}
}
