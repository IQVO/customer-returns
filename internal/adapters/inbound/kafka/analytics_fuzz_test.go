package kafka

import (
	"encoding/json"
	"testing"

	kafkago "github.com/segmentio/kafka-go"

	"github.com/IQVO/customer-returns/internal/adapters/kafka/cloudevents"
)

// FuzzAnalyticsConsumerHandleMessage: a well-formed CloudEvent of any of this context's types (or a foreign one),
// with any subject and any data, never panics and is never retried (nil: a never-failing projection and
// dead-letter writer). A valid CloudEvent of a projected type lands in exactly one place: the projection (a valid
// event of the right kind for that subject) or the dead letters; every other message lands in neither.
func FuzzAnalyticsConsumerHandleMessage(f *testing.F) {
	f.Add(uint8(0), "ret-1", []byte(`{"authorizationId":"ret-1","reason":"DEFECTIVE","authorizedAt":"2026-11-03T11:30:00Z"}`))
	f.Add(uint8(1), "ret-1", []byte(`{"authorizationId":"ret-1","outcome":"RECEIVED","receivedAt":"2026-11-03T11:30:00Z"}`))
	f.Add(uint8(1), "ret-2", []byte(`{"authorizationId":"ret-1","outcome":"RECEIVED"}`))
	f.Add(uint8(1), "ret-2", []byte(`{"authorizationId":"ret-1","outcome":"RECEIVED","receivedAt":"2026-11-03T11:30:00Z"}`))
	f.Add(uint8(0), "", []byte(`null`))
	f.Add(uint8(2), "ret-1", []byte(`[1]`))
	f.Add(uint8(4), "ret-1", []byte(`{}`))
	names := []string{"ReturnAuthorized", "ReturnCompleted", "ReturnLabelIssued", "ReturnCancelled"}
	f.Fuzz(func(t *testing.T, typeIdx uint8, subject string, data []byte) {
		typ := "com.retailnetwork.somebody.else.Unrelated"
		if i := int(typeIdx) % (len(names) + 1); i < len(names) {
			typ = cloudevents.Type(entityAuthorization, names[i])
		}
		env := map[string]any{
			"specversion": "1.0", "id": "ev-1", "source": "/fuzz", "type": typ, "subject": subject,
			"time": "2026-11-03T12:00:00Z", "datacontenttype": "application/json",
		}
		if json.Valid(data) {
			env["data"] = json.RawMessage(data)
		} else {
			env["data"] = string(data)
		}
		raw, err := json.Marshal(env)
		if err != nil {
			t.Skip()
		}
		p, dlq := &fakeProjection{}, &runDLQ{}
		c := analyticsConsumer(p, dlq, nil)
		if err := c.HandleMessage(t.Context(), kafkago.Message{Topic: OwnEventsTopic, Value: raw}); err != nil {
			t.Fatalf("%s subject %q data %q: returned %v, which the loop would retry forever", typ, subject, data, err)
		}
		kind, projected := projectedKinds()[typ]
		want := 0
		// a message that is not a valid CloudEvent (e.g. a blank subject) is skipped, and committed past
		if _, derr := cloudevents.Decode(raw); derr == nil && projected {
			want = 1
		}
		if len(p.events)+len(dlq.msgs) != want {
			t.Fatalf("%s: %d projected + %d dead-lettered, want %d in total", typ, len(p.events), len(dlq.msgs), want)
		}
		for _, e := range p.events {
			if err := e.Validate(); err != nil || e.AuthorizationID != subject || e.Kind != kind {
				t.Fatalf("projected %+v for %s subject %q (validate: %v)", e, typ, subject, err)
			}
		}
	})
}
