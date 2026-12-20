package usecases_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/IQVO/customer-returns/internal/application/requests"
	"github.com/IQVO/customer-returns/internal/domain/returnauthorization"
)

// TestOutcomeFactKeepsEveryLineOfAnItemSubmittedTwice is the shrunk counterexample of TestServiceModelProp
// (outcome fault "repeated-over"): one item graded on two lines, the first within the authorized quantity,
// the second beyond it. The authorization completes with the first line, and the outcome fact (the audit
// trail of ADR 0003: every submitted line, the unexpected ones flagged) must keep BOTH lines. It used to
// match the unexpected lines by catalog item only, so the restocked line vanished from the fact.
func TestOutcomeFactKeepsEveryLineOfAnItemSubmittedTwice(t *testing.T) {
	f := newFixture(t)
	f.placeOrder(t, "ord-1")
	v := f.authorize(t, "ord-1", 1, 2000) // sku-100, quantity 2, to the returns centre
	lines := []requests.OutcomeLine{
		{CatalogItemID: "sku-100", QtyRestockable: 1},
		{CatalogItemID: "sku-100", QtyRestockable: 3},
	}
	if err := f.svc.OnOutcomeSubmitted(context.Background(), "evt-out-1", requests.OutcomeSubmitted{
		AuthorizationID: v.AuthorizationID, NodeID: "node-rc-1", ReceivedAt: t0, Lines: lines,
	}); err != nil {
		t.Fatalf("OnOutcomeSubmitted: %v", err)
	}
	got, err := f.svc.GetReturnAuthorization(context.Background(), v.AuthorizationID)
	if err != nil || got.State != returnauthorization.StateReceived {
		t.Fatalf("the fitting line must complete the authorization: %+v, %v", got, err)
	}
	facts := f.store.OutcomeFactRows()
	if len(facts) != 1 {
		t.Fatalf("%d outcome facts, want 1", len(facts))
	}
	want := []requests.OutcomeFactLine{
		{CatalogItemID: "sku-100", QtyRestockable: 1},
		{CatalogItemID: "sku-100", QtyRestockable: 3, Unexpected: true},
	}
	if !reflect.DeepEqual(facts[0].Lines, want) {
		t.Fatalf("fact lines %+v, want %+v", facts[0].Lines, want)
	}
}
