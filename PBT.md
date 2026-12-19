# Property-based and fuzz tests

> Fleet rule: `.claude/rules/fleet/property-and-fuzz-testing.md`. Run: `make prop` (rapid, 1000 checks), `make fuzz-smoke` (every `Fuzz*`, 10s each).

## Fuzz targets (Go native fuzzing)

| Target | Package | Contract |
|---|---|---|
| `FuzzDecodeStrictAcceptsOnlyOneJSONValue` | `internal/adapters/inbound/a2a` | FuzzDecodeStrictAcceptsOnlyOneJSONValue: any bytes either decode or are rejected; an accepted document is one JSON value (trailing data, including a stray closing bracket, is never accepted), or empty (documented: an absent docume |
| `FuzzSkillRequest` | `internal/adapters/inbound/a2a` | FuzzSkillRequest: any first-part JSON (a data part or a text part) is answered, never raised: the answer is exactly one of a result or a 400 problem (with never-failing reads there is no 404, 422 or 500), a skill that is not offer |
| `FuzzListCursor` | `internal/adapters/inbound/mcp` | FuzzListCursor: any cursor string never panics; "" is page one; an accepted cursor is "<RFC 3339 instant>\|<id>" with a non-empty id and the id is everything after the first bar; a refusal is a validation-failed tool error. |
| `FuzzToolArgumentsReturns` | `internal/adapters/inbound/mcp` | FuzzToolArgumentsReturns: ANY identifier, cursor or limit given to the two read tools returns a tool result and never a protocol error or an internal-error: either the seeded authorization or validation-failed / not-found. The in- |
| `FuzzToolRawArguments` | `internal/adapters/inbound/mcp` | FuzzToolRawArguments: arbitrary JSON as the arguments of either tool never panics the server; a tool-level error is never an internal-error. |
| `FuzzDecodeJSONAcceptsOnlyOneJSONValue` | `internal/adapters/inbound/http` | FuzzDecodeJSONAcceptsOnlyOneJSONValue: any request body either decodes or is rejected; an accepted body is exactly one JSON value (trailing data, including a stray closing bracket, is never accepted). |
| `FuzzDecodeOptionalJSONAcceptsOnlyOneJSONValue` | `internal/adapters/inbound/http` | FuzzDecodeOptionalJSONAcceptsOnlyOneJSONValue: any request body either decodes or is rejected; an accepted body is exactly one JSON value (trailing data, including a stray closing bracket, is never accepted). |
| `FuzzContainsNULAgreesWithJSONStrings` | `internal/adapters/inbound/http` | FuzzContainsNULAgreesWithJSONStrings: containsNUL never panics on any bytes, and for a JSON string it agrees with the string itself (raw NUL byte or the \u0000 escape found; an escaped backslash followed by "u0000" is not a NUL). |
| `FuzzAuthorizeRequest` | `internal/adapters/inbound/http` | FuzzAuthorizeRequest: any body through the decoder and the request mapper never panics; an accepted request has at least one line, as many lines as the body, DROP_OFF unless a method was named, and a pickup window that is either a |
| `FuzzListCursorHTTP` | `internal/adapters/inbound/http` | FuzzListCursorHTTP: any cursor query value never panics; an accepted cursor has a bar and an RFC 3339 instant before it, and the id is everything after the first bar; an absent cursor is page one. |
| `FuzzAnalyticsConsumerHandleMessage` | `internal/adapters/inbound/kafka` | FuzzAnalyticsConsumerHandleMessage: a well-formed CloudEvent of any of this context's types (or a foreign one), with any subject and any data, never panics and is never retried (nil: a never-failing projection and dead-letter writ |
| `FuzzConsumersCustomerReturnsEventData` | `internal/adapters/inbound/kafka` | FuzzConsumersCustomerReturnsEventData drives the four real consumers (real use cases over the in-memory store, never-failing fakes) with a well-formed CloudEvent around ANY data payload: it never panics, and the outcome is either  |
| `FuzzConsumersCustomerReturnsRawMessage` | `internal/adapters/inbound/kafka` | FuzzConsumersCustomerReturnsRawMessage: any bytes on the topic never panic a consumer and are skipped (nil). |
| `FuzzParseRange` | `internal/domain/returnsperformance` | FuzzParseRange: any pair of strings never panics; an accepted range is non-empty, whole UTC days, at most MaxDays long; a rejection is a parameter error. |
| `FuzzValidID` | `internal/domain/shared` | FuzzValidID: an accepted id is 1 to MaxID printable ASCII characters starting with a letter or digit. |

## Properties (pgregory.net/rapid)

| Test | Package | Property |
|---|---|---|
| `TestListCursorRoundTripProp` | `internal/adapters/inbound/mcp` | TestListCursorRoundTripProp: the cursor the list use case emits (instant in RFC 3339 nano UTC, a bar, the id) decodes back to the same instant and id, ids with bars and unicode included. |
| `TestListReturnAuthorizationsPagesProp` | `internal/application/usecases` | TestListReturnAuthorizationsPagesProp: walking the keyset pages of an order, feeding each nextCursor back as the REST adapter decodes it, yields every authorization of THAT order exactly once, newest first (ties by id, descending) |
| `TestListReturnAuthorizationsClampProp` | `internal/application/usecases` | TestListReturnAuthorizationsClampProp: a page never holds more than MaxListLimit items, whatever limit the caller asks for, and a longer list is announced by a cursor. |
| `TestReturnAuthorizationModelProp` | `internal/domain/returnauthorization` | TestReturnAuthorizationModelProp: random commands, plausible and not, against an authorization built the way the use case builds it (Decide, then Authorize), checked against a model of the documented lifecycle: the guards of each  |
| `TestDecideProp` | `internal/domain/returnauthorization` | TestDecideProp: the disposition follows the documented rules in order, on inputs where the total cannot overflow int64 (see PBT.md, observation O1, for what happens beyond). |
| `TestDecideSplitInvariantProp` | `internal/domain/returnauthorization` | TestDecideSplitInvariantProp: the returnless decision depends on the total only: shuffling the lines or splitting one line into two with the same price changes nothing. |
| `TestRestoreRefusesBrokenSnapshotsProp` | `internal/domain/returnauthorization` | TestRestoreRefusesBrokenSnapshotsProp: breaking one invariant of a valid snapshot is always refused as a corrupt row, never accepted and never a panic. |
| `TestParseRangeProp` | `internal/domain/returnsperformance` | TestParseRangeProp: with both bounds given, the range is accepted exactly when from <= to and it spans at most 366 days; an accepted range is half-open and prints back as the raw parameters, and a rejection is always one of the fo |
| `TestParseRangeDefaultsProp` | `internal/domain/returnsperformance` | TestParseRangeDefaultsProp: omitted bounds give DefaultDays days, ending on `to` or on today's UTC day. |
| `TestReasonParetoProp` | `internal/domain/returnsperformance` | TestReasonParetoProp: at most five rows (ParetoLimit), ranked by count descending then reason ascending, shares over the total of ALL counts, cumulative shares running and non-decreasing, the input untouched and the order of the i |
| `TestPercentileProp` | `internal/domain/returnsperformance` | TestPercentileProp: the continuous percentile is within [min, max], equals them at p=0 and p=1, never decreases with p, ignores the order of the values and leaves them untouched. |
| `TestPercentileInterpolatesProp` | `internal/domain/returnsperformance` | TestPercentileInterpolatesProp: between two values the percentile is the straight line from the first to the second (the continuous definition, as Postgres' percentile_cont), so p=0.5 is the midpoint. |
| `TestReturnsPerformanceMergeProp` | `internal/domain/returnsperformance` | TestReturnsPerformanceMergeProp: one row per UTC day that has a count on either side, ordered by day, with nothing lost: the sums of both sides survive the merge. |
| `TestSecondsAndFreshnessProp` | `internal/domain/returnsperformance` | TestSecondsAndFreshnessProp: neither a receipt dated before its authorization nor a clock behind the newest event ever yields a negative number; otherwise they are the exact difference. |
| `TestEventValidateProp` | `internal/domain/returnsperformance` | TestEventValidateProp: a complete event of either kind is valid; blanking any one required field makes it an ErrInvalidEvent, and an unknown kind never validates. |
| `TestNodeFactsAnyOrderProp` | `internal/domain/network` | TestNodeFactsAnyOrderProp: whatever the order of registrations and status facts, the lifecycle is the one of the newest status fact (a registration never demotes it, a stale fact never undoes it), and type and region are those of  |
| `TestViewRegionOfProp` | `internal/domain/network` | TestViewRegionOfProp: the view answers what it was built with and "" for anything else. |
| `TestValidIDProp` | `internal/domain/shared` | TestValidIDProp: ValidID is exactly the documented pattern (1..64 of A-Za-z0-9._:- starting alphanumeric), on strings built from the boundary characters, and an accepted id is also valid free text and a valid log field. |
| `TestValidTextProp` | `internal/domain/shared` | TestValidTextProp: accepted text is trimmed, non-empty, control-free and within the limit; and a text built from printable runes within the limit is accepted (so the validator is not vacuous). |
| `TestUTCProp` | `internal/domain/shared` | TestUTCProp: UTC is idempotent, keeps the instant, lands in UTC and keeps the zero time zero. |

## Not covered, and why

- Postgres-backed behaviour (repositories, outbox relay, inbox, idempotency middleware) and the real Kafka run loop: integration tests (testcontainers) cover them; these targets use the in-memory store and never-failing fakes.
- `cmd/*` composition roots and the reports HTTP adapter (`reportshttp`): only its domain rules (`ParseRange`, Pareto, percentiles, merge) are property-tested; the handler has example tests.
- The label use case (outbound call to the shipping context) and the vendor-outcome consumer's use-case path beyond the never-failing fakes: example tests only.
- Kafka consumer targets assert the nil-or-poison outcome with never-failing fakes; the retry/dead-letter loop itself (`consume_loop_test.go`) stays example-based.

## Mutation checks

Each property was checked by breaking the code under test (script `customer-returns-mut.py`, 53 mutants, not committed): guards of `LinkLabel`, `MarkInTransit`, `ApplyOutcome`, `Cancel`, `MarkPickupFailed`; version bump; `Expired`; `Decide` (threshold, pickup, destination order, unpriced, quantity); `checkSnapshot` rules; node status/registration ordering; id/text validators; `ParseRange` bounds; Pareto rank/share/limit; percentile; day merge; keyset paging (lookahead, cursor, clamp); MCP/REST cursor decoders; request mapper; A2A id trimming; the consumers' poison classification and the analytics routing. All are killed at 1000 rapid checks (judged over repeated runs) except two equivalent mutants:

- `ApplyOutcome` without the explicit KEEP guard: a KEEP authorization is always CLOSED_KEEP, which the open-state guard already refuses, so the KEEP check is defensive (unreachable).
- `pickupWindow` without the "both bounds" guard: a missing bound then fails `time.Parse("")`, which is the same 400.

## Findings

- decodeJSON (REST) and decodeStrict (A2A) accepted a body with a stray closing bracket (`{}}`): `dec.More()` is false before `}`/`]`. Fixed (the second token must be EOF); regression seeds are in the decoder fuzz targets.


## Observations (not changed here: behaviour or contract decisions for the owner)

- **O1: returnless KEEP decided on an overflowed total.** `Decide` sums `unitPriceCents * quantity` in `int64`; `unitPriceCents` is any non-negative `int64` from the caller (no upper bound in `checkLines` or the OpenAPI schema). A line priced `1<<62` with quantity 4 (or `MaxInt64` x 2) wraps to a non-positive total and is decided `KEEP` (a returnless refund of goods priced far above the 1500 ceiling). `TestDecideProp` therefore draws prices and quantities whose total cannot overflow and computes the expectation with `math/big`. A fix needs a decision (an upper bound on `unitPriceCents` at the edge, or a saturating sum in `keepEligible`).
- **O2: the MCP and REST list cursors disagree on an empty id.** `list_return_authorizations` rejects `<instant>|` (validation-failed, `listCursor` in the MCP adapter, whose comment says it decodes "exactly as" REST); REST accepts it and the use case then answers `ports.ErrUnknownLine`. `FuzzListCursor` pins the MCP behaviour, `FuzzListCursorHTTP` only requires the bar and the instant.
- **O3: `unitPriceCents` on read surfaces.** The OpenAPI text says the price never leaves the context ("no event, no tool answer carries it"), while the MCP tool description, the A2A DTO and REST return it by design. The fuzz targets do not assert either way (events do not carry it: see `EventLine`).

- cloudevents.Decode tolerates member order and numbers beyond float64 inside `data` (harness-template decision 0003): the SDK failed the envelope, dropped the members after `data` or cut `data` short, so a valid event was rejected as not-a-CloudEvent. `cloudevents_order_test.go` pins it.
