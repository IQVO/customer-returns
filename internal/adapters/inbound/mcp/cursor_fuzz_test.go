package mcp

import (
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// FuzzListCursor: any cursor string never panics; "" is page one; an accepted cursor is "<RFC 3339 instant>|<id>"
// with a non-empty id and the id is everything after the first bar; a refusal is a validation-failed tool error.
func FuzzListCursor(f *testing.F) {
	for _, s := range []string{"", "x", "|", "2026-11-14T10:00:00Z|ret-1", "2026-11-14T10:00:00Z|", "2026-11-14T10:00:00.123456789Z|a|b", "nope|ret-1", "2026-11-14|ret-1"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		at, id, err := listCursor(raw)
		switch {
		case raw == "":
			if err != nil || !at.IsZero() || id != "" {
				t.Fatalf("the empty cursor gave %v %q %v", at, id, err)
			}
		case err != nil:
			if !strings.HasPrefix(err.Error(), "validation-failed: ") {
				t.Fatalf("cursor %q: %v is not a validation-failed tool error", raw, err)
			}
		default:
			bar := strings.Index(raw, "|")
			if bar < 0 || id == "" || string(id) != raw[bar+1:] {
				t.Fatalf("cursor %q accepted as %v %q", raw, at, id)
			}
			if _, perr := time.Parse(time.RFC3339Nano, raw[:bar]); perr != nil {
				t.Fatalf("cursor %q accepted with a non-instant %q", raw, raw[:bar])
			}
		}
	})
}

// TestListCursorRoundTripProp: the cursor the list use case emits (instant in RFC 3339 nano UTC, a bar, the id)
// decodes back to the same instant and id, ids with bars and unicode included.
func TestListCursorRoundTripProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		at := time.Unix(rapid.Int64Range(0, 4102444800).Draw(rt, "sec"), rapid.Int64Range(0, 999999999).Draw(rt, "nsec")).UTC()
		id := rapid.StringN(1, 40, -1).Draw(rt, "id")
		gotAt, gotID, err := listCursor(at.Format(time.RFC3339Nano) + "|" + id)
		if err != nil || !gotAt.Equal(at) || string(gotID) != id {
			rt.Fatalf("round trip of %v %q gave %v %q %v", at, id, gotAt, gotID, err)
		}
	})
}
