# ADR 0014: consumer groups wait for their topics before joining

## Status

Accepted (2026-12-14). Additive: no contract, schema, environment variable or readiness change. Applies the fleet fix first
made in inbound-receiving (its ADR 0028) to the five group consumers of this repository. It leaves
[ADR 0003](./0003-consumed-contracts-and-local-read-models.md) (the consumed contracts, dispatch and delivery semantics) and
[ADR 0012](./0012-analytics-read-side-and-return-rate-facts.md) (the projector) as they are; only WHEN the kafka-go reader is
built changes.

## Context

This service runs five group consumers: customer-ordering, node-topology, order-sourcing and vendor-connectivity in `cmd/api`
(ADR 0003), all built by `newConsumer` in `internal/adapters/inbound/kafka/consumer.go`, and the projector's analytics
consumer over this context's own `retailnetwork.customer-returns.events` topic (`cmd/projector`, ADR 0012), built by
`NewAnalyticsConsumer`. Those are the two production `kafkago.NewReader` sites. Every consumed topic is created by its
producer's first write (the broker auto-creates on write; this service never creates a topic), so any of them can be missing
when the pod boots on a fresh cluster. On kafka-go v0.4.51 that is unrecoverable without a restart:

- `kafkago.NewReader` starts the consumer-group join at **construction**, not at the first fetch.
- kafka-go's group leader tolerates a missing topic and returns a generation with **empty assignments**.
- `WatchPartitionChanges` is off (the default, and this repository's reader), so nothing triggers the rebalance when the topic
  later appears: the heartbeat keeps the empty generation alive and the reader stays silent.

The runbook and the troubleshooting table called this state "benign: it recovers once the producer writes" and blamed the
reader's own retries; it never recovered. No ADR recorded the limit.

Red-first evidence: `TestEveryConsumerPicksUpItsTopicCreatedAfterStart`
(`internal/adapters/inbound/kafka/topic_wait_integration_test.go`) starts the five real consumers against a dedicated
testcontainers Kafka (`confluentinc/confluent-local:7.6.1`, `auto.create.topics.enable=false`; the shared `kafkatest` broker
auto-creates topics and would mask the defect) before any of their topics exist, creates the topics 3 s later and publishes one
valid event each. On unmodified `develop` it fails: `timed out waiting for the consumers to pick their topics up after they
appeared; still waiting for: late-order late-node late-sourcing late-vendor analytics` (after the 90 s deadline); with the wait
it passes.

Two near-misses hide the defect on other setups, and the test is built around them:

- On a broker with `auto.create.topics.enable=true` the consumer's own metadata round trips create the topic, so the
  missing-topic window never exists.
- On a fresh cluster the FIRST group join fails for several seconds with `[15] Group Coordinator Not Available` while the
  internal offsets topic bootstraps; a topic appearing inside that window beats the first successful join and masks the
  defect. The test bootstraps the coordinator with a throwaway group first.

## Decision

1. `Consumer.Run` and `AnalyticsConsumer.Run` wait (`topicWait`) until the consumed topic exists with a leader, polling the
   broker metadata, and only then build their reader (`lazyReader`): the join starts inside `kafkago.NewReader`, so the reader
   must not exist before the wait ends. `newConsumer` and `NewAnalyticsConsumer` no longer build the reader; `Run` does,
   exactly once, with the same `readerConfig`. A `Reader` injected on the struct (unit-test fakes) is used as-is, so the
   existing unit tests are unchanged apart from the two that asserted the constructor built a reader (see Consequences). Each
   consumer waits for ITS topic only, in its own goroutine.
2. Wait semantics: capped exponential backoff (250 ms doubling to 5 s), **no upper bound**, one INFO log per ~10 s naming the
   missing topics (`consumed topics do not exist yet; the consumer group has not joined`), and a cancelled context returns the
   context error (a clean stop). A probe error (broker down at boot) is retried exactly like a missing topic.
3. The probe never creates a topic. Each poll uses a FRESH `kafkago.Transport` (a shared transport serves metadata from its
   cached layout and keeps answering "does not exist" after the topic appeared); the transport's own discovery request asks
   for all topics and never names, or auto-creates, a missing one.
4. Topics stay OUT of `/readyz`: readiness keeps checking the broker with a topic-less metadata request. The wait sits in the
   consumer start path only.

## Sites

Two production `kafkago.NewReader` sites, five consumers: `newConsumer` (customer-ordering, node-topology, order-sourcing,
vendor-connectivity) and `NewAnalyticsConsumer` (the projector). Not sites: the group-less partition reader of
`kafkatest.ReadN` (a test helper) and `analyticsstore.NewReader` (a Postgres reader).

## Consequences

- A fresh cluster converges without a pod restart: the producer's first event creates the topic, the wait ends, the group
  joins, the consumer starts applying facts.
- A Kafka outage at boot no longer produces reader dial errors: the wait retries (logging at most every ~10 s). A broker going
  away AFTER a successful join is unchanged: the run loop's fetch resilience (ten consecutive transient failures, then the
  worker returns and the process exits) stays as it was.
- `Close()` before `Run`, or during the wait, releases only the dead-letter writer.
- Two existing unit tests asserted that the constructors build a kafka-go reader; they now assert that they do not and that the
  lazy reader describes the same topic and group. The contract tests read the topic from `ReaderConfigOf`, the configuration
  the reader is built with.
- The dead-letter writers are untouched and keep `AllowAutoTopicCreation`.
- The wait is a local copy (no shared module across repositories), as in the other fleet repositories that adopt it.

## Out of scope

- A `/readyz` change (readiness checks the broker, not the topics).
- kafka-go's `WatchPartitionChanges` as the alternative: a broader behavioural change than waiting once at startup, not
  verified against this defect.
- Topic creation by the service.
