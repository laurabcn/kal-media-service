# Architecture decision records

Short notes on the decisions that shaped this service: what the problem was, what was chosen, what was rejected and what it costs. Each one is written when the decision is made and is not rewritten afterwards. If a decision changes, a new record supersedes the old one.

| # | Decision | Status |
|---|---|---|
| [0001](0001-postgres-as-job-queue.md) | Use Postgres as the job queue | Accepted |
| [0002](0002-caller-chosen-ids.md) | The caller chooses the media ID | Accepted |
| [0003](0003-direct-to-storage-uploads.md) | Upload directly to object storage with presigned URLs | Accepted |
| [0004](0004-external-tools-instead-of-cgo.md) | Run libvips and ffmpeg as external programs, not through cgo | Accepted |
| [0005](0005-webhook-is-best-effort.md) | Webhooks are best effort; the status endpoint is the source of truth | Accepted |
| [0006](0006-short-low-quality-videos.md) | Accept only short videos and re-encode them at low quality | Accepted |
| [0007](0007-lightweight-ddd-without-cqrs.md) | Lightweight domain layer, no CQRS | Accepted |
| [0008](0008-delete-through-the-service-and-drop-originals.md) | Delete through the service, and drop originals once processed | Accepted |

## Template

```markdown
# NNNN. Title

Status: Accepted | Superseded by NNNN
Date: YYYY-MM-DD

## Context
What problem forced a decision, and which constraints apply.

## Decision
What we chose, in one or two paragraphs.

## Alternatives considered
What else was possible and why it lost.

## Consequences
What gets easier, what gets harder, and what we accept.
```
