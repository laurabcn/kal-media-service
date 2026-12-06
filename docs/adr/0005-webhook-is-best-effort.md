# 0005. Webhooks are best effort; the status endpoint is the source of truth

Status: Accepted
Date: 2026-12-06

## Context

The Python backend wants to know when a media item is ready or has failed. The service can tell it (webhook) or the backend can ask (polling `GET /media/{id}`). Backends already run a cron that retries unfinished work.

## Decision

When an item reaches `ready` or `failed`, the worker sends one signed `POST` to `WEBHOOK_URL`. The body is JSON and the `X-Kal-Signature` header carries `sha256=` followed by the HMAC-SHA256 of the raw body, keyed with `WEBHOOK_SECRET`. A failed delivery is logged and **not retried**. `GET /media/{id}` always returns the real state, so a missed webhook loses nothing.

## Alternatives considered

- **Webhooks only, with retries.** Requires an outbox table, retry scheduling and a dead-letter policy for something the caller can already fetch. More machinery for no new capability.
- **Polling only.** Correct and simple, but wasteful and slow to react; the webhook is a cheap way to get fast feedback in the normal case.
- **Messaging (SNS, Pub/Sub).** Reasonable at larger scale, and one more thing to run for a single consumer.

## Consequences

- Fast notification in the normal case, correctness in the rare one.
- The receiver must verify the signature before trusting the call, and must tolerate duplicates and out-of-order delivery. The contract is documented in `openapi.yaml`.
- The cron on the Python side is part of the design, not a workaround: it is what recovers from a lost webhook.
- If a second consumer appears, or delivery guarantees become a requirement, this decision should be revisited with an outbox.
