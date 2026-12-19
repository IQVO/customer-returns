package network

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

// nodeFact is one consumed fact of the node half of the ReturnsNetworkView.
type nodeFact struct {
	register  bool
	typ       NodeType
	region    string
	lifecycle NodeLifecycle
	at        time.Time
}

func (f nodeFact) applyTo(n Node) Node {
	if f.register {
		return n.WithRegistration(f.typ, f.region)
	}
	next, _ := n.WithStatus(f.lifecycle, f.at)
	return next
}

func drawNodeFacts(t *rapid.T) []nodeFact {
	return rapid.SliceOfN(rapid.Custom(func(t *rapid.T) nodeFact {
		if rapid.IntRange(0, 2).Draw(t, "isRegistration") == 0 {
			return nodeFact{
				register: true,
				typ:      rapid.SampledFrom([]NodeType{TypeReturnsCenter, TypeFulfillmentCenter}).Draw(t, "type"),
				region:   rapid.SampledFrom([]string{"region-se", ""}).Draw(t, "region"),
			}
		}
		return nodeFact{
			lifecycle: rapid.SampledFrom([]NodeLifecycle{NodeActive, NodeSuspended, NodeRetired}).Draw(t, "lifecycle"),
			at:        propNodeT0.Add(time.Duration(rapid.IntRange(0, 3).Draw(t, "hour")) * time.Hour),
		}
	}), 0, 8).Draw(t, "facts")
}

func foldNodeFacts(n Node, facts []nodeFact, times int) Node {
	for _, f := range facts {
		for range times {
			n = f.applyTo(n)
		}
	}
	return n
}

// TestNodeReplayIdempotentProp (class C, replay): a fact delivered twice in a row gives the row of one delivery,
// and replaying the whole history again over the projected row (a rebuild of the view, ADR 0003) changes
// nothing. The lifecycle instant never moves backwards.
func TestNodeReplayIdempotentProp(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		facts := drawNodeFacts(rt)
		once := foldNodeFacts(Node{NodeID: "node-1"}, facts, 1)
		if twice := foldNodeFacts(Node{NodeID: "node-1"}, facts, 2); twice != once {
			rt.Fatalf("each fact delivered twice gives %+v, once %+v", twice, once)
		}
		if rebuilt := foldNodeFacts(once, facts, 1); rebuilt != once {
			rt.Fatalf("replaying the history over the row gives %+v, want %+v", rebuilt, once)
		}
		latest := time.Time{}
		for _, f := range facts {
			if !f.register && f.at.After(latest) {
				latest = f.at
			}
		}
		if !once.LifecycleAt.Equal(latest) {
			rt.Fatalf("lifecycle instant %v, the newest status fact is at %v", once.LifecycleAt, latest)
		}
	})
}

// TestNodeFactsAnyOrderPropCoverage: the generator of TestNodeFactsAnyOrderProp reaches every lifecycle,
// refuses stale facts and applies facts at an equal instant (rapid's default 100 checks).
func TestNodeFactsAnyOrderPropCoverage(t *testing.T) {
	seen := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		h := &nodeHarness{row: Node{NodeID: "node-1"}}
		status := func(t *rapid.T) {
			before := h.row
			h.status(t)
			switch {
			case h.row == before && !before.LifecycleAt.IsZero():
				seen["stale-or-same"]++
			case h.row.LifecycleAt.Equal(before.LifecycleAt) && !before.LifecycleAt.IsZero():
				seen["equal-instant"]++
			}
		}
		rt.Repeat(map[string]func(*rapid.T){"status": status, "register": h.register, "": func(t *rapid.T) {
			h.check(t)
			seen[string(h.row.Lifecycle)]++
		}})
	})
	for _, want := range []string{"stale-or-same", "equal-instant", string(NodePending), string(NodeActive), string(NodeSuspended), string(NodeRetired)} {
		if seen[want] == 0 {
			t.Fatalf("the node generator never reached %s: %v", want, seen)
		}
	}
}
