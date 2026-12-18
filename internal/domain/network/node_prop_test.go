package network

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

var propNodeT0 = time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC)

// nodeHarness is the model of one node row fed with facts in any order: status facts carry an instant (the
// CloudEvents time), the registration carries type and region.
type nodeHarness struct {
	row Node
	// model
	lifecycle NodeLifecycle
	at        time.Time
	typ       NodeType
	region    string
}

func (h *nodeHarness) status(t *rapid.T) {
	lc := rapid.SampledFrom([]NodeLifecycle{NodeActive, NodeSuspended, NodeRetired}).Draw(t, "lifecycle")
	at := propNodeT0.Add(time.Duration(rapid.IntRange(0, 6).Draw(t, "hour")) * time.Hour)
	got, applied := h.row.WithStatus(lc, at)
	// a fact older than the one that set the lifecycle is stale; an equal instant applies (the later delivery wins)
	wantApplied := !at.Before(h.at)
	if applied != wantApplied {
		t.Fatalf("WithStatus(%s, %v) applied=%v with lifecycle instant %v", lc, at, applied, h.at)
	}
	if applied {
		h.lifecycle, h.at = lc, at
	}
	if !applied && got != h.row {
		t.Fatalf("a stale fact changed the row: %+v -> %+v", h.row, got)
	}
	h.row = got
}

func (h *nodeHarness) register(t *rapid.T) {
	typ := rapid.SampledFrom([]NodeType{TypeReturnsCenter, TypeFulfillmentCenter, TypeDeliveryStation}).Draw(t, "type")
	region := rapid.SampledFrom([]string{"region-se", "region-ne", ""}).Draw(t, "region")
	h.row = h.row.WithRegistration(typ, region)
	h.typ, h.region = typ, region
	if h.lifecycle == "" {
		h.lifecycle = NodePending
	}
}

func (h *nodeHarness) check(t *rapid.T) {
	if h.row.Lifecycle != h.lifecycle || !h.row.LifecycleAt.Equal(h.at) || h.row.Type != h.typ || h.row.RegionID != h.region {
		t.Fatalf("row %+v drifted from the model lifecycle=%s at=%v type=%s region=%q", h.row, h.lifecycle, h.at, h.typ, h.region)
	}
	if h.row.NodeID != "node-1" {
		t.Fatalf("the node id changed: %q", h.row.NodeID)
	}
}

// TestNodeFactsAnyOrderProp: whatever the order of registrations and status facts, the lifecycle is the one of the
// newest status fact (a registration never demotes it, a stale fact never undoes it), and type and region are
// those of the last registration; status facts never touch type and region.
func TestNodeFactsAnyOrderProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		h := &nodeHarness{row: Node{NodeID: "node-1"}}
		rt.Repeat(map[string]func(*rapid.T){"status": h.status, "register": h.register, "": h.check})
	})
}

// TestViewRegionOfProp: the view answers what it was built with and "" for anything else.
func TestViewRegionOfProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		m := rapid.MapOf(rapid.StringMatching(`[0-9]{2,5}`), rapid.StringMatching(`region-[a-z]{2}`)).Draw(rt, "prefixes")
		v := NewView(m)
		probe := rapid.StringMatching(`[0-9]{2,5}`).Draw(rt, "probe")
		if v.RegionOf(probe) != m[probe] {
			rt.Fatalf("RegionOf(%q) = %q, built with %q", probe, v.RegionOf(probe), m[probe])
		}
	})
}
