# 0002. The caller chooses the media ID

Status: Accepted
Date: 2026-12-06

## Context

The only client is a Python backend that triggers calls from user actions and from a cron that retries work that did not finish. A request can time out after the service has already acted on it, and the cron cannot know. If a retry creates a second record, or fails, the system drifts out of sync.

## Decision

The Python backend generates a lowercase UUID and sends it in `POST /media`. The service uses it as the primary key.

- `POST /media` is idempotent: the insert uses `ON CONFLICT (id) DO NOTHING` and returns the existing record, so repeating it is safe.
- `POST /media/{id}/process` is idempotent too: it only moves `awaiting_upload` and `failed` items to `queued`, and returns anything else unchanged.
- IDs that are not UUIDs are rejected with `400` before reaching the database.

## Alternatives considered

- **Server-generated IDs plus an `Idempotency-Key` header.** The standard pattern for payment APIs, but it needs a second table or column, expiry rules and care with concurrent requests. Here the caller already owns the entity, so reusing its ID is simpler.
- **Server-generated IDs only.** A retried `POST /media` would create duplicates.

## Consequences

- Retrying anything, anywhere, is safe; a cron can resend calls without checking first.
- The Python side must generate unique IDs (UUID v4 makes collisions negligible) and store them before calling.
- A repeated registration with a *different* content type returns the original record unchanged. The first registration wins.
- Anyone able to call the API with the key can choose IDs, which is acceptable because the API is internal and authenticated (see the API key check in `internal/httpapi`).
