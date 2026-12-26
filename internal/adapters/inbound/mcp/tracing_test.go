package mcp_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"
)

// Every tools/call gets one span; a failed one is marked without quoting the
// client's input, and an unregistered tool name never names a span.
func TestToolCallsAreTraced(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(noop.NewTracerProvider()) })
	h := newHarness(t)
	const secret = "quoted-client-input"

	for _, name := range []string{"get_return_authorization", secret} {
		_, _ = h.session.CallTool(context.Background(), &sdk.CallToolParams{Name: name, Arguments: map[string]any{"authorizationId": secret}})
	}

	var names []string
	for _, s := range rec.Ended() {
		if !strings.HasPrefix(s.Name(), "mcp.tool ") {
			continue
		}
		names = append(names, s.Name())
		if s.Status().Code != codes.Error {
			t.Errorf("%s: status %v, want error", s.Name(), s.Status().Code)
		}
		if dump := fmt.Sprint(s.Status().Description, s.Events(), s.Attributes()); strings.Contains(dump, secret) {
			t.Errorf("span quotes client input: %s", dump)
		}
	}
	want := []string{"mcp.tool get_return_authorization", "mcp.tool unknown"}
	if fmt.Sprint(names) != fmt.Sprint(want) {
		t.Fatalf("spans = %v, want %v", names, want)
	}
}
