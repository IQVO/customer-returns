package a2a

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"

	"github.com/IQVO/customer-returns/internal/application/views"
	"github.com/IQVO/customer-returns/internal/domain/returnauthorization"
)

// fuzzReads is a never-failing read side: every id exists.
type fuzzReads struct{}

func (fuzzReads) GetReturnAuthorization(_ context.Context, id returnauthorization.ID) (views.ReturnAuthorization, error) {
	at := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	return views.ReturnAuthorization{
		AuthorizationID: id, OrderID: "ord-1", GroupNo: 1, Reason: returnauthorization.ReasonOther,
		Disposition: returnauthorization.NearestReturnsCenter, Method: returnauthorization.MethodDropOff,
		State: returnauthorization.StateAuthorized, DestinationNodeID: "node-rc-1", TrackingNumbers: []string{},
		Lines:        []views.Line{{LineNo: 1, CatalogItemID: "sku-1", Quantity: 1}},
		AuthorizedAt: at, ExpiresAt: at.Add(returnauthorization.ReturnAuthorizationTTL), Version: 1,
	}, nil
}

// FuzzSkillRequest: any first-part JSON (a data part or a text part) is answered, never raised: the answer is
// exactly one of a result or a 400 problem (with never-failing reads there is no 404, 422 or 500), a skill that is
// not offered is "unknown-skill", and a result is for the trimmed, non-blank id of the request.
func FuzzSkillRequest(f *testing.F) {
	for _, s := range []string{
		`{"skill":"get_return_authorization","arguments":{"authorizationId":"ret-1"}}`,
		`{"skill":"get_return_authorization","arguments":{"authorizationId":"  ret-1 "}}`,
		`{"skill":"get_return_authorization","arguments":{"authorizationId":" "}}`,
		`{"skill":"get_return_authorization"}`, `{"skill":"nope"}`, `{"skill":"get_return_authorization","arguments":{"authorizationId":"a","extra":1}}`,
		`{}`, ``, `{"skill":"get_return_authorization","arguments":null}`, `{"skill":"get_return_authorization","arguments":{"authorizationId":"a"}}}`, `[`,
	} {
		f.Add([]byte(s))
	}
	deps := Deps{Reads: fuzzReads{}}
	f.Fuzz(func(t *testing.T, raw []byte) {
		parts := []*a2a.Part{a2a.NewTextPart(string(raw))}
		var v any
		if json.Unmarshal(raw, &v) == nil {
			parts = append(parts, a2a.NewDataPart(v))
		}
		for _, part := range parts {
			checkSkillAnswer(t, deps, raw, part)
		}
	})
}

func checkSkillAnswer(t *testing.T, deps Deps, raw []byte, part *a2a.Part) {
	t.Helper()
	ec := &a2asrv.ExecutorContext{Message: a2a.NewMessage(a2a.MessageRoleUser, part)}
	req, p := parseSkillRequest(ec)
	var dto skillDTO
	if p == nil {
		dto, p = run(context.Background(), deps, req)
	}
	if p == nil {
		checkSkillResult(t, raw, req, dto)
		return
	}
	if p.Status != 400 || p.Type == "" || p.Detail == "" {
		t.Fatalf("request %q answered with problem %+v, want a 400 with a type and a detail", raw, p)
	}
	if req.Skill != "" && req.Skill != skillGetReturnAuthorization && p.Type != "unknown-skill" {
		t.Fatalf("skill %q is not offered but the problem is %q", req.Skill, p.Type)
	}
}

// checkSkillResult: a result is for the trimmed, non-blank id of arguments that decode, and encodes.
func checkSkillResult(t *testing.T, raw []byte, req skillRequest, dto skillDTO) {
	t.Helper()
	var args getReturnAuthorizationArgs
	if err := decodeStrict(req.Arguments, &args); err != nil || dto.Authorization == nil || dto.Summary() == "" {
		t.Fatalf("request %q answered %+v (arguments decode: %v)", raw, dto, err)
	}
	if id := strings.TrimSpace(args.AuthorizationID); id == "" || dto.Authorization.AuthorizationID != id {
		t.Fatalf("request %q answered for %q, want the trimmed non-blank id %q", raw, dto.Authorization.AuthorizationID, id)
	}
	if _, err := json.Marshal(dto); err != nil {
		t.Fatalf("result does not encode: %v", err)
	}
}
