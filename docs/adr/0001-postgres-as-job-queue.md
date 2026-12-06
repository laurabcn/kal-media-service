# 0001. Use Postgres as the job queue

Status: Accepted
Date: 2026-12-06

## Context

Uploaded media must be processed in the background (thumbnails, video transcoding). Several workers may run at once and must never process the same item twice at the same time. Jobs can fail, and a worker can crash halfway through. The service already needs Postgres for media records.

## Decision

The `media` table is the queue. A worker claims one row with `UPDATE ... WHERE id = (SELECT ... FOR UPDATE SKIP LOCKED LIMIT 1)`, which moves it to `processing` in a single statement, so concurrent workers skip rows that another one holds.

- Failures put the row back to `queued` with `run_after = now() + attempts * 30 s`, until `MAX_ATTEMPTS` (5 by default) is reached; then it is `failed`.
- A row stuck in `processing` for longer than twice the job timeout (20 minutes) is claimed again, so a crashed worker does not lose its job.
- Workers poll every 2 seconds when idle.

## Alternatives considered

- **Redis (or RabbitMQ, SQS).** Better throughput and push delivery, but one more service to run, secure and back up, and the job state would live in a different system from the data it describes. Keeping them apart also creates the classic "row committed, message lost" gap.
- **A job library on Postgres (for example River).** Would replace about 60 lines of SQL and a loop with a dependency and its own tables and migrations. Worth revisiting if we need scheduling, priorities or a dashboard.
- **Triggering work from the API process.** Simple, but a restart would lose work in flight and the API would compete with ffmpeg for CPU.

## Consequences

- One system to operate, and the job's state changes in the same transaction domain as the data.
- Delivery is **at least once**: a job may run twice (for example after a stale reclaim). Processing therefore writes to deterministic keys and overwrites, which makes a repeat harmless.
- Polling adds up to two seconds of latency and a small constant load. `LISTEN/NOTIFY` could remove it later.
- This will not scale to thousands of jobs per second. It is more than enough for photos and short clips from knitting meetups.
