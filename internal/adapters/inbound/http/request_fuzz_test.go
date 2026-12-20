package http

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/IQVO/customer-returns/internal/domain/returnauthorization"
)

// FuzzAuthorizeRequest: any body through the decoder and the request mapper never panics; an accepted request has
// at least one line, as many lines as the body, DROP_OFF unless a method was named, and a pickup window that is
// either absent or complete and exactly the RFC 3339 instants given.
func FuzzAuthorizeRequest(f *testing.F) {
	for _, s := range []string{
		`{"orderId":"ord-1","groupNo":1,"lines":[{"lineNo":1,"unitPriceCents":900}],"reason":"DEFECTIVE"}`,
		`{"lines":[]}`, `{"lines":[{"lineNo":1}],"method":"PICKUP","pickupWindowStart":"2026-11-15T10:00:00Z","pickupWindowEnd":"2026-11-15T12:00:00Z"}`,
		`{"lines":[{"lineNo":1}],"pickupWindowStart":"2026-11-15T10:00:00Z"}`, `{"lines":[{"lineNo":1}],"pickupWindowStart":"x","pickupWindowEnd":"y"}`,
		`{"lines":[{"lineNo":1,"unitPriceCents":9223372036854775807}]}`, ``, `{}}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		r := httptest.NewRequest("POST", "/return-authorizations", strings.NewReader(string(raw)))
		var body authorizeBody
		if err := decodeJSON(r, &body); err != nil {
			return
		}
		req, err := authorizeRequest(body)
		if err != nil {
			return
		}
		if len(req.Lines) == 0 || len(req.Lines) != len(body.Lines) {
			t.Fatalf("%q accepted with %d lines for %d in the body", raw, len(req.Lines), len(body.Lines))
		}
		if body.Method == "" && req.Method != returnauthorization.MethodDropOff {
			t.Fatalf("%q: default method %q, want DROP_OFF", raw, req.Method)
		}
		if req.PickupStart.IsZero() != req.PickupEnd.IsZero() || (body.PickupStart == "") != req.PickupStart.IsZero() {
			t.Fatalf("%q: window %v..%v for %q..%q", raw, req.PickupStart, req.PickupEnd, body.PickupStart, body.PickupEnd)
		}
		if !req.PickupStart.IsZero() {
			if s, e := mustRFC3339(t, body.PickupStart), mustRFC3339(t, body.PickupEnd); !req.PickupStart.Equal(s) || !req.PickupEnd.Equal(e) {
				t.Fatalf("%q: window %v..%v is not the one given", raw, req.PickupStart, req.PickupEnd)
			}
		}
	})
}

func mustRFC3339(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("an accepted window bound %q is not RFC 3339: %v", s, err)
	}
	return v
}

// FuzzListCursorHTTP: any cursor query value never panics; an accepted cursor has a bar and an RFC 3339 instant
// before it, and the id is everything after the first bar; an absent cursor is page one.
func FuzzListCursorHTTP(f *testing.F) {
	for _, s := range []string{"", "x", "|", "2026-11-14T10:00:00Z|ret-1", "2026-11-14T10:00:00Z|", "2026-11-14T10:00:00Z|a|b", "nope|ret-1"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		r := httptest.NewRequest("GET", "/return-authorizations?"+url.Values{"cursor": {raw}}.Encode(), nil)
		at, id, err := listCursor(r)
		if raw == "" {
			if err != nil || !at.IsZero() || id != "" {
				t.Fatalf("no cursor gave %v %q %v", at, id, err)
			}
			return
		}
		if err != nil {
			return
		}
		bar := strings.Index(raw, "|")
		if bar < 0 || string(id) != raw[bar+1:] {
			t.Fatalf("cursor %q accepted as %v %q", raw, at, id)
		}
		if _, perr := time.Parse(time.RFC3339Nano, raw[:bar]); perr != nil {
			t.Fatalf("cursor %q accepted with a non-instant", raw)
		}
	})
}
