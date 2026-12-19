package returnauthorization_test

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	ra "github.com/IQVO/customer-returns/internal/domain/returnauthorization"
	"github.com/IQVO/customer-returns/internal/domain/shared"
)

// The model of the ReturnAuthorization lifecycle (ADR 0002). Every expectation is computed here from the
// documented rules and the drawn inputs, never read back from the aggregate: the 30-day TTL is written out,
// the identity fields come from the constructor input, the version, tracking list, closedAt and every event
// payload from the model's own bookkeeping.

// modelTTL is the documented validity of an authorization, written out on purpose.
const modelTTL = 30 * 24 * time.Hour

// modelZone is a non-UTC zone: inputs drawn in it must come back in UTC.
var modelZone = time.FixedZone("BRT", -3*60*60)

// raView is everything the aggregate shows through its getters.
type raView struct {
	ID                ra.ID
	OrderID           string
	GroupNo           int
	Lines             []ra.Line
	Reason            ra.Reason
	Disposition       ra.Disposition
	Method            ra.Method
	Destination       string
	Origin            string
	PickupStart       time.Time
	PickupEnd         time.Time
	Tracking          []string
	State             ra.State
	AuthorizedAt      time.Time
	ExpiresAt         time.Time
	ClosedAt          time.Time
	Version           int64
	PricesAbsent      bool
	ExpiredAtTheLimit bool
}

func viewOfAuthorization(a *ra.ReturnAuthorization) raView {
	start, end := a.PickupWindow()
	return raView{
		ID: a.ID(), OrderID: a.OrderID(), GroupNo: a.GroupNo(), Lines: a.Lines(), Reason: a.Reason(),
		Disposition: a.Disposition(), Method: a.Method(), Destination: a.DestinationNodeID(), Origin: a.OriginNodeID(),
		PickupStart: start, PickupEnd: end, Tracking: a.TrackingNumbers(), State: a.State(),
		AuthorizedAt: a.AuthorizedAt(), ExpiresAt: a.ExpiresAt(), ClosedAt: a.ClosedAt(), Version: a.Version(),
		PricesAbsent: a.PricesAbsent(), ExpiredAtTheLimit: a.Expired(a.ExpiresAt()),
	}
}

// utcOrZero is the model's own normalisation of an instant: UTC, the zero time stays zero.
func utcOrZero(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC()
}

// raModel drives one authorization at a time; "authorize" replaces it with a fresh one, so a run that closed
// an authorization keeps going.
type raModel struct {
	cov *modelCoverage
	a   *ra.ReturnAuthorization
	n   int
	now time.Time

	in       ra.NewAuthorization // the accepted input, deep-copied: the identity of the current authorization
	method   ra.Method
	at       time.Time
	state    ra.State
	tracking []string
	version  int64
	closedAt time.Time
}

func (h *raModel) keep() bool { return h.in.Disposition == ra.KeepDisposition }

func (h *raModel) tick(t *rapid.T) time.Time {
	h.now = h.now.Add(time.Duration(rapid.IntRange(0, 48).Draw(t, "hours")) * time.Hour)
	if rapid.Bool().Draw(t, "zoned") {
		return h.now.In(modelZone)
	}
	return h.now
}

// want is the view the model predicts.
func (h *raModel) want() raView {
	absent := false
	for _, l := range h.in.Lines {
		absent = absent || l.UnitPriceCents == nil
	}
	at := h.at.UTC()
	return raView{
		ID: h.in.ID, OrderID: h.in.OrderID, GroupNo: h.in.GroupNo, Lines: slices.Clone(h.in.Lines),
		Reason: h.in.Reason, Disposition: h.in.Disposition, Method: h.method,
		Destination: h.in.DestinationNodeID, Origin: h.in.OriginNodeID,
		PickupStart: utcOrZero(h.in.PickupWindowStart), PickupEnd: utcOrZero(h.in.PickupWindowEnd),
		Tracking: slices.Clone(h.tracking), State: h.state, AuthorizedAt: at, ExpiresAt: at.Add(modelTTL),
		ClosedAt: h.closedAt, Version: h.version, PricesAbsent: absent,
	}
}

func (h *raModel) compare(t *rapid.T, after string) {
	if got, want := viewOfAuthorization(h.a), h.want(); !reflect.DeepEqual(got, want) {
		t.Fatalf("after %s the aggregate drifted from the model:\n got %+v\nwant %+v", after, got, want)
	}
}

// run executes one command on the current authorization. A predicted refusal must be the documented error
// class and change nothing (getters and pending events); an accepted command must raise exactly the events
// the model builds.
func (h *raModel) run(t *rapid.T, name, label string, want error, call func() error, accept func() []shared.Event) {
	before := viewOfAuthorization(h.a)
	err := call()
	evs := h.a.Events()
	switch {
	case want != nil && !errors.Is(err, want):
		t.Fatalf("%s (%s) answered %v, want %v", name, label, err, want)
	case want == nil && err != nil:
		t.Fatalf("%s refused in state %s: %v", name, h.state, err)
	case want != nil:
		if after := viewOfAuthorization(h.a); !reflect.DeepEqual(after, before) || len(evs) != 0 {
			t.Fatalf("%s refused (%v) but changed the aggregate or raised %d events", name, err, len(evs))
		}
		h.cov.ran("refused:" + name + ":" + label)
		return
	}
	wantEvs := accept()
	if !reflect.DeepEqual(evs, wantEvs) {
		t.Fatalf("%s raised\n %#v\nwant\n %#v", name, evs, wantEvs)
	}
	h.cov.ran("ok:" + name + label)
	h.compare(t, name)
}

// ---------------------------------------------------------------- authorize

var modelSKUs = []string{"sku-a", "sku-b", "sku-c"}

func modelLines(t *rapid.T, n int) []ra.Line {
	lines := make([]ra.Line, 0, n)
	for i := 0; i < n; i++ {
		l := ra.Line{
			LineNo: i + 1, CatalogItemID: rapid.SampledFrom(modelSKUs).Draw(t, "sku"),
			Quantity: rapid.IntRange(1, 3).Draw(t, "qty"),
			OwnerRef: rapid.SampledFrom([]string{"", "sel-1", "sel_2.x"}).Draw(t, "owner"),
		}
		if rapid.IntRange(0, 3).Draw(t, "priced") > 0 {
			c := rapid.SampledFrom([]int64{0, 1, 499, 1500, 1501}).Draw(t, "price")
			l.UnitPriceCents = &c
		}
		lines = append(lines, l)
	}
	return lines
}

// validAuthorization draws an input the documented rules accept.
func (h *raModel) validAuthorization(t *rapid.T, at time.Time) ra.NewAuthorization {
	h.n++
	n := rapid.IntRange(1, 3).Draw(t, "lines")
	if rapid.IntRange(0, 15).Draw(t, "maxLines") == 0 {
		n = 50 // MaxLinesPerReturn, written out
	}
	in := ra.NewAuthorization{
		ID: ra.ID(fmt.Sprintf("ret-%d", h.n)), OrderID: "ord:" + fmt.Sprint(h.n), GroupNo: rapid.IntRange(1, 3).Draw(t, "group"),
		Lines: modelLines(t, n), Reason: rapid.SampledFrom([]ra.Reason{
			ra.ReasonDefective, ra.ReasonNotAsDescribed, ra.ReasonWrongItem, ra.ReasonNotNeeded, ra.ReasonOther,
		}).Draw(t, "reason"),
		AuthorizedAt: at,
	}
	switch rapid.SampledFrom([]string{"keep", "rc", "origin", "pickup"}).Draw(t, "kind") {
	case "keep":
		in.Disposition = ra.KeepDisposition
		in.Method = rapid.SampledFrom([]ra.Method{ra.MethodDropOff, ""}).Draw(t, "method")
		in.OriginNodeID = rapid.SampledFrom([]string{"", "node-fc-1"}).Draw(t, "origin")
	case "rc":
		in.Disposition, in.Method, in.DestinationNodeID = ra.NearestReturnsCenter, ra.MethodDropOff, "node-rc-1"
		in.OriginNodeID = rapid.SampledFrom([]string{"", "node-fc-1"}).Draw(t, "origin")
	case "origin":
		in.Disposition, in.Method, in.DestinationNodeID = ra.OriginNode, "", "node-fc-1"
		in.OriginNodeID = rapid.SampledFrom([]string{"", "node-fc-1"}).Draw(t, "origin")
	default:
		in.Disposition = rapid.SampledFrom([]ra.Disposition{ra.NearestReturnsCenter, ra.OriginNode}).Draw(t, "pickupTo")
		in.Method, in.DestinationNodeID = ra.MethodPickup, "node-rc-1"
		if in.Disposition == ra.OriginNode {
			in.DestinationNodeID = "node-fc-1"
		}
		// the window sits inside [authorizedAt, authorizedAt + TTL], both ends included
		start := at.Add(time.Duration(rapid.SampledFrom([]int{0, 0, 1, 24, 600}).Draw(t, "startH")) * time.Hour)
		end := start.Add(time.Duration(rapid.IntRange(1, 48).Draw(t, "lenH")) * time.Hour)
		if rapid.Bool().Draw(t, "endAtExpiry") {
			end = at.Add(modelTTL)
		}
		in.PickupWindowStart, in.PickupWindowEnd = start, end
	}
	return in
}

// authorizeFaults break exactly one documented rule of a valid input. Every one is a validation failure.
var authorizeFaults = map[string]func(in *ra.NewAuthorization, at time.Time){
	"id":              func(in *ra.NewAuthorization, _ time.Time) { in.ID = "ret 1" },
	"order":           func(in *ra.NewAuthorization, _ time.Time) { in.OrderID = "" },
	"group":           func(in *ra.NewAuthorization, _ time.Time) { in.GroupNo = 0 },
	"no-lines":        func(in *ra.NewAuthorization, _ time.Time) { in.Lines = nil },
	"too-many-lines":  func(in *ra.NewAuthorization, _ time.Time) { in.Lines = numberedLines(51) },
	"line-no":         func(in *ra.NewAuthorization, _ time.Time) { in.Lines[0].LineNo = 0 },
	"line-repeated":   func(in *ra.NewAuthorization, _ time.Time) { in.Lines = append(in.Lines, in.Lines[0]) },
	"line-item":       func(in *ra.NewAuthorization, _ time.Time) { in.Lines[0].CatalogItemID = "-sku" },
	"line-qty":        func(in *ra.NewAuthorization, _ time.Time) { in.Lines[0].Quantity = 0 },
	"line-price":      func(in *ra.NewAuthorization, _ time.Time) { c := int64(-1); in.Lines[0].UnitPriceCents = &c },
	"line-owner":      func(in *ra.NewAuthorization, _ time.Time) { in.Lines[0].OwnerRef = "sel:1" },
	"reason":          func(in *ra.NewAuthorization, _ time.Time) { in.Reason = "WHIM" },
	"disposition":     func(in *ra.NewAuthorization, _ time.Time) { in.Disposition = "DONATE" },
	"method":          func(in *ra.NewAuthorization, _ time.Time) { in.Method = "POST" },
	"keep-dest":       func(in *ra.NewAuthorization, _ time.Time) { keepTo(in, "node-rc-1") },
	"no-dest":         func(in *ra.NewAuthorization, _ time.Time) { in.Disposition, in.DestinationNodeID = ra.OriginNode, "" },
	"origin-mismatch": func(in *ra.NewAuthorization, _ time.Time) { originMismatch(in) },
	"keep-pickup":     func(in *ra.NewAuthorization, at time.Time) { keepTo(in, ""); pickupIn(in, at, 0, time.Hour) },
	"no-window": func(in *ra.NewAuthorization, at time.Time) {
		pickupIn(in, at, 0, time.Hour)
		in.PickupWindowEnd = time.Time{}
	},
	"window-empty":   func(in *ra.NewAuthorization, at time.Time) { pickupIn(in, at, time.Hour, time.Hour) },
	"window-early":   func(in *ra.NewAuthorization, at time.Time) { pickupIn(in, at, -time.Nanosecond, time.Hour) },
	"window-late":    func(in *ra.NewAuthorization, at time.Time) { pickupIn(in, at, time.Hour, modelTTL+time.Nanosecond) },
	"dropoff-window": func(in *ra.NewAuthorization, at time.Time) { dropOffWithWindow(in, at) },
}

func numberedLines(n int) []ra.Line {
	out := make([]ra.Line, n)
	for i := range out {
		out[i] = ra.Line{LineNo: i + 1, CatalogItemID: "sku-a", Quantity: 1}
	}
	return out
}

func keepTo(in *ra.NewAuthorization, dest string) {
	in.Disposition, in.Method, in.DestinationNodeID = ra.KeepDisposition, ra.MethodDropOff, dest
	in.PickupWindowStart, in.PickupWindowEnd = time.Time{}, time.Time{}
}

func originMismatch(in *ra.NewAuthorization) {
	in.Disposition, in.OriginNodeID, in.DestinationNodeID = ra.OriginNode, "node-fc-1", "node-fc-2"
}

// pickupIn makes the input a PICKUP with the window [at+from, at+to].
func pickupIn(in *ra.NewAuthorization, at time.Time, from, to time.Duration) {
	if in.Disposition != ra.KeepDisposition {
		in.Disposition, in.DestinationNodeID, in.OriginNodeID = ra.NearestReturnsCenter, "node-rc-1", ""
	}
	in.Method, in.PickupWindowStart, in.PickupWindowEnd = ra.MethodPickup, at.Add(from), at.Add(to)
}

func dropOffWithWindow(in *ra.NewAuthorization, at time.Time) {
	in.Method = ra.MethodDropOff
	if in.Disposition == ra.KeepDisposition {
		in.Method = ""
	}
	in.PickupWindowStart, in.PickupWindowEnd = time.Time{}, at.Add(time.Hour)
}

func cloneInput(in ra.NewAuthorization) ra.NewAuthorization {
	in.Lines = slices.Clone(in.Lines)
	return in
}

func (h *raModel) authorize(t *rapid.T) {
	if h.a != nil && !h.replace(t) {
		return
	}
	at := h.tick(t)
	in := h.validAuthorization(t, at)
	fault := ""
	if rapid.Bool().Draw(t, "faulty") {
		fault = rapid.SampledFrom(slices.Sorted(maps.Keys(authorizeFaults))).Draw(t, "fault")
		authorizeFaults[fault](&in, at)
	}
	kept := cloneInput(in)
	a, err := ra.Authorize(in, at)
	if fault != "" {
		if a != nil || !errors.Is(err, shared.ErrValidation) {
			t.Fatalf("Authorize with %s: %v, want a validation failure and no aggregate", fault, err)
		}
		h.cov.ran("refused:authorize:" + fault)
		return
	}
	if err != nil {
		t.Fatalf("Authorize refused a valid input: %v (%+v)", err, in)
	}
	h.a, h.in, h.at, h.version, h.tracking, h.closedAt = a, kept, at, 1, []string{}, time.Time{}
	h.method = kept.Method
	if h.method == "" {
		h.method = ra.MethodDropOff // the documented default
	}
	h.state = ra.StateAuthorized
	if h.keep() {
		h.state, h.closedAt = ra.StateClosedKeep, at.UTC() // the returnless KEEP closes at once
	}
	// the caller's slice is the caller's: changing it afterwards changes nothing
	if len(in.Lines) > 0 {
		in.Lines[0].Quantity += 7
	}
	if evs := a.Events(); !reflect.DeepEqual(evs, []shared.Event{h.authorizedEvent()}) {
		t.Fatalf("Authorize raised\n %#v\nwant\n %#v", evs, h.authorizedEvent())
	}
	h.cov.ran("ok:authorize:" + string(kept.Disposition) + ":" + string(h.method))
	h.compare(t, "Authorize")
}

// replace decides whether "authorize" replaces the current authorization: a closed one usually, an open one
// rarely, so a run spends its steps on live authorizations and still reaches the deep open states.
func (h *raModel) replace(t *rapid.T) bool {
	switch h.state {
	case ra.StateAuthorized, ra.StateInTransit:
		return rapid.IntRange(0, 7).Draw(t, "replaceOpen") == 0
	default:
		return rapid.IntRange(0, 3).Draw(t, "replaceClosed") > 0
	}
}

func (h *raModel) authorizedEvent() shared.Event {
	lines := make([]ra.EventLine, 0, len(h.in.Lines))
	for _, l := range h.in.Lines {
		lines = append(lines, ra.EventLine{LineNo: l.LineNo, CatalogItemID: l.CatalogItemID, Quantity: l.Quantity, OwnerRef: l.OwnerRef})
	}
	at := h.at.UTC()
	return ra.Authorized{
		Header: shared.Header{Version: 1, At: at}, AuthorizationID: h.in.ID, OrderID: h.in.OrderID, GroupNo: h.in.GroupNo,
		Reason: h.in.Reason, Disposition: h.in.Disposition, Method: h.method, Lines: lines,
		DestinationNodeID: h.in.DestinationNodeID, OriginNodeID: h.in.OriginNodeID,
		PickupStart: utcOrZero(h.in.PickupWindowStart), PickupEnd: utcOrZero(h.in.PickupWindowEnd),
		ExpiresAt: at.Add(modelTTL), AuthorizedAt: at,
	}
}

// ---------------------------------------------------------------- label

// trackingDraw is one tracking number with the validity the documented id rule gives it.
type trackingDraw struct {
	number string
	valid  bool
}

func (h *raModel) drawTracking(t *rapid.T) trackingDraw {
	switch rapid.IntRange(0, 9).Draw(t, "trackingKind") {
	case 0:
		return rapid.SampledFrom([]trackingDraw{
			{"", false}, {"RN 1", false}, {"-RN1", false}, {strings.Repeat("R", 65), false}, {"RN\x00", false},
			{strings.Repeat("R", 64), true}, {"9", true}, {"RN.1_a:b-c", true},
		}).Draw(t, "odd")
	case 1:
		if len(h.tracking) > 0 {
			return trackingDraw{rapid.SampledFrom(h.tracking).Draw(t, "again"), true}
		}
	}
	return trackingDraw{fmt.Sprintf("RN-%d-%d", h.n, len(h.tracking)+1), true}
}

func (h *raModel) predictLink(tn trackingDraw) (string, error) {
	switch {
	case h.state != ra.StateAuthorized:
		return "state", shared.ErrIllegalTransition
	case !tn.valid:
		return "invalid", shared.ErrValidation
	case slices.Contains(h.tracking, tn.number):
		return "dup", shared.ErrIllegalTransition
	case len(h.tracking) >= 5: // MaxPackagesPerReturn, written out
		return "full", shared.ErrValidation
	}
	return "", nil
}

func (h *raModel) link(t *rapid.T) {
	tn, now := h.drawTracking(t), h.tick(t)
	label, want := h.predictLink(tn)
	h.run(t, "link", label, want, func() error { return h.a.LinkLabel(tn.number, now) }, func() []shared.Event {
		h.tracking = append(h.tracking, tn.number)
		h.version++
		return []shared.Event{ra.LabelIssued{
			Header: shared.Header{Version: h.version, At: now.UTC()}, AuthorizationID: h.in.ID,
			TrackingNumber: tn.number, DestinationNodeID: h.in.DestinationNodeID, IssuedAt: now.UTC(),
		}}
	})
}

// ---------------------------------------------------------------- transit

func (h *raModel) transit(t *rapid.T) {
	label, want := "", error(nil)
	switch {
	case h.state != ra.StateAuthorized:
		label, want = "state", shared.ErrIllegalTransition
	case len(h.tracking) == 0:
		label, want = "no-label", shared.ErrIllegalTransition
	}
	if want == nil && rapid.IntRange(0, 2).Draw(t, "transitNow") > 0 {
		return // a run lingers in AUTHORIZED long enough to link up to the limit
	}
	h.run(t, "transit", label, want, h.a.MarkInTransit, func() []shared.Event {
		h.state = ra.StateInTransit
		h.version++
		return nil // transit is a local fact: no event
	})
}

// ---------------------------------------------------------------- outcome

func (h *raModel) authorizedQty() map[string]int {
	qty := map[string]int{}
	for _, l := range h.in.Lines {
		qty[l.CatalogItemID] += l.Quantity
	}
	return qty
}

// drawOutcome draws a graded outcome the authorized quantities allow, then breaks at most one rule.
func (h *raModel) drawOutcome(t *rapid.T) ([]ra.OutcomeLine, string) {
	qty := h.authorizedQty()
	var lines []ra.OutcomeLine
	for _, sku := range slices.Sorted(maps.Keys(qty)) {
		if len(lines) > 0 && rapid.Bool().Draw(t, "skip "+sku) {
			continue
		}
		total := rapid.SampledFrom([]int{1, qty[sku]}).Draw(t, "total "+sku)
		good := rapid.IntRange(0, total).Draw(t, "good "+sku)
		lines = append(lines, ra.OutcomeLine{CatalogItemID: sku, OwnerRef: "sel-1", QtyRestockable: good, QtyUnsellable: total - good})
	}
	fault := ""
	if rapid.Bool().Draw(t, "faultyOutcome") {
		fault = rapid.SampledFrom([]string{"none", "item", "repeated", "negative", "zero", "over", "unknown"}).Draw(t, "outcomeFault")
	}
	switch fault {
	case "none":
		lines = nil
	case "item":
		lines[0].CatalogItemID = ""
	case "repeated":
		lines = append(lines, lines[0])
	case "negative":
		lines[0].QtyRestockable, lines[0].QtyUnsellable = -1, 2
	case "zero":
		lines[0].QtyRestockable, lines[0].QtyUnsellable = 0, 0
	case "over":
		lines[0].QtyRestockable = qty[lines[0].CatalogItemID] - lines[0].QtyUnsellable + 1
	case "unknown":
		lines[0].CatalogItemID = "sku-z" // a valid id the authorization never named
	}
	return lines, fault
}

func (h *raModel) receive(t *rapid.T) {
	lines, fault := h.drawOutcome(t)
	node := rapid.SampledFrom([]string{"node-rc-1", "node-rc-1", "node-rc-1", "node-rc-1", "", "node rc"}).Draw(t, "node")
	now := h.tick(t)
	label, want := "", error(nil)
	switch {
	case h.state != ra.StateAuthorized && h.state != ra.StateInTransit:
		label, want = "state", shared.ErrIllegalTransition
	case node != "node-rc-1":
		label, want = "node", shared.ErrValidation
	case fault != "":
		label, want = fault, shared.ErrValidation
	}
	if want == nil && rapid.IntRange(0, 2).Draw(t, "receiveNow") > 0 {
		return // closing commands are gated, refusals are not: a run lingers in the open states
	}
	from := string(h.state)
	h.run(t, "receive", label, want, func() error { return h.a.ApplyOutcome(lines, node, now) }, func() []shared.Event {
		h.cov.ran("ok:receive-from:" + from)
		h.state, h.closedAt = ra.StateReceived, now.UTC()
		h.version++
		out := make([]ra.CompletedLine, 0, len(lines))
		for _, l := range lines {
			out = append(out, ra.CompletedLine(l))
		}
		return []shared.Event{ra.Completed{
			Header: shared.Header{Version: h.version, At: now.UTC()}, AuthorizationID: h.in.ID, Outcome: "RECEIVED",
			NodeID: node, Lines: out, ReceivedAt: now.UTC(),
		}}
	})
}

// ---------------------------------------------------------------- cancel / pickup failure

func (h *raModel) cancel(t *rapid.T) {
	reason := rapid.SampledFrom([]ra.CancelReason{ra.CancelShopperRequested, ra.CancelExpired, "WHIM", ""}).Draw(t, "cancelReason")
	now := h.tick(t)
	label, want := ":"+string(reason), error(nil)
	switch {
	case reason != ra.CancelShopperRequested && reason != ra.CancelExpired:
		label, want = "reason", shared.ErrValidation // the reason is checked before the state
	case h.state != ra.StateAuthorized:
		label, want = "state", shared.ErrIllegalTransition
	}
	if want == nil && rapid.IntRange(0, 2).Draw(t, "cancelNow") > 0 {
		return
	}
	h.run(t, "cancel", label, want, func() error { return h.a.Cancel(reason, now) }, func() []shared.Event {
		h.state, h.closedAt = ra.StateCancelled, now.UTC()
		h.version++
		return []shared.Event{ra.Cancelled{
			Header: shared.Header{Version: h.version, At: now.UTC()}, AuthorizationID: h.in.ID, Reason: reason, CancelledAt: now.UTC(),
		}}
	})
}

func (h *raModel) pickupFailed(t *rapid.T) {
	now := h.tick(t)
	label, want := "", error(nil)
	switch {
	case h.state != ra.StateAuthorized:
		label, want = "state", shared.ErrIllegalTransition
	case h.method != ra.MethodPickup:
		label, want = "method", shared.ErrIllegalTransition
	}
	if want == nil && rapid.IntRange(0, 2).Draw(t, "failNow") > 0 {
		return
	}
	h.run(t, "pickupFailed", label, want, func() error { return h.a.MarkPickupFailed(now) }, func() []shared.Event {
		h.state, h.closedAt = ra.StatePickupFailed, now.UTC()
		h.version++
		return nil // the fact was the last-mile context's: no event
	})
}

// ---------------------------------------------------------------- invariant

// rezone moves every non-zero instant of the snapshot to modelZone (same instants, another zone).
func rezone(s ra.Snapshot) ra.Snapshot {
	z := func(t time.Time) time.Time {
		if t.IsZero() {
			return t
		}
		return t.In(modelZone)
	}
	s.Lines = slices.Clone(s.Lines)
	s.TrackingNumbers = slices.Clone(s.TrackingNumbers)
	s.PickupWindowStart, s.PickupWindowEnd = z(s.PickupWindowStart), z(s.PickupWindowEnd)
	s.AuthorizedAt, s.ExpiresAt, s.ClosedAt = z(s.AuthorizedAt), z(s.ExpiresAt), z(s.ClosedAt)
	return s
}

func (h *raModel) check(t *rapid.T) {
	h.compare(t, "the last step")
	// the getters hand out copies: changing what they return changes nothing
	if ls := h.a.Lines(); len(ls) > 0 {
		ls[0].Quantity += 100
	}
	if tn := h.a.TrackingNumbers(); len(tn) > 0 {
		tn[0] = "changed"
	}
	h.compare(t, "changing the returned lines and tracking numbers")
	if h.a.Expired(h.at.Add(modelTTL)) {
		t.Fatalf("expired exactly at expiresAt: the TTL end is inclusive")
	}
	if got := h.a.Expired(h.at.Add(modelTTL + time.Nanosecond)); got != (h.state == ra.StateAuthorized) {
		t.Fatalf("Expired just after the TTL = %v in state %s: only an untouched AUTHORIZED lapses", got, h.state)
	}
	snap := h.a.Snapshot()
	back, err := ra.Restore(rezone(snap))
	if err != nil {
		t.Fatalf("the aggregate reached a state Restore refuses: %v (%+v)", err, snap)
	}
	if !reflect.DeepEqual(back.Snapshot(), snap) || len(back.Events()) != 0 {
		t.Fatalf("Restore(Snapshot()) in another zone differs:\n%+v\n%+v", back.Snapshot(), snap)
	}
	if !reflect.DeepEqual(viewOfAuthorization(back), h.want()) {
		t.Fatalf("the restored aggregate drifted from the model: %+v", viewOfAuthorization(back))
	}
}

func runReturnAuthorizationModel(t *rapid.T, cov *modelCoverage) {
	h := &raModel{cov: cov, now: propT0}
	for h.a == nil {
		h.authorize(t)
	}
	cov.repeat(t, map[string]func(*rapid.T){
		"authorize": h.authorize, "link": h.link, "link2": h.link, "transit": h.transit, "receive": h.receive,
		"cancel": h.cancel, "pickupFailed": h.pickupFailed,
	}, h.check, func() string { return string(h.state) })
}

// TestReturnAuthorizationModelProp: random commands, legal and illegal, against authorizations built by
// Authorize (valid inputs and inputs with one broken rule), checked against an independent model of the
// documented lifecycle (ADR 0002): each refusal is the documented error class and changes nothing, each
// accepted command moves the state, version, tracking list and closedAt as the model says and raises exactly
// the event the model builds (no event for transit and pickup failure), and every reachable state survives
// Restore(Snapshot()) with its instants in another zone.
func TestReturnAuthorizationModelProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) { runReturnAuthorizationModel(rt, nil) })
}

// TestReturnAuthorizationModelPropCoverage: the generator of TestReturnAuthorizationModelProp reaches every
// state and every accepted and refused outcome (three pooled runs at rapid's default 100 checks).
func TestReturnAuthorizationModelPropCoverage(t *testing.T) {
	cov := newModelCoverage()
	for range 3 {
		rapid.Check(t, func(rt *rapid.T) { runReturnAuthorizationModel(rt, cov) })
	}
	outcomes := []string{
		"ok:authorize:KEEP:DROP_OFF", "ok:authorize:NEAREST_RETURNS_CENTER:DROP_OFF", "ok:authorize:ORIGIN_NODE:DROP_OFF",
		"ok:authorize:NEAREST_RETURNS_CENTER:PICKUP", "ok:authorize:ORIGIN_NODE:PICKUP",
		"ok:link", "refused:link:state", "refused:link:invalid", "refused:link:dup", "refused:link:full",
		"ok:transit", "refused:transit:state", "refused:transit:no-label",
		"ok:receive", "refused:receive:state", "refused:receive:node",
		"ok:receive-from:AUTHORIZED", "ok:receive-from:IN_TRANSIT",
		"ok:cancel:SHOPPER_REQUESTED", "ok:cancel:EXPIRED", "refused:cancel:reason", "refused:cancel:state",
		"ok:pickupFailed", "refused:pickupFailed:state", "refused:pickupFailed:method",
	}
	for _, f := range []string{"none", "item", "repeated", "negative", "zero", "over", "unknown"} {
		outcomes = append(outcomes, "refused:receive:"+f)
	}
	for f := range authorizeFaults {
		outcomes = append(outcomes, "refused:authorize:"+f)
	}
	cov.require(t, outcomes, []string{
		string(ra.StateAuthorized), string(ra.StateInTransit), string(ra.StateReceived), string(ra.StateClosedKeep),
		string(ra.StateCancelled), string(ra.StatePickupFailed),
	})
	t.Logf("outcomes %v", cov.outcomes)
}
