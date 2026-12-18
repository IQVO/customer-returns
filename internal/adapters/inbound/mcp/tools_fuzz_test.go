package mcp_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/IQVO/customer-returns/internal/domain/returnauthorization"
)

func fuzzToolText(res *sdk.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// FuzzToolArgumentsReturns: ANY identifier, cursor or limit given to the two read tools returns a tool result and
// never a protocol error or an internal-error: either the seeded authorization or validation-failed / not-found.
// The in-memory store never fails, so an internal error would mean a client value broke a dependency. A read
// never changes what it reads and never raises an event.
func FuzzToolArgumentsReturns(f *testing.F) {
	for _, s := range []string{"", " ", "ret-0001", "ord-1", "a\x00b", strings.Repeat("x", 129), "\xff\xfe", "../etc", "2026-11-14T10:00:00Z|ret-0001", "|"} {
		f.Add(s, s, 20)
	}
	f.Add("ret-0001", "ord-1", -1)
	f.Add("ret-0001", "ord-1", 1000)
	f.Fuzz(func(t *testing.T, id, cursor string, limit int) {
		h := newHarness(t)
		seeded := h.seedReturn(t, "ord-1", returnauthorization.NearestReturnsCenter)
		before, err := h.svc.GetReturnAuthorization(context.Background(), seeded)
		if err != nil {
			t.Fatalf("seed: %v", err)
		}
		events := len(h.store.Events())
		calls := []struct {
			tool string
			args map[string]any
		}{
			{"get_return_authorization", map[string]any{"authorizationId": id}},
			{"list_return_authorizations", map[string]any{"orderId": id, "cursor": cursor, "limit": limit}},
		}
		for _, c := range calls {
			res, err := h.session.CallTool(context.Background(), &sdk.CallToolParams{Name: c.tool, Arguments: c.args})
			if err != nil {
				t.Fatalf("%s(%v): protocol error %v", c.tool, c.args, err)
			}
			if !res.IsError {
				continue
			}
			if got := fuzzToolText(res); !strings.HasPrefix(got, "validation-failed: ") && !strings.HasPrefix(got, "not-found: ") {
				t.Fatalf("%s(%v): error text %q is neither validation-failed nor not-found", c.tool, c.args, got)
			}
		}
		after, err := h.svc.GetReturnAuthorization(context.Background(), seeded)
		if err != nil || after.Version != before.Version || after.State != before.State || len(h.store.Events()) != events {
			t.Fatalf("a read changed the authorization or the outbox: %+v -> %+v (%v), %d -> %d events", before, after, err, events, len(h.store.Events()))
		}
	})
}

// FuzzToolRawArguments: arbitrary JSON as the arguments of either tool never panics the server; a tool-level error
// is never an internal-error.
func FuzzToolRawArguments(f *testing.F) {
	for _, s := range []string{``, `{}`, `null`, `[]`, `{"authorizationId":"ret-0001"}`, `{"orderId":"ord-1","limit":"x"}`, `{"orderId":"ord-1","limit":1e999}`, `{"authorizationId":1}`} {
		f.Add(uint8(0), []byte(s))
		f.Add(uint8(1), []byte(s))
	}
	f.Fuzz(func(t *testing.T, which uint8, raw []byte) {
		if !json.Valid(raw) {
			t.Skip()
		}
		h := newHarness(t)
		h.seedReturn(t, "ord-1", returnauthorization.NearestReturnsCenter)
		tool := []string{"get_return_authorization", "list_return_authorizations"}[int(which)%2]
		res, err := h.session.CallTool(context.Background(), &sdk.CallToolParams{Name: tool, Arguments: json.RawMessage(raw)})
		if err != nil {
			return // the SDK refused arguments that do not match the tool's input schema: a protocol answer, not a crash
		}
		if res.IsError && strings.HasPrefix(fuzzToolText(res), "internal-error") {
			t.Fatalf("%s(%s): internal-error", tool, raw)
		}
	})
}
