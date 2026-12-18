package returnauthorization_test

import (
	"errors"
	"fmt"
	"math/big"
	"reflect"
	"slices"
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

// authHarness is the model of one authorization: the shadow state is computed from the documented rules, never
// read back from the aggregate, then compared with it after every action.
type authHarness struct {
	a        *ra.ReturnAuthorization
	state    ra.State
	tracking []string
	version  int64
	lines    []ra.Line
	qty      map[string]int
	keep     bool
	pickup   bool
	now      time.Time
}

func (h *authHarness) open() bool {
	return h.state == ra.StateAuthorized || h.state == ra.StateInTransit
}

func (h *authHarness) tick(t *rapid.T) time.Time {
	h.now = h.now.Add(time.Duration(rapid.IntRange(0, 48).Draw(t, "hours")) * time.Hour)
	return h.now
}

// step runs one command. A refused command changes nothing and raises nothing; an accepted one moves the
// version by exactly one, reaches the model state and raises wantEvents events stamped with the new version.
func (h *authHarness) step(t *rapid.T, name string, want bool, illegal bool, to ra.State, wantEvents int, call func() error) {
	before := h.a.Snapshot()
	err := call()
	evs := h.a.Events()
	if !want {
		if err == nil {
			t.Fatalf("%s accepted in state %s", name, h.state)
		}
		if illegal && !errors.Is(err, shared.ErrIllegalTransition) {
			t.Fatalf("%s refused with %v, want an illegal transition", name, err)
		}
		if !errors.Is(err, shared.ErrIllegalTransition) && !errors.Is(err, shared.ErrValidation) {
			t.Fatalf("%s refused with the unclassified error %v", name, err)
		}
		if after := h.a.Snapshot(); !reflect.DeepEqual(before, after) || len(evs) != 0 {
			t.Fatalf("%s refused (%v) but changed the aggregate or raised %d events", name, err, len(evs))
		}
		return
	}
	if err != nil {
		t.Fatalf("%s refused in state %s: %v", name, h.state, err)
	}
	h.version++
	h.state = to
	if len(evs) != wantEvents {
		t.Fatalf("%s raised %d events, want %d", name, len(evs), wantEvents)
	}
	for _, e := range evs {
		if e.AggregateVersion() != h.version || e.SubjectID() != "ret-1" || e.Entity() != "returnauthorization" {
			t.Fatalf("%s raised %s stamped v%d for %q, want v%d for ret-1", name, e.EventName(), e.AggregateVersion(), e.SubjectID(), h.version)
		}
	}
}

func (h *authHarness) link(t *rapid.T) {
	tn := rapid.SampledFrom([]string{"trk-1", "trk-2", "trk-3", "trk-4", "trk-5", "trk-6", "", "bad id"}).Draw(t, "tracking")
	now := h.tick(t)
	dup := false
	for _, n := range h.tracking {
		dup = dup || n == tn
	}
	guard := h.state == ra.StateAuthorized && !h.keep
	want := guard && shared.ValidID(tn) && !dup && len(h.tracking) < ra.MaxPackagesPerReturn
	h.step(t, "LinkLabel", want, !guard, h.state, 1, func() error { return h.a.LinkLabel(tn, now) })
	if want {
		h.tracking = append(h.tracking, tn)
	}
}

// linkFresh links a number never used before: the way a run reaches MaxPackagesPerReturn and one more.
func (h *authHarness) linkFresh(t *rapid.T) {
	tn := fmt.Sprintf("pkg-%d", len(h.tracking)+1)
	now := h.tick(t)
	guard := h.state == ra.StateAuthorized && !h.keep
	want := guard && len(h.tracking) < ra.MaxPackagesPerReturn
	h.step(t, "LinkLabel (fresh)", want, !guard, h.state, 1, func() error { return h.a.LinkLabel(tn, now) })
	if want {
		h.tracking = append(h.tracking, tn)
	}
}

// attempt gates the terminal commands: a run mostly lingers in the open states before it closes.
func attempt(t *rapid.T) bool { return rapid.IntRange(0, 3).Draw(t, "attempt") == 0 }

func (h *authHarness) transit(t *rapid.T) {
	want := h.state == ra.StateAuthorized && !h.keep && len(h.tracking) > 0
	illegal := h.state != ra.StateAuthorized || h.keep || len(h.tracking) == 0
	h.step(t, "MarkInTransit", want, illegal, ra.StateInTransit, 0, func() error { return h.a.MarkInTransit() })
}

// outcome draws an outcome: half of the time one the authorized quantities allow, else any shape.
func (h *authHarness) outcome(t *rapid.T) []ra.OutcomeLine {
	if rapid.Bool().Draw(t, "validOutcome") {
		var out []ra.OutcomeLine
		for _, sku := range propSKUs {
			room := h.qty[sku]
			if room == 0 || !rapid.Bool().Draw(t, "take "+sku) {
				continue
			}
			total := rapid.IntRange(1, room).Draw(t, "total "+sku)
			good := rapid.IntRange(0, total).Draw(t, "good "+sku)
			out = append(out, ra.OutcomeLine{CatalogItemID: sku, QtyRestockable: good, QtyUnsellable: total - good})
		}
		if len(out) > 0 && rapid.IntRange(0, 4).Draw(t, "repeat") == 0 {
			out = append(out, out[rapid.IntRange(0, len(out)-1).Draw(t, "which")]) // an item named twice
		}
		return out
	}
	return rapid.SliceOfN(rapid.Custom(func(t *rapid.T) ra.OutcomeLine {
		return ra.OutcomeLine{
			CatalogItemID:  rapid.SampledFrom(append([]string{"", "sku-z"}, propSKUs...)).Draw(t, "item"),
			QtyRestockable: rapid.IntRange(-1, 6).Draw(t, "good"),
			QtyUnsellable:  rapid.IntRange(-1, 6).Draw(t, "bad"),
		}
	}), 0, 4).Draw(t, "lines")
}

// outcomeOK is the documented rule of the graded outcome: at least one line, each a known id once, no negative
// quantity, at least one unit, never more than the authorized quantity of the item.
func (h *authHarness) outcomeOK(lines []ra.OutcomeLine) bool {
	if len(lines) == 0 {
		return false
	}
	seen := map[string]bool{}
	for _, l := range lines {
		if !shared.ValidID(l.CatalogItemID) || seen[l.CatalogItemID] {
			return false
		}
		seen[l.CatalogItemID] = true
		got := l.QtyRestockable + l.QtyUnsellable
		if l.QtyRestockable < 0 || l.QtyUnsellable < 0 || got < 1 || got > h.qty[l.CatalogItemID] {
			return false
		}
	}
	return true
}

func (h *authHarness) receive(t *rapid.T) {
	if !attempt(t) {
		return
	}
	lines := h.outcome(t)
	node := rapid.SampledFrom([]string{"node-rc-1", ""}).Draw(t, "node")
	now := h.tick(t)
	guard := h.open() && !h.keep
	want := guard && shared.ValidID(node) && h.outcomeOK(lines)
	h.step(t, "ApplyOutcome", want, !guard, ra.StateReceived, 1, func() error { return h.a.ApplyOutcome(lines, node, now) })
}

func (h *authHarness) cancel(t *rapid.T) {
	if !attempt(t) {
		return
	}
	reason := rapid.SampledFrom([]ra.CancelReason{ra.CancelShopperRequested, ra.CancelExpired, "WHIM", ""}).Draw(t, "reason")
	now := h.tick(t)
	known := reason == ra.CancelShopperRequested || reason == ra.CancelExpired
	want := known && h.state == ra.StateAuthorized
	h.step(t, "Cancel", want, known && h.state != ra.StateAuthorized, ra.StateCancelled, 1, func() error { return h.a.Cancel(reason, now) })
}

func (h *authHarness) pickupFailed(t *rapid.T) {
	if !attempt(t) {
		return
	}
	now := h.tick(t)
	want := h.state == ra.StateAuthorized && h.pickup
	h.step(t, "MarkPickupFailed", want, true, ra.StatePickupFailed, 0, func() error { return h.a.MarkPickupFailed(now) })
}

// check holds after every step.
func (h *authHarness) check(t *rapid.T) {
	if h.a.State() != h.state || h.a.Version() != h.version || !reflect.DeepEqual(h.a.TrackingNumbers(), h.tracking) {
		t.Fatalf("aggregate (%s v%d %v) drifted from the model (%s v%d %v)",
			h.a.State(), h.a.Version(), h.a.TrackingNumbers(), h.state, h.version, h.tracking)
	}
	snap := h.a.Snapshot()
	back, err := ra.Restore(snap)
	if err != nil {
		t.Fatalf("the aggregate reached a state Restore rejects: %v (%+v)", err, snap)
	}
	if !reflect.DeepEqual(back.Snapshot(), snap) {
		t.Fatalf("Restore(Snapshot()) differs:\n%+v\n%+v", back.Snapshot(), snap)
	}
	terminal := h.state == ra.StateReceived || h.state == ra.StateClosedKeep || h.state == ra.StateCancelled || h.state == ra.StatePickupFailed
	if terminal == h.a.ClosedAt().IsZero() {
		t.Fatalf("state %s with closedAt %v", h.state, h.a.ClosedAt())
	}
	if exp := h.a.Expired(h.a.ExpiresAt().Add(time.Second)); exp != (h.state == ra.StateAuthorized) {
		t.Fatalf("Expired after the TTL = %v in state %s: only an untouched AUTHORIZED lapses", exp, h.state)
	}
	if h.a.Expired(h.a.ExpiresAt()) {
		t.Fatalf("expired exactly at expiresAt: the TTL is inclusive")
	}
	// the aggregate hands out copies
	if ls := h.a.Lines(); !reflect.DeepEqual(ls, h.lines) {
		t.Fatalf("lines changed: %+v, want %+v", ls, h.lines)
	} else {
		ls[0].Quantity += 100
		if h.a.Lines()[0].Quantity != h.lines[0].Quantity {
			t.Fatalf("Lines() leaked the internal slice")
		}
	}
}

// TestReturnAuthorizationModelProp: random commands, plausible and not, against an authorization built the way the
// use case builds it (Decide, then Authorize), checked against a model of the documented lifecycle: the guards of
// each command, the version and the events, the terminal states, and that every reachable state survives
// Restore(Snapshot()).
func TestReturnAuthorizationModelProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		a, ok := propAuthorize(rt, propDraw(rt))
		if !ok {
			return
		}
		evs := a.Events()
		if len(evs) != 1 || evs[0].EventName() != "ReturnAuthorized" || evs[0].AggregateVersion() != 1 {
			rt.Fatalf("Authorize raised %d events, want exactly ReturnAuthorized v1", len(evs))
		}
		keep := a.Disposition() == ra.KeepDisposition
		want := ra.StateAuthorized
		if keep {
			want = ra.StateClosedKeep
		}
		if a.State() != want || a.Version() != 1 || a.ExpiresAt() != propT0.Add(ra.ReturnAuthorizationTTL) {
			rt.Fatalf("a fresh %s authorization is %s v%d expiring %v", a.Disposition(), a.State(), a.Version(), a.ExpiresAt())
		}
		h := &authHarness{
			a: a, state: want, version: 1, lines: slices.Clone(a.Lines()), qty: map[string]int{}, keep: keep,
			pickup: a.Method() == ra.MethodPickup, now: propT0, tracking: []string{},
		}
		for _, l := range h.lines {
			h.qty[l.CatalogItemID] += l.Quantity
		}
		rt.Repeat(map[string]func(*rapid.T){
			"link": h.link, "linkFresh": h.linkFresh, "transit": h.transit, "receive": h.receive, "cancel": h.cancel,
			"pickupFailed": h.pickupFailed, "": h.check,
		})
	})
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
