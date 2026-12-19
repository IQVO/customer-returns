package usecases_test

// The application-layer model test of the customer-returns service (fleet rule, section 2.8): every command
// and consumer policy of usecases.Service, driven over the in-memory adapters (one atomic Store, a rolling-back
// unit of work), checked against an independent model of the order-group view, the origin view and the
// authorizations. After every step the published events are read back through the real outbox encoder and
// cloudevents.Decode, so the CloudEvents type, subject and count on the wire are what the model predicts.
//
// Idempotency in this service has two keys:
//   - the CloudEvents id of every consumed fact (the inbox claim): a redelivered id, even with another payload,
//     changes nothing and publishes nothing (redeliver action);
//   - the REST Idempotency-Key, guarded by RequireIdempotencyKey over the Postgres pool (internal/adapters/
//     inbound/http/idempotency.go). It has no in-memory store, so it cannot run over the memory adapters;
//     the Postgres integration tests (idempotency_replay_classes_integration_test.go, cmd/api) cover it.
//     The reverse-label call carries the provider's Idempotency-Key "<authorizationId>:<packageNo>", so the
//     model's label double answers the same tracking number for the same pair, as the provider replays it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/IQVO/customer-returns/internal/adapters/kafka/cloudevents"
	kafkaout "github.com/IQVO/customer-returns/internal/adapters/outbound/kafka"
	"github.com/IQVO/customer-returns/internal/adapters/outbound/memory"
	"github.com/IQVO/customer-returns/internal/application/ports"
	"github.com/IQVO/customer-returns/internal/application/requests"
	"github.com/IQVO/customer-returns/internal/application/usecases"
	"github.com/IQVO/customer-returns/internal/application/views"
	"github.com/IQVO/customer-returns/internal/domain/network"
	ra "github.com/IQVO/customer-returns/internal/domain/returnauthorization"
	"github.com/IQVO/customer-returns/internal/domain/shared"
)

// svcTTL and svcKeepCeiling are the documented rules (ADR 0002), written out.
const (
	svcTTL         = 30 * 24 * time.Hour
	svcKeepCeiling = 1500
	svcTypePrefix  = "com.retailnetwork.commerce.customer-returns.returnauthorization."
)

var svcZone = time.FixedZone("BRT", -3*60*60)

// The seeded network: prefix 03 lies in reg-1, which has an ACTIVE returns centre; prefix 04 lies in reg-2,
// whose only returns centre is SUSPENDED; prefix 05 is assigned to no region.
var (
	svcOrders     = []string{"ord-1", "ord-2", "ord-3"}
	svcPrefixes   = []string{"03", "03", "04", "05"}
	svcGroupLines = map[int][]network.GroupLine{
		1: {{LineNo: 1, CatalogItemID: "sku-a", Quantity: 2}, {LineNo: 2, CatalogItemID: "sku-b", Quantity: 1}},
		2: {{LineNo: 1, CatalogItemID: "sku-c", Quantity: 1}},
	}
)

type svcKey struct {
	order string
	group int
}

type svcGroup struct {
	placed bool
	prefix string
	status network.GroupStatus
}

type svcOrigin struct {
	node   string
	owners map[string]string
}

type svcAuth struct {
	view views.ReturnAuthorization // the full view the model predicts
	qty  map[string]int
	pkgs []int // the package numbers whose label is linked
}

// svcWire is one event the model expects on the wire: its name, subject and some data members.
type svcWire struct {
	name    string
	subject string
	data    map[string]string
}

type svcConsumed struct {
	id   string
	kind string
}

type svcModel struct {
	cov     *modelCoverage
	svc     *usecases.Service
	store   *memory.Store
	clock   *memory.Clock
	metrics *countingMetrics
	repo    *memory.AuthorizationRepository
	enc     *kafkaout.Encoder

	now            time.Time
	groups         map[svcKey]*svcGroup
	origins        map[svcKey]*svcOrigin
	auths          map[ra.ID]*svcAuth
	ids            []ra.ID
	consumed       []svcConsumed
	nEvent         int
	events         int
	facts          int
	labelCalls     int
	labelDown      bool
	authorized     map[string]int
	metricsApplied []int
}

func newSvcModel(t *rapid.T, cov *modelCoverage) *svcModel {
	store := memory.NewStore()
	clock := &memory.Clock{}
	clock.Set(t0)
	h := &svcModel{
		cov: cov, store: store, clock: clock, metrics: newCountingMetrics(), repo: memory.NewAuthorizationRepository(store),
		enc: kafkaout.NewEncoder(), now: t0, groups: map[svcKey]*svcGroup{}, origins: map[svcKey]*svcOrigin{},
		auths: map[ra.ID]*svcAuth{}, authorized: map[string]int{},
	}
	store.LabelResponse(func(in requests.IssueReturnLabel) (requests.ReturnLabel, error) {
		if h.labelDown {
			return requests.ReturnLabel{}, ports.ErrLabelUnavailable
		}
		return requests.ReturnLabel{TrackingNumber: svcTracking(in.ReturnAuthorizationID, in.PackageNo), Carrier: "RN-GROUND"}, nil
	})
	h.svc = usecases.New(usecases.Deps{
		UoW: memory.NewUnitOfWork(store), Authorizations: h.repo, Groups: memory.NewGroupViewRepository(store),
		Network: memory.NewNetworkViewRepository(store), Outcomes: memory.NewOutcomeFacts(store),
		Labels: memory.NewLabelIssuer(store), Outbox: memory.NewOutbox(store), Inbox: memory.NewInbox(store),
		Metrics: h.metrics, Clock: clock, IDs: memory.NewSequentialIDs(),
	}, usecases.Config{})
	h.seed(t)
	return h
}

// svcTracking is the provider's answer for one (authorization, package) pair: the same pair is the same
// Idempotency-Key, so it is the same label.
func svcTracking(id ra.ID, packageNo int) string { return fmt.Sprintf("RN-%s-%d", id, packageNo) }

func (h *svcModel) seed(t *rapid.T) {
	ctx := context.Background()
	steps := []func(id string) error{
		func(id string) error {
			return h.svc.OnNodeRegistered(ctx, id, "NodeRegistered", requests.NodeRegistered{NodeID: "node-rc-1", NodeType: network.TypeReturnsCenter, RegionID: "reg-1"})
		},
		func(id string) error {
			return h.svc.OnNodeStatus(ctx, id, "NodeActivated", requests.NodeStatus{NodeID: "node-rc-1", Lifecycle: network.NodeActive, At: t0})
		},
		func(id string) error {
			return h.svc.OnNodeRegistered(ctx, id, "NodeRegistered", requests.NodeRegistered{NodeID: "node-rc-2", NodeType: network.TypeReturnsCenter, RegionID: "reg-2"})
		},
		func(id string) error {
			return h.svc.OnNodeStatus(ctx, id, "NodeSuspended", requests.NodeStatus{NodeID: "node-rc-2", Lifecycle: network.NodeSuspended, At: t0})
		},
		func(id string) error {
			return h.svc.OnPrefixFact(ctx, id, requests.PrefixFact{PostalPrefix: "03", RegionID: "reg-1", AssignmentVersion: 1})
		},
		func(id string) error {
			return h.svc.OnPrefixFact(ctx, id, requests.PrefixFact{PostalPrefix: "04", RegionID: "reg-2", AssignmentVersion: 1})
		},
	}
	for _, step := range steps {
		h.consume(t, "seed", step)
	}
}

// consume delivers one consumed fact under a fresh CloudEvents id: the policy acknowledges it (nil).
func (h *svcModel) consume(t *rapid.T, kind string, deliver func(id string) error) {
	h.nEvent++
	id := fmt.Sprintf("evt-%d", h.nEvent)
	if err := deliver(id); err != nil {
		t.Fatalf("%s %s: %v", kind, id, err)
	}
	h.consumed = append(h.consumed, svcConsumed{id: id, kind: kind})
}

func (h *svcModel) instant(t *rapid.T) time.Time {
	if rapid.Bool().Draw(t, "zoned") {
		return h.now.In(svcZone)
	}
	return h.now
}

func (h *svcModel) group(k svcKey) *svcGroup {
	if h.groups[k] == nil {
		h.groups[k] = &svcGroup{}
	}
	return h.groups[k]
}

// ---------------------------------------------------------------- consumed facts

func (h *svcModel) place(t *rapid.T) {
	h.placeAs(t, rapid.SampledFrom(svcOrders).Draw(t, "order"), rapid.SampledFrom(svcPrefixes).Draw(t, "prefix"))
}

func (h *svcModel) placeAs(t *rapid.T, order, prefix string) {
	h.consume(t, "place", func(id string) error {
		return h.svc.OnOrderPlaced(context.Background(), id, requests.OrderPlaced{
			OrderID: order, DestinationPostalPrefix: prefix, PlacedAt: h.now,
			Groups: []requests.PlacedGroup{
				{GroupNo: 1, WitnessNodeID: "node-fc-1", Lines: slices.Clone(svcGroupLines[1])},
				{GroupNo: 2, WitnessNodeID: "node-fc-1", Lines: slices.Clone(svcGroupLines[2])},
			},
		})
	})
	for _, g := range []int{1, 2} {
		row := h.group(svcKey{order, g})
		row.placed, row.prefix = true, prefix
		if row.status == "" {
			row.status = network.GroupPromised // a status a notice already set is never demoted
		}
	}
	h.expectEvents(t, "place", nil)
}

// deliver is the common journey: an order placed, then both its groups delivered (each fact checked as above).
func (h *svcModel) deliver(t *rapid.T) {
	order, prefix := rapid.SampledFrom(svcOrders).Draw(t, "order"), rapid.SampledFrom(svcPrefixes).Draw(t, "prefix")
	h.placeAs(t, order, prefix)
	for _, g := range []int{1, 2} {
		h.noticeAs(t, order, g, "GROUP_DELIVERED")
	}
}

var svcFamilies = map[string]network.GroupStatus{
	"GROUP_SHIPPED": network.GroupShipped, "GROUP_DELIVERED": network.GroupDelivered,
	"GROUP_LOST": network.GroupLost, "GROUP_RETURNED": network.GroupReturned,
}

func (h *svcModel) notice(t *rapid.T) {
	order, g := rapid.SampledFrom(svcOrders).Draw(t, "order"), rapid.IntRange(1, 2).Draw(t, "group")
	family := rapid.SampledFrom([]string{"GROUP_DELIVERED", "GROUP_SHIPPED", "GROUP_LOST", "GROUP_RETURNED", "GROUP_DELAYED"}).Draw(t, "family")
	h.noticeAs(t, order, g, family)
}

func (h *svcModel) noticeAs(t *rapid.T, order string, g int, family string) {
	h.consume(t, "notice", func(id string) error {
		return h.svc.OnNoticeDecided(context.Background(), id, requests.NoticeDecided{OrderID: order, GroupNo: g, Family: family})
	})
	if status, ok := svcFamilies[family]; ok {
		h.group(svcKey{order, g}).status = status
	}
	h.expectEvents(t, "notice", nil)
}

func (h *svcModel) origin(t *rapid.T) {
	k := svcKey{rapid.SampledFrom(svcOrders).Draw(t, "order"), rapid.SampledFrom([]int{1, 1, 2}).Draw(t, "group")}
	// an empty owner (an operator-owned line) never erases an owner a release already named
	owners := rapid.SampledFrom([]map[string]string{
		nil, {"sku-a": "sel-1"}, {"sku-a": "sel-1"}, {"sku-b": "sel-2", "sku-c": "sel-3"}, {"sku-a": ""}, {"sku-a": "", "sku-c": ""},
	}).Draw(t, "owners")
	h.consume(t, "origin", func(id string) error {
		return h.svc.OnOriginFact(context.Background(), id, "FulfillmentLocked", requests.OriginFact{
			OrderID: k.order, GroupNo: k.group, NodeID: "node-fc-1", Locked: true, Owners: owners,
		})
	})
	o := h.origins[k]
	if o == nil {
		o = &svcOrigin{owners: map[string]string{}}
		h.origins[k] = o
	}
	o.node = "node-fc-1"
	for item, owner := range owners {
		if owner != "" {
			o.owners[item] = owner
		}
	}
	h.expectEvents(t, "origin", nil)
}

// svcState is everything a redelivered fact could touch.
type svcState struct {
	Groups  any
	Origins map[svcKey]network.GroupOrigin
	Nodes   []network.Node
	Auths   map[ra.ID]ra.Snapshot
	Events  int
	Facts   int
}

func (h *svcModel) state(t *rapid.T) svcState {
	ctx := context.Background()
	s := svcState{Groups: h.store.Groups(), Origins: map[svcKey]network.GroupOrigin{}, Auths: map[ra.ID]ra.Snapshot{},
		Events: len(h.store.Events()), Facts: len(h.store.OutcomeFactRows())}
	for _, o := range svcOrders {
		for _, g := range []int{1, 2} {
			if row, err := h.store.NetworkSaver().Origin(ctx, o, g); err == nil {
				s.Origins[svcKey{o, g}] = row
			}
		}
	}
	for _, n := range []string{"node-rc-1", "node-rc-2"} {
		row, err := h.store.NetworkSaver().Node(ctx, n)
		if err != nil {
			t.Fatalf("seeded node %s is gone: %v", n, err)
		}
		s.Nodes = append(s.Nodes, row)
	}
	for _, id := range h.ids {
		a, err := h.repo.Get(ctx, id)
		if err != nil {
			t.Fatalf("Get(%s): %v", id, err)
		}
		s.Auths[id] = a.Snapshot()
	}
	return s
}

// redeliver re-sends an id already consumed, with ANOTHER payload of its kind: the inbox claim makes it a
// no-op, so nothing anywhere changes and nothing is published.
func (h *svcModel) redeliver(t *rapid.T) {
	c := rapid.SampledFrom(h.consumed).Draw(t, "redelivered")
	ctx := context.Background()
	before := h.state(t)
	var err error
	switch c.kind {
	case "place":
		err = h.svc.OnOrderPlaced(ctx, c.id, requests.OrderPlaced{OrderID: "ord-1", DestinationPostalPrefix: "05",
			Groups: []requests.PlacedGroup{{GroupNo: 1, Lines: []network.GroupLine{{LineNo: 7, CatalogItemID: "sku-x", Quantity: 9}}}}})
	case "notice":
		err = h.svc.OnNoticeDecided(ctx, c.id, requests.NoticeDecided{OrderID: "ord-1", GroupNo: 1, Family: "GROUP_LOST"})
	case "origin":
		err = h.svc.OnOriginFact(ctx, c.id, "FulfillmentLocked", requests.OriginFact{OrderID: "ord-1", GroupNo: 1, NodeID: "node-fc-9"})
	case "outcome":
		err = h.svc.OnOutcomeSubmitted(ctx, c.id, requests.OutcomeSubmitted{AuthorizationID: h.anyID(t), NodeID: "node-rc-1",
			ReceivedAt: h.now, Lines: []requests.OutcomeLine{{CatalogItemID: "sku-a", QtyRestockable: 1}}})
	default:
		err = h.svc.OnNodeStatus(ctx, c.id, "NodeRetired", requests.NodeStatus{NodeID: "node-rc-1", Lifecycle: network.NodeRetired, At: h.now.Add(time.Hour)})
	}
	if err != nil {
		t.Fatalf("redelivered %s %s: %v", c.kind, c.id, err)
	}
	if after := h.state(t); !reflect.DeepEqual(after, before) {
		t.Fatalf("redelivering %s %s changed the service state:\n%+v\n%+v", c.kind, c.id, before, after)
	}
	h.cov.ran("redeliver:" + c.kind)
}

// ---------------------------------------------------------------- authorize

// svcRequest draws an authorization request: mostly what the group allows, sometimes one broken rule.
func (h *svcModel) svcRequest(t *rapid.T) requests.AuthorizeReturn {
	req := requests.AuthorizeReturn{
		OrderID: rapid.SampledFrom(svcOrders).Draw(t, "order"), GroupNo: rapid.IntRange(1, 2).Draw(t, "group"),
		Reason: rapid.SampledFrom([]ra.Reason{ra.ReasonDefective, ra.ReasonWrongItem, ra.ReasonOther}).Draw(t, "reason"),
		Method: rapid.SampledFrom([]ra.Method{ra.MethodDropOff, ra.MethodDropOff, "", ra.MethodPickup}).Draw(t, "method"),
	}
	for _, l := range svcGroupLines[req.GroupNo] {
		if len(req.Lines) > 0 && rapid.Bool().Draw(t, "skipLine") {
			continue
		}
		line := requests.AuthorizeLine{LineNo: l.LineNo}
		if rapid.IntRange(0, 3).Draw(t, "priced") > 0 {
			c := rapid.SampledFrom([]int64{0, 500, 750, 1500, 1501, 2000, 2000}).Draw(t, "price")
			line.UnitPriceCents = &c
		}
		req.Lines = append(req.Lines, line)
	}
	if req.Method == ra.MethodPickup {
		start := h.now.Add(time.Duration(rapid.SampledFrom([]int{0, 1, 24}).Draw(t, "startH")) * time.Hour)
		req.PickupStart, req.PickupEnd = start, start.Add(time.Duration(rapid.IntRange(1, 48).Draw(t, "lenH"))*time.Hour)
		if rapid.IntRange(0, 3).Draw(t, "endAtExpiry") == 0 {
			req.PickupEnd = h.now.Add(svcTTL)
		}
	}
	switch rapid.IntRange(0, 17).Draw(t, "requestFault") {
	case 0:
		req.Lines = append(req.Lines, requests.AuthorizeLine{LineNo: 9})
	case 1:
		req.Lines = append(req.Lines, req.Lines[0])
	case 2:
		req.Lines = nil
	case 3:
		req.PickupStart = h.now.Add(-time.Nanosecond)
	case 4:
		req.PickupEnd = h.now.Add(svcTTL + time.Nanosecond)
	case 5:
		req.PickupEnd = req.PickupStart
	}
	return req
}

// decide is the model's own reading of ADR 0002's decision rules, in order.
func (h *svcModel) decide(req requests.AuthorizeReturn, k svcKey) (ra.Disposition, string, error) {
	total, priced := int64(0), true
	for _, l := range req.Lines {
		if l.UnitPriceCents == nil {
			priced = false
			continue
		}
		total += *l.UnitPriceCents * int64(lineOf(k.group, l.LineNo).Quantity)
	}
	if req.Method != ra.MethodPickup && priced && total <= svcKeepCeiling {
		return ra.KeepDisposition, "", nil
	}
	if h.groups[k].prefix == "03" {
		return ra.NearestReturnsCenter, "node-rc-1", nil
	}
	if o := h.origins[k]; o != nil && o.node != "" {
		return ra.OriginNode, o.node, nil
	}
	return "", "", ra.ErrNoReturnDestination
}

func lineOf(group, lineNo int) network.GroupLine {
	for _, l := range svcGroupLines[group] {
		if l.LineNo == lineNo {
			return l
		}
	}
	return network.GroupLine{}
}

// requestValid is the model's reading of the aggregate's input rules for what the request controls.
func (h *svcModel) requestValid(req requests.AuthorizeReturn) bool {
	seen := map[int]bool{}
	for _, l := range req.Lines {
		if seen[l.LineNo] {
			return false
		}
		seen[l.LineNo] = true
	}
	if len(req.Lines) == 0 {
		return false
	}
	if req.Method != ra.MethodPickup {
		return req.PickupStart.IsZero() && req.PickupEnd.IsZero()
	}
	return !req.PickupStart.IsZero() && !req.PickupEnd.IsZero() && req.PickupStart.Before(req.PickupEnd) &&
		!req.PickupStart.Before(h.now) && !req.PickupEnd.After(h.now.Add(svcTTL))
}

func (h *svcModel) predictAuthorize(req requests.AuthorizeReturn) (string, *svcAuth, error) {
	k := svcKey{req.OrderID, req.GroupNo}
	g := h.groups[k]
	if g == nil || (g.status != network.GroupShipped && g.status != network.GroupDelivered) {
		return "not-shipped", nil, ports.ErrGroupNotShipped
	}
	for _, l := range req.Lines {
		if !g.placed || lineOf(k.group, l.LineNo).LineNo == 0 {
			return "unknown-line", nil, ports.ErrUnknownLine
		}
	}
	disposition, dest, err := h.decide(req, k)
	if err != nil {
		return "no-destination", nil, err
	}
	if !h.requestValid(req) {
		return "invalid", nil, shared.ErrValidation
	}
	return "", h.newAuth(req, k, disposition, dest), nil
}

func (h *svcModel) newAuth(req requests.AuthorizeReturn, k svcKey, disposition ra.Disposition, dest string) *svcAuth {
	at := h.now.UTC()
	method := req.Method
	if method == "" {
		method = ra.MethodDropOff
	}
	origin := h.origins[k]
	a := &svcAuth{qty: map[string]int{}, view: views.ReturnAuthorization{
		OrderID: req.OrderID, GroupNo: req.GroupNo, Reason: req.Reason, Disposition: disposition, Method: method,
		State: ra.StateAuthorized, Lines: []views.Line{}, DestinationNodeID: dest,
		PickupWindowStart: utcIfSet(req.PickupStart), PickupWindowEnd: utcIfSet(req.PickupEnd),
		TrackingNumbers: []string{}, AuthorizedAt: at, ExpiresAt: at.Add(svcTTL), Version: 1,
	}}
	if origin != nil {
		a.view.OriginNodeID = origin.node
	}
	if disposition == ra.KeepDisposition {
		a.view.State, a.view.ClosedAt = ra.StateClosedKeep, at
	}
	for _, l := range req.Lines {
		gl := lineOf(k.group, l.LineNo)
		owner := ""
		if origin != nil {
			owner = origin.owners[gl.CatalogItemID]
		}
		a.view.Lines = append(a.view.Lines, views.Line{LineNo: gl.LineNo, CatalogItemID: gl.CatalogItemID, Quantity: gl.Quantity,
			UnitPriceCents: l.UnitPriceCents, OwnerRef: owner})
		a.view.PricesAbsent = a.view.PricesAbsent || l.UnitPriceCents == nil
		a.qty[gl.CatalogItemID] += gl.Quantity
	}
	return a
}

func utcIfSet(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.UTC()
}

func (h *svcModel) authorize(t *rapid.T) {
	req := h.svcRequest(t)
	label, a, want := h.predictAuthorize(req)
	got, err := h.svc.AuthorizeReturn(context.Background(), req)
	if want != nil {
		if !errors.Is(err, want) {
			t.Fatalf("AuthorizeReturn (%s) answered %v, want %v", label, err, want)
		}
		h.expectEvents(t, "refused authorize", nil)
		h.cov.ran("refused:authorize:" + label)
		return
	}
	if err != nil {
		t.Fatalf("AuthorizeReturn refused %+v: %v", req, err)
	}
	if _, taken := h.auths[got.AuthorizationID]; taken || !shared.ValidID(string(got.AuthorizationID)) {
		t.Fatalf("AuthorizeReturn answered the id %q, not a fresh one", got.AuthorizationID)
	}
	a.view.AuthorizationID = got.AuthorizationID
	if !reflect.DeepEqual(got, a.view) {
		t.Fatalf("AuthorizeReturn answered\n %+v\nwant\n %+v", got, a.view)
	}
	h.auths[got.AuthorizationID], h.ids = a, append(h.ids, got.AuthorizationID)
	h.authorized[string(a.view.Disposition)]++
	h.expectEvents(t, "authorize", []svcWire{{name: "ReturnAuthorized", subject: string(got.AuthorizationID),
		data: map[string]string{"disposition": string(a.view.Disposition), "orderId": req.OrderID}}})
	h.cov.ran("ok:authorize:" + string(a.view.Disposition))
}

// ---------------------------------------------------------------- label / cancel

const svcUnknownID = ra.ID("ret-unknown")

func (h *svcModel) anyID(t *rapid.T) ra.ID {
	if len(h.ids) == 0 || rapid.IntRange(0, 9).Draw(t, "unknownID") == 0 {
		return svcUnknownID
	}
	if open := h.openIDs(); len(open) > 0 && rapid.Bool().Draw(t, "preferOpen") {
		return rapid.SampledFrom(open).Draw(t, "openID")
	}
	return rapid.SampledFrom(h.ids).Draw(t, "id")
}

// openIDs are the authorizations still AUTHORIZED, in creation order.
func (h *svcModel) openIDs() []ra.ID {
	var open []ra.ID
	for _, id := range h.ids {
		if h.auths[id].view.State == ra.StateAuthorized {
			open = append(open, id)
		}
	}
	return open
}

// expired is the documented lazy expiry: an untouched AUTHORIZED authorization past its TTL.
func (h *svcModel) expired(a *svcAuth) bool {
	return a.view.State == ra.StateAuthorized && h.now.After(a.view.ExpiresAt)
}

// close moves the model authorization to a terminal state and returns the event it publishes.
func (h *svcModel) closeAs(id ra.ID, a *svcAuth, state ra.State, at time.Time, reason ra.CancelReason) svcWire {
	a.view.State, a.view.ClosedAt = state, at.UTC()
	a.view.Version++
	if state == ra.StateReceived {
		return svcWire{name: "ReturnCompleted", subject: string(id)}
	}
	return svcWire{name: "ReturnCancelled", subject: string(id), data: map[string]string{"reason": string(reason)}}
}

func (h *svcModel) predictLabel(id ra.ID, pkg int) (string, []svcWire, error) {
	a := h.auths[id]
	switch {
	case pkg < 1 || pkg > 5:
		return "package", nil, shared.ErrValidation
	case a == nil:
		return "not-found", nil, ports.ErrNotFound
	case h.expired(a):
		return "expired", []svcWire{h.closeAs(id, a, ra.StateCancelled, h.now, ra.CancelExpired)}, usecases.ErrAuthorizationExpired
	case a.view.State != ra.StateAuthorized:
		return "state", nil, shared.ErrIllegalTransition
	}
	h.labelCalls++
	tn := svcTracking(id, pkg)
	switch {
	case h.labelDown:
		return "unavailable", nil, ports.ErrLabelUnavailable
	case slices.Contains(a.view.TrackingNumbers, tn):
		return "dup", nil, shared.ErrIllegalTransition
	}
	a.view.TrackingNumbers = append(a.view.TrackingNumbers, tn)
	a.pkgs = append(a.pkgs, pkg)
	a.view.Version++
	return "", []svcWire{{name: "ReturnLabelIssued", subject: string(id),
		data: map[string]string{"trackingNumber": tn, "destinationNodeId": a.view.DestinationNodeID}}}, nil
}

func (h *svcModel) label(t *rapid.T) {
	h.labelWith(t, h.anyID(t), rapid.SampledFrom([]int{1, 1, 1, 2, 2, 3, 4, 5, 0, 6}).Draw(t, "packageNo"))
}

// relabel asks again for a package whose label is already linked: the provider replays the same tracking
// number under the same Idempotency-Key, and the aggregate refuses it as already linked.
func (h *svcModel) relabel(t *rapid.T) {
	var linked []ra.ID
	for _, id := range h.openIDs() {
		if len(h.auths[id].pkgs) > 0 {
			linked = append(linked, id)
		}
	}
	if len(linked) == 0 {
		h.label(t)
		return
	}
	id := rapid.SampledFrom(linked).Draw(t, "relabelID")
	h.labelWith(t, id, rapid.SampledFrom(h.auths[id].pkgs).Draw(t, "relabelPackage"))
}

func (h *svcModel) labelWith(t *rapid.T, id ra.ID, pkg int) {
	calls := h.labelCalls
	label, wire, want := h.predictLabel(id, pkg)
	got, err := h.svc.IssueLabel(context.Background(), requests.IssueLabel{AuthorizationID: id, PackageNo: pkg})
	h.answer(t, "label", label, want, err, got, id, wire)
	if h.labelCalls > calls {
		issued := h.store.IssuedLabels()
		wantCall := requests.IssueReturnLabel{ReturnAuthorizationID: id, OrderID: h.auths[id].view.OrderID, PackageNo: pkg,
			DestinationNodeID: h.auths[id].view.DestinationNodeID}
		if len(issued) != h.labelCalls || issued[len(issued)-1] != wantCall {
			t.Fatalf("label calls %+v, want %d ending with %+v", issued, h.labelCalls, wantCall)
		}
	}
}

// answer checks one command's answer against the model: the error class, the returned view (the model's on
// success and on the committed expiry refusal) and the events published.
func (h *svcModel) answer(t *rapid.T, name, label string, want, err error, got views.ReturnAuthorization, id ra.ID, wire []svcWire) {
	if !errors.Is(err, want) || (want == nil && err != nil) {
		t.Fatalf("%s %s (%s) answered %v, want %v", name, id, label, err, want)
	}
	if want == nil || errors.Is(want, usecases.ErrAuthorizationExpired) {
		if !reflect.DeepEqual(got, h.auths[id].view) {
			t.Fatalf("%s %s answered\n %+v\nwant\n %+v", name, id, got, h.auths[id].view)
		}
	}
	h.expectEvents(t, name, wire)
	if want != nil {
		h.cov.ran("refused:" + name + ":" + label)
		return
	}
	h.cov.ran("ok:" + name + label)
}

func (h *svcModel) cancel(t *rapid.T) {
	id := h.anyID(t)
	a := h.auths[id]
	var (
		label string
		want  error
		wire  []svcWire
	)
	switch {
	case a == nil:
		label, want = "not-found", ports.ErrNotFound
	case a.view.State != ra.StateAuthorized:
		label, want = "state", shared.ErrIllegalTransition
	case h.expired(a):
		label, wire = ":EXPIRED", []svcWire{h.closeAs(id, a, ra.StateCancelled, h.now, ra.CancelExpired)}
	default:
		if rapid.IntRange(0, 2).Draw(t, "cancelNow") > 0 {
			return // a shopper cancel is the end of an authorization: gated so runs reach labels and outcomes
		}
		label, wire = ":SHOPPER_REQUESTED", []svcWire{h.closeAs(id, a, ra.StateCancelled, h.now, ra.CancelShopperRequested)}
	}
	got, err := h.svc.CancelReturn(context.Background(), requests.CancelReturn{AuthorizationID: id})
	h.answer(t, "cancel", label, want, err, got, id, wire)
}

// ---------------------------------------------------------------- outcome

// svcOutcomeLines draws a graded outcome over the authorization's items, then breaks at most one rule.
func svcOutcomeLines(t *rapid.T, qty map[string]int) ([]requests.OutcomeLine, string) {
	var lines []requests.OutcomeLine
	for _, item := range slices.Sorted(func(yield func(string) bool) {
		for k := range qty {
			if !yield(k) {
				return
			}
		}
	}) {
		if len(lines) > 0 && rapid.Bool().Draw(t, "skip "+item) {
			continue
		}
		total := rapid.SampledFrom([]int{1, qty[item]}).Draw(t, "total "+item)
		good := rapid.IntRange(0, total).Draw(t, "good "+item)
		lines = append(lines, requests.OutcomeLine{CatalogItemID: item, QtyRestockable: good, QtyUnsellable: total - good})
	}
	if len(lines) == 0 {
		lines = []requests.OutcomeLine{{CatalogItemID: "sku-a", QtyRestockable: 1}}
	}
	fault := rapid.SampledFrom([]string{"", "", "", "extra", "over", "negative", "repeated", "zero", "repeated-over", "foreign"}).Draw(t, "outcomeFault")
	first := lines[0]
	switch fault {
	case "extra":
		lines = append(lines, requests.OutcomeLine{CatalogItemID: "sku-z", QtyUnsellable: 1})
	case "over":
		lines[0].QtyRestockable = qty[first.CatalogItemID] + 1
	case "negative":
		lines[0].QtyRestockable, lines[0].QtyUnsellable = -1, 2
	case "repeated":
		lines = append(lines, first)
	case "zero":
		lines[0].QtyRestockable, lines[0].QtyUnsellable = 0, 0
	case "foreign":
		lines = []requests.OutcomeLine{{CatalogItemID: "sku-z", QtyRestockable: 1}} // nothing the authorization covers
	case "repeated-over":
		lines = append(lines, requests.OutcomeLine{CatalogItemID: first.CatalogItemID, QtyRestockable: qty[first.CatalogItemID] + 1})
	}
	return lines, fault
}

// svcSplit is the documented split: a line fits when the authorization covers its item for the whole
// quantity (and the quantity is positive); every other line is unexpected and never restocked.
func svcSplit(lines []requests.OutcomeLine, qty map[string]int) (known []requests.OutcomeLine, unexpected int) {
	for _, l := range lines {
		total := l.QtyRestockable + l.QtyUnsellable
		if total > 0 && qty[l.CatalogItemID] >= total {
			known = append(known, l)
		} else {
			unexpected++
		}
	}
	return known, unexpected
}

// svcApplicable is the aggregate's rule for the lines that fit: a valid node, each item once, no negative.
func svcApplicable(known []requests.OutcomeLine, node string) bool {
	seen := map[string]bool{}
	for _, l := range known {
		if seen[l.CatalogItemID] || l.QtyRestockable < 0 || l.QtyUnsellable < 0 {
			return false
		}
		seen[l.CatalogItemID] = true
	}
	return node == "node-rc-1"
}

// predictOutcome returns the outcome label, the events and the number of fact lines flagged unexpected.
func (h *svcModel) predictOutcome(id ra.ID, lines []requests.OutcomeLine, node string, at time.Time) (string, []svcWire, int) {
	a := h.auths[id]
	if a == nil {
		return "unknown", nil, len(lines)
	}
	var wire []svcWire
	label := ""
	if h.expired(a) {
		wire, label = append(wire, h.closeAs(id, a, ra.StateCancelled, h.now, ra.CancelExpired)), "expired-"
	}
	known, unexpected := svcSplit(lines, a.qty)
	open := a.view.State == ra.StateAuthorized || a.view.State == ra.StateInTransit
	switch {
	case !open:
		return label + "closed", wire, unexpected
	case len(known) == 0:
		return label + "nothing-fits", wire, unexpected
	case !svcApplicable(known, node):
		return label + "refused", wire, len(lines)
	}
	h.metricsApplied = append(h.metricsApplied, unexpected)
	w := h.closeAs(id, a, ra.StateReceived, at, "")
	w.data = map[string]string{"nodeId": node, "lines": fmt.Sprint(len(known)), "outcome": "RECEIVED"}
	return label + "completed", append(wire, w), unexpected
}

func (h *svcModel) outcome(t *rapid.T) {
	id := h.anyID(t)
	qty := map[string]int{"sku-a": 2}
	if a := h.auths[id]; a != nil {
		qty = a.qty
	}
	lines, fault := svcOutcomeLines(t, qty)
	node := rapid.SampledFrom([]string{"node-rc-1", "node-rc-1", "node-rc-1", ""}).Draw(t, "node")
	at := h.instant(t)
	label, wire, unexpected := h.predictOutcome(id, lines, node, at)
	h.consume(t, "outcome", func(eventID string) error {
		return h.svc.OnOutcomeSubmitted(context.Background(), eventID, requests.OutcomeSubmitted{
			AuthorizationID: id, NodeID: node, ReceivedAt: at, Lines: lines,
		})
	})
	h.facts++
	h.expectEvents(t, "outcome", wire)
	h.checkFact(t, id, node, lines, unexpected)
	h.cov.ran("outcome:" + label)
	if fault != "" {
		h.cov.ran("outcome-fault:" + fault)
	}
}

// checkFact: every consumed outcome records exactly one fact, carrying every submitted line, the unexpected
// ones flagged.
func (h *svcModel) checkFact(t *rapid.T, id ra.ID, node string, lines []requests.OutcomeLine, unexpected int) {
	facts := h.store.OutcomeFactRows()
	if len(facts) != h.facts {
		t.Fatalf("%d outcome facts recorded, want %d", len(facts), h.facts)
	}
	f := facts[len(facts)-1]
	flagged := 0
	for _, l := range f.Lines {
		if l.Unexpected {
			flagged++
		}
	}
	if f.AuthorizationID != id || f.NodeID != node || len(f.Lines) != len(lines) || flagged != unexpected {
		t.Fatalf("outcome fact %+v for %d submitted lines (%d unexpected) of %s", f, len(lines), unexpected, id)
	}
}

// ---------------------------------------------------------------- clock / label provider

func (h *svcModel) advance(t *rapid.T) {
	next := h.now.Add(time.Duration(rapid.SampledFrom([]int{0, 1, 24, 240}).Draw(t, "hours")) * time.Hour)
	if open := h.openIDs(); len(open) > 0 && rapid.Bool().Draw(t, "toExpiry") {
		// exactly at a live authorization's expiry (still valid) or one nanosecond after it (lapsed)
		a := h.auths[rapid.SampledFrom(open).Draw(t, "expiring")]
		next = a.view.ExpiresAt.Add(time.Duration(rapid.IntRange(0, 1).Draw(t, "pastBy")))
	}
	if next.After(h.now) {
		h.now = next
		h.clock.Set(next)
	}
}

func (h *svcModel) toggleLabels(t *rapid.T) {
	h.labelDown = rapid.IntRange(0, 2).Draw(t, "labelDown") == 0
}

// ---------------------------------------------------------------- wire + invariant

// expectEvents decodes the events published since the last check through the real outbox encoder and
// cloudevents.Decode, and compares type, subject and the named data members with the model.
func (h *svcModel) expectEvents(t *rapid.T, after string, want []svcWire) {
	all := h.store.Events()
	if len(all) != h.events+len(want) {
		t.Fatalf("after %s %d events were published, want %d (%v)", after, len(all)-h.events, len(want), want)
	}
	msgs, err := h.enc.Encode(all[h.events:]...)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	for i, m := range msgs {
		e, err := cloudevents.Decode(m.Value)
		if err != nil {
			t.Fatalf("published event %d is not a CloudEvent: %v", i, err)
		}
		var data map[string]any
		if err := json.Unmarshal(e.Data(), &data); err != nil {
			t.Fatalf("data of %s: %v", e.Type(), err)
		}
		if e.SpecVersion() != "1.0" || e.Type() != svcTypePrefix+want[i].name || e.Subject() != want[i].subject {
			t.Fatalf("after %s published %s %s %s, want %s for %s", after, e.SpecVersion(), e.Type(), e.Subject(), want[i].name, want[i].subject)
		}
		for k, v := range want[i].data {
			got := fmt.Sprint(data[k])
			if lines, ok := data[k].([]any); ok {
				got = fmt.Sprint(len(lines))
			}
			if got != v {
				t.Fatalf("%s data %s = %q, want %q", want[i].name, k, got, v)
			}
		}
	}
	h.events = len(all)
}

func (h *svcModel) check(t *rapid.T) {
	ctx := context.Background()
	for _, id := range h.ids {
		a, err := h.repo.Get(ctx, id)
		if err != nil {
			t.Fatalf("Get(%s): %v", id, err)
		}
		if got := views.FromAuthorization(a); !reflect.DeepEqual(got, h.auths[id].view) {
			t.Fatalf("stored %s drifted from the model:\n %+v\n %+v", id, got, h.auths[id].view)
		}
		h.cov.reached(string(h.auths[id].view.State))
	}
	if _, err := h.repo.Get(ctx, svcUnknownID); !errors.Is(err, ports.ErrNotFound) {
		t.Fatalf("an id never authorized answers %v", err)
	}
	if len(h.store.Events()) != h.events || len(h.store.OutcomeFactRows()) != h.facts || len(h.store.IssuedLabels()) != h.labelCalls {
		t.Fatalf("store holds %d events, %d facts, %d label calls; model %d, %d, %d", len(h.store.Events()),
			len(h.store.OutcomeFactRows()), len(h.store.IssuedLabels()), h.events, h.facts, h.labelCalls)
	}
	if !reflect.DeepEqual(h.metrics.authorized, h.authorized) || !slices.Equal(h.metrics.applied, h.metricsApplied) {
		t.Fatalf("metrics %v %v, model %v %v", h.metrics.authorized, h.metrics.applied, h.authorized, h.metricsApplied)
	}
}

func runServiceModel(t *rapid.T, cov *modelCoverage) {
	h := newSvcModel(t, cov)
	// warm-up: an order whose groups are delivered, so most runs start with something to return
	for i := rapid.IntRange(1, 3).Draw(t, "warmup"); i > 0; i-- {
		h.deliver(t)
	}
	cov.repeat(t, map[string]func(*rapid.T){
		"deliver": h.deliver, "place": h.place, "notice": h.notice, "origin": h.origin, "origin2": h.origin, "redeliver": h.redeliver,
		"authorize": h.authorize, "authorize2": h.authorize, "authorize3": h.authorize, "label": h.label, "label2": h.label, "relabel": h.relabel,
		"cancel": h.cancel, "outcome": h.outcome, "outcome2": h.outcome, "advance": h.advance, "advance2": h.advance,
		"toggleLabels": h.toggleLabels,
	}, h.check)
}

// TestServiceModelProp: random sequences of consumed facts (orders placed, notices, origin locks, outcomes,
// redeliveries of an already consumed id), authorizations, label issues and cancellations over the memory
// adapters, checked against an independent model: every answer and error class, every stored authorization,
// every published CloudEvent (type, subject, count and key data members, decoded from the wire), the
// outcome facts, the label calls and the metrics counters. A redelivered CloudEvents id changes nothing.
func TestServiceModelProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) { runServiceModel(rt, nil) })
}

// TestServiceModelPropCoverage: the generator reaches every answer of every command (three pooled runs at
// rapid's default 100 checks). IN_TRANSIT and PICKUP_FAILED are not reachable through the service: no use case
// calls MarkInTransit or MarkPickupFailed (see PBT.md); the domain model test covers them.
func TestServiceModelPropCoverage(t *testing.T) {
	cov := newModelCoverage()
	for range 3 {
		rapid.Check(t, func(rt *rapid.T) { runServiceModel(rt, cov) })
	}
	cov.require(t, []string{
		"ok:authorize:KEEP", "ok:authorize:NEAREST_RETURNS_CENTER", "ok:authorize:ORIGIN_NODE",
		"refused:authorize:not-shipped", "refused:authorize:unknown-line", "refused:authorize:no-destination", "refused:authorize:invalid",
		"ok:label", "refused:label:package", "refused:label:not-found", "refused:label:expired", "refused:label:state",
		"refused:label:unavailable", "refused:label:dup",
		"ok:cancel:SHOPPER_REQUESTED", "ok:cancel:EXPIRED", "refused:cancel:not-found", "refused:cancel:state",
		"outcome:unknown", "outcome:completed", "outcome:closed", "outcome:nothing-fits", "outcome:refused", "outcome:expired-closed",
		"redeliver:seed", "redeliver:place", "redeliver:notice", "redeliver:origin", "redeliver:outcome",
	}, []string{string(ra.StateAuthorized), string(ra.StateClosedKeep), string(ra.StateCancelled), string(ra.StateReceived)})
	t.Logf("outcomes %v", cov.outcomes)
}
