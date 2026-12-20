package returnauthorization_test

import (
	"errors"
	"math/big"
	"testing"
	"time"

	"pgregory.net/rapid"

	ra "github.com/IQVO/customer-returns/internal/domain/returnauthorization"
	"github.com/IQVO/customer-returns/internal/domain/shared"
)

var propT0 = time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)

var propSKUs = []string{"sku-a", "sku-b", "sku-c", "sku-d"}

// propNew is what the generator hands to Decide and Authorize.
type propNew struct {
	in      ra.NewAuthorization
	decide  ra.DecideInput
	nearest string
	origin  string
}

func propLines(t *rapid.T) []ra.Line {
	n := rapid.IntRange(1, 6).Draw(t, "lines")
	lines := make([]ra.Line, 0, n)
	for i := 0; i < n; i++ {
		l := ra.Line{
			LineNo:        i + 1,
			CatalogItemID: rapid.SampledFrom(propSKUs).Draw(t, "sku"),
			Quantity:      rapid.IntRange(1, 5).Draw(t, "qty"),
			OwnerRef:      rapid.SampledFrom([]string{"", "sel-1"}).Draw(t, "owner"),
		}
		if rapid.Bool().Draw(t, "priced") {
			c := rapid.OneOf(rapid.Int64Range(0, 2000), rapid.SampledFrom([]int64{1499, 1500, 1501, 750, 500, 375, 300})).Draw(t, "price")
			l.UnitPriceCents = &c
		}
		lines = append(lines, l)
	}
	return lines
}

// propDraw draws an input the use case could build: lines with prices, a method, the destinations of the read
// models. The disposition is not drawn: Decide decides it, as in the use case.
func propDraw(t *rapid.T) propNew {
	method := rapid.SampledFrom([]ra.Method{ra.MethodDropOff, ra.MethodPickup}).Draw(t, "method")
	p := propNew{
		nearest: rapid.SampledFrom([]string{"", "node-rc-1"}).Draw(t, "nearest"),
		origin:  rapid.SampledFrom([]string{"", "node-fc-1"}).Draw(t, "origin"),
	}
	lines := propLines(t)
	p.decide = ra.DecideInput{Lines: lines, Method: method, NearestNodeID: p.nearest, OriginNodeID: p.origin}
	p.in = ra.NewAuthorization{
		ID: "ret-1", OrderID: "ord-1", GroupNo: 1, Lines: lines, Reason: ra.ReasonDefective,
		Method: method, OriginNodeID: p.origin, AuthorizedAt: propT0,
	}
	if method == ra.MethodPickup {
		start := time.Duration(rapid.IntRange(0, 100).Draw(t, "pickupStartH")) * time.Hour
		p.in.PickupWindowStart = propT0.Add(start)
		p.in.PickupWindowEnd = p.in.PickupWindowStart.Add(time.Duration(rapid.IntRange(1, 100).Draw(t, "pickupLenH")) * time.Hour)
	}
	return p
}

// propAuthorize runs Decide then Authorize like the use case. ok is false when no destination is known.
func propAuthorize(t *rapid.T, p propNew) (*ra.ReturnAuthorization, bool) {
	d, err := ra.Decide(p.decide)
	if errors.Is(err, ra.ErrNoReturnDestination) {
		if p.nearest != "" || p.origin != "" {
			t.Fatalf("Decide found no destination although nearest=%q origin=%q", p.nearest, p.origin)
		}
		return nil, false
	}
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	p.in.Disposition = d
	p.in.DestinationNodeID = ra.DestinationFor(d, p.decide)
	a, err := ra.Authorize(p.in, propT0)
	if err != nil {
		t.Fatalf("Authorize refused the input Decide built (%s): %v", d, err)
	}
	return a, true
}

// decideWant is the documented decision, with the total computed without overflow.
func decideWant(p propNew) (ra.Disposition, error) {
	total, priced := new(big.Int), true
	for _, l := range p.decide.Lines {
		if l.UnitPriceCents == nil {
			priced = false
			continue
		}
		total.Add(total, new(big.Int).Mul(big.NewInt(*l.UnitPriceCents), big.NewInt(int64(l.Quantity))))
	}
	switch {
	case p.decide.Method != ra.MethodPickup && priced && total.Cmp(big.NewInt(ra.ReturnlessThresholdCents)) <= 0:
		return ra.KeepDisposition, nil
	case p.nearest != "":
		return ra.NearestReturnsCenter, nil
	case p.origin != "":
		return ra.OriginNode, nil
	default:
		return "", ra.ErrNoReturnDestination
	}
}

// TestDecideProp: the disposition follows the documented rules in order, on inputs where the total cannot overflow
// int64 (see PBT.md, observation O1, for what happens beyond).
func TestDecideProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		p := propDraw(rt)
		want, wantErr := decideWant(p)
		got, err := ra.Decide(p.decide)
		if got != want || !errors.Is(err, wantErr) {
			rt.Fatalf("Decide = %q, %v; the rules say %q, %v", got, err, want, wantErr)
		}
		if err == nil {
			dest := ra.DestinationFor(got, p.decide)
			if (dest == "") != (got == ra.KeepDisposition) {
				rt.Fatalf("destination %q for %s: only KEEP has none", dest, got)
			}
		}
	})
}

// TestDecideSplitInvariantProp: the returnless decision depends on the total only: shuffling the lines or
// splitting one line into two with the same price changes nothing.
func TestDecideSplitInvariantProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		qa, qb := rapid.IntRange(1, 5).Draw(rt, "qa"), rapid.IntRange(1, 5).Draw(rt, "qb")
		price := rapid.Int64Range(0, 3000).Draw(rt, "price")
		if q := int64(qa + qb); rapid.Bool().Draw(rt, "atThreshold") && ra.ReturnlessThresholdCents%q == 0 {
			// a total exactly at the returnless ceiling, or one price step under or over it
			price = ra.ReturnlessThresholdCents/q + int64(rapid.IntRange(-1, 1).Draw(rt, "delta"))
		}
		node := rapid.SampledFrom([]string{"", "node-rc-1"}).Draw(rt, "node")
		in := func(ls ...ra.Line) ra.DecideInput {
			return ra.DecideInput{Lines: ls, Method: ra.MethodDropOff, NearestNodeID: node, OriginNodeID: "node-fc-1"}
		}
		whole, _ := ra.Decide(in(ra.Line{Quantity: qa + qb, UnitPriceCents: &price}))
		split, _ := ra.Decide(in(ra.Line{Quantity: qa, UnitPriceCents: &price}, ra.Line{Quantity: qb, UnitPriceCents: &price}))
		swapped, _ := ra.Decide(in(ra.Line{Quantity: qb, UnitPriceCents: &price}, ra.Line{Quantity: qa, UnitPriceCents: &price}))
		if whole != split || split != swapped {
			rt.Fatalf("one line %s, split %s, swapped %s", whole, split, swapped)
		}
		if want := price*int64(qa+qb) <= ra.ReturnlessThresholdCents; (whole == ra.KeepDisposition) != want {
			rt.Fatalf("total %d decided %s", price*int64(qa+qb), whole)
		}
	})
}

// TestRestoreRefusesBrokenSnapshotsProp: breaking one invariant of a valid snapshot is always refused as a corrupt
// row, never accepted and never a panic.
func TestRestoreRefusesBrokenSnapshotsProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		a, ok := propAuthorize(rt, propDraw(rt))
		if !ok {
			return
		}
		s := a.Snapshot()
		breaks := map[string]func(*ra.Snapshot){
			"no id":            func(s *ra.Snapshot) { s.ID = "" },
			"id with space":    func(s *ra.Snapshot) { s.OrderID = "ord 1" },
			"group zero":       func(s *ra.Snapshot) { s.GroupNo = 0 },
			"no lines":         func(s *ra.Snapshot) { s.Lines = nil },
			"zero quantity":    func(s *ra.Snapshot) { s.Lines[0].Quantity = 0 },
			"negative price":   func(s *ra.Snapshot) { c := int64(-1); s.Lines[0].UnitPriceCents = &c },
			"repeated line":    func(s *ra.Snapshot) { s.Lines = append(s.Lines, s.Lines[0]) },
			"unknown reason":   func(s *ra.Snapshot) { s.Reason = "WHIM" },
			"unknown state":    func(s *ra.Snapshot) { s.State = "LOST" },
			"expiry off by 1s": func(s *ra.Snapshot) { s.ExpiresAt = s.ExpiresAt.Add(time.Second) },
			"no authorizedAt":  func(s *ra.Snapshot) { s.AuthorizedAt = time.Time{} },
			"too many labels": func(s *ra.Snapshot) {
				s.TrackingNumbers = []string{"t1", "t2", "t3", "t4", "t5", "t6"}
			},
			"open with closedAt": func(s *ra.Snapshot) {
				if s.State == ra.StateAuthorized {
					s.ClosedAt = s.AuthorizedAt
				} else {
					s.ClosedAt = time.Time{}
				}
			},
		}
		name := rapid.SampledFrom([]string{
			"no id", "id with space", "group zero", "no lines", "zero quantity", "negative price", "repeated line",
			"unknown reason", "unknown state", "expiry off by 1s", "no authorizedAt", "too many labels", "open with closedAt",
		}).Draw(rt, "break")
		s.Lines = append([]ra.Line(nil), s.Lines...)
		breaks[name](&s)
		if _, err := ra.Restore(s); !errors.Is(err, shared.ErrInvalidSnapshot) {
			rt.Fatalf("Restore accepted or misclassified a snapshot with %q: %v", name, err)
		}
	})
}
