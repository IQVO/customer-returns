# 15. Fleet observability standard v2

## Status

Accepted (2026-12-25). Extends [ADR 0008](./0008-fleet-observability-standard.md).

## Context

ADR 0008 left gaps: `/readyz` was traced and measured; the label client, both Postgres pools, the outbox relay, the
dead-letter publishes and the MCP tools had no spans; and decode, domain and database error texts, which repeat payload
and request content, could reach logs, spans and the `x-dlq-error` header (this context carries no PII or free text).

## Decision

1. One HTTP chain, `internal/adapters/httpobs.UseObservability`, on every router. `/healthz` and `/readyz` are excluded
   from spans, metrics and the request log. The package replaces `inbound/requestlog`.
2. `otelhttp` on the reverse-label client; `otelpgx` tracer (statement text, no bound values) and pool statistics on
   every pool.
3. One producer span per published message (outbox relay and dead-letter writes); its context replaces the message's
   trace headers. A failed consume attempt's log lines and dead-letter publish join the consume span.
4. One span per MCP `tools/call`; MCP tool and A2A skill span names are limited to the registered ones, and their
   error status is a fixed text.
5. Error texts in logs, spans and `x-dlq-error` carry no quoted values: a decode failure names field, type and offset
   (`inbound/kafka/decode_error.go`); domain errors report their class and PostgreSQL errors their SQLSTATE
   (`internal/application/errdesc`). The dead-lettered message itself is unchanged, so replay and diagnosis use it.
6. `ENVIRONMENT` of the mcp and a2a components follows the chart's `environment` unless overridden.

## Consequences

- An operator reads the offending value from the dead-lettered message, not from the header or the log.
- A fitness test fails on a JSON log handler without trace ids or a pool without a tracer.
- Not covered: `otelpgx` records PostgreSQL error messages on its own query spans.
