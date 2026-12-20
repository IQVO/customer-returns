package kafka_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/IQVO/customer-returns/internal/adapters/inbound/kafka"
)

// fuzzConsumers are the four domain consumers over in-memory, never-failing fakes.
func fuzzConsumers(h *harness) []*kafka.Consumer {
	return []*kafka.Consumer{h.order, h.topo, h.src, h.vendor}
}

// fuzzTypes are the types the consumer has a handler for, plus one it does not.
func fuzzTypes(c *kafka.Consumer) []string {
	types := make([]string, 0, len(c.Handlers)+1)
	for typ := range c.Handlers {
		types = append(types, typ)
	}
	slices.Sort(types)
	return append(types, "com.retailnetwork.somebody.else.Unrelated")
}

func fuzzEnvelope(typ, subject string, data []byte) ([]byte, bool) {
	env := map[string]any{
		"specversion": "1.0", "id": "ev-1", "source": "/fuzz", "type": typ, "subject": subject,
		"time": "2026-11-14T10:00:00Z", "datacontenttype": "application/json",
	}
	if json.Valid(data) {
		env["data"] = json.RawMessage(data)
	} else {
		env["data"] = string(data)
	}
	raw, err := json.Marshal(env)
	return raw, err == nil
}

// FuzzConsumersCustomerReturnsEventData drives the four real consumers (real use cases over the in-memory store,
// never-failing fakes) with a well-formed CloudEvent around ANY data payload: it never panics, and the outcome is
// either handled (nil) or classified as poison (dead-lettered). Nothing else is allowed: the run loop would retry
// a message that can never succeed. Delivering the same event again gives the same outcome class (the inbox makes
// a replay a no-op; a poison payload stays poison).
func FuzzConsumersCustomerReturnsEventData(f *testing.F) {
	seeds := []struct {
		consumer, typ uint8 // typ indexes the consumer's sorted handler types
		data          string
	}{
		{0, 0, `{"orderId":"ord-1","destinationPostalPrefix":"013","placedAt":"2026-11-14T10:00:00Z","groups":[{"groupNo":1,"witnessNodeId":"node-1","lines":[{"lineNo":1,"catalogItemId":"sku-1","quantity":2}]}]}`},
		{0, 1, `{"orderId":"ord-1","groupNo":1,"family":"GROUP_DELIVERED","fact":{"status":"DELIVERED"}}`},
		{1, 1, `{"nodeId":"node-rc-1","nodeType":"RETURNS_CENTER","regionId":"region-se"}`},
		{1, 3, `{"nodeId":"node-rc-1"}`},
		{1, 0, `{"nodeId":"node-rc-1"}`},
		{1, 4, `{"postalPrefix":"013","regionId":"region-se","assignmentVersion":3}`},
		{2, 0, `{"orderId":"ord-1","groupNo":1,"nodeId":"node-fc-1","lines":[{"catalogItemId":"sku-1","ownerRef":"sel-1"}]}`},
		{2, 1, `{"orderId":"ord-1","groupNo":1,"nodeId":"node-fc-1","members":[{"assignmentId":"a1","orderId":"ord-2","groupNo":2}],"lines":[{"catalogItemId":"sku-1","ownerRef":"sel-1","assignmentId":"a1"}]}`},
		{3, 0, `{"authorizationId":"ret-1","nodeId":"node-rc-1","receivedAt":"2026-11-14T10:00:00Z","lines":[{"catalogItemId":"sku-1","qtyRestockable":1,"qtyUnsellable":0}]}`},
		{0, 0, `[1]`}, {1, 0, `null`}, {2, 0, `{"groupNo":"x"}`}, {3, 0, `{"lines":[{}]}`}, {0, 0, `{"groups":[{"lines":null}],"orderId":"o"}`},
	}
	for _, s := range seeds {
		f.Add(s.consumer, s.typ, []byte(s.data))
	}
	f.Fuzz(func(t *testing.T, which, typeIdx uint8, data []byte) {
		h := newHarness(t)
		consumers := fuzzConsumers(h)
		c := consumers[int(which)%len(consumers)]
		types := fuzzTypes(c)
		typ := types[int(typeIdx)%len(types)]
		raw, ok := fuzzEnvelope(typ, "subject-1", data)
		if !ok {
			t.Skip()
		}
		first := c.HandleMessage(t.Context(), raw)
		if first != nil && !errors.Is(first, kafka.ErrPoison) {
			t.Fatalf("%s returned a retryable error %v for %s data %q", c.Name, first, typ, data)
		}
		again := c.HandleMessage(t.Context(), raw)
		if (first == nil) != (again == nil) {
			t.Fatalf("%s: delivery 1 = %v, delivery 2 = %v for %s data %q", c.Name, first, again, typ, data)
		}
	})
}

// FuzzConsumersCustomerReturnsRawMessage: any bytes on the topic never panic a consumer and are skipped (nil).
func FuzzConsumersCustomerReturnsRawMessage(f *testing.F) {
	f.Add(uint8(0), []byte(`{}`))
	f.Add(uint8(1), []byte(`not json`))
	f.Add(uint8(2), []byte{0x00, 0xff, '{'})
	f.Add(uint8(3), []byte(`{"specversion":"1.0","id":"1","source":"/s","type":"t"}`))
	f.Fuzz(func(t *testing.T, which uint8, raw []byte) {
		h := newHarness(t)
		consumers := fuzzConsumers(h)
		c := consumers[int(which)%len(consumers)]
		if err := c.HandleMessage(t.Context(), raw); err != nil {
			t.Fatalf("%s returned %v for raw %q", c.Name, err, raw)
		}
	})
}
