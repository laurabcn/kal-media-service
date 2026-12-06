# Kal media service

[![CI](https://github.com/laurabcn/kal-media-service/actions/workflows/ci.yml/badge.svg)](https://github.com/laurabcn/kal-media-service/actions/workflows/ci.yml)

A Go microservice that handles photo and video uploads for **kals** (knit-alongs: meetups where people knit together). Organisers and attendees share pictures and videos of the event; this service stores them, processes them in the background and reports back.

It is the media half of a larger system. A separate Python backend owns users, meetups and permissions, and it is this service's only client.

## Architecture

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant P as Python backend
    participant A as Go API
    participant S as Object storage (S3)
    participant W as Go worker
    participant D as Postgres

    P->>A: POST /media {id, content_type}
    A->>D: insert (idempotent on id)
    A-->>P: presigned upload_url
    P-->>B: upload_url
    B->>S: PUT file (directly, bypasses the services)
    P->>A: POST /media/{id}/process (after upload, or retried by cron)
    A->>S: HEAD object (is it really there?)
    A->>D: status = queued
    W->>D: claim job (FOR UPDATE SKIP LOCKED)
    W->>S: download original, upload thumbnails (and web video)
    W->>D: status = ready / failed
    W-->>P: signed webhook (optional)
    P->>A: GET /media/{id} (fallback polling)
```

Media moves through `awaiting_upload → queued → processing → ready | failed`.

## Design decisions

Each has a longer write-up, with the alternatives that were rejected, in [`docs/adr`](docs/adr/README.md).

- **Direct-to-storage uploads.** Videos are large, so clients upload to the bucket with a presigned URL and never stream through the API.
- **The caller chooses the ID.** Python generates the UUID, which makes `POST /media` and `POST /media/{id}/process` idempotent. A cron can safely re-send a call that may or may not have gone through, which is exactly how this system gets used.
- **A job queue in Postgres, not Redis.** Workers claim rows with `FOR UPDATE SKIP LOCKED`. One fewer moving part, and the job state lives in the same transaction domain as the data. Jobs stuck in `processing` (a crashed worker) are reclaimed automatically, and failures retry with growing backoff up to `MAX_ATTEMPTS`.
- **Webhooks are an optimisation, not the source of truth.** The worker POSTs the result with an HMAC-SHA256 signature (`X-Kal-Signature`), but a lost webhook loses nothing: the status endpoint always has the answer.
- **Lightweight DDD, no CQRS.** `internal/media` holds the domain and use cases and depends only on two small interfaces (`Repository`, `Storage`) defined where they are used. Postgres, S3, HTTP and the webhook are adapters around it. CQRS or event sourcing would add ceremony for no benefit at this size.
- **Service-to-service auth only.** A shared API key, compared in constant time. There are no user sessions because this service never sees users.
- **Thumbnails via libvips, not cgo.** The worker shells out to `vipsthumbnail`: the Go build stays static (`CGO_ENABLED=0`), JPEGs are decoded with shrink-on-load so memory stays low, and HEIC works through libheif. Each image gets two WebP renditions (`small` 320 px, `large` 1280 px) that are never enlarged, upright according to EXIF orientation, and **stripped of all metadata**, including GPS location, so they are safe to show to other attendees.
- **Short, small videos on purpose.** Clips are limited to 30 seconds and 100 MiB, and re-encoded with ffmpeg to a deliberately low-quality web rendition: H.264/AAC MP4 fitting in 854 px at up to 30 fps, `+faststart` so playback begins before the download ends. A 6 s 1080p60 clip of 11.7 MB becomes 234 KB. Phone clips (landscape pixels plus a rotation flag) come out upright, and location/device metadata is removed. A poster frame goes through the same thumbnail pipeline as photos, so images and videos both expose `thumbnails`.
- **Untrusted files, handled defensively.** Uploads are decoded in the worker container only, as a non-root user, with `VIPS_BLOCK_UNTRUSTED=1`, size and duration caps and a job timeout. ffmpeg is restricted to a whitelist of container formats and to the `file` protocol, so a crafted playlist cannot make it read other files or fetch URLs. A file that libvips or ffmpeg rejects fails once and immediately (`ErrUnprocessable`) instead of burning all its retries, whereas a crash or timeout is retried. Error messages never reveal server paths.
- **The service owns the files, including their deletion.** Python links media to kals and users and calls `DELETE /media/{id}` for each item when one is removed; it never touches the bucket. Deleting is ordered (hide, remove files, remove record) so an interrupted call can be repeated, and a worker that finishes after a delete cleans up what it wrote. Once an item is ready the uploaded original is deleted too: only the re-encoded renditions are served.
- **Portable storage.** Any S3-compatible store works (DigitalOcean Spaces in production, a local one in Docker). Presigned URLs are signed for a separate public endpoint, so they work from outside the Docker network.

## Project layout

```
cmd/api            HTTP server entry point
cmd/worker         background worker entry point
internal/media     domain model, use cases, ports (interfaces)
internal/httpapi   HTTP adapter (chi router, API-key middleware)
internal/postgres  repository adapter (pgx)
internal/storage   S3 adapter (presign, existence check, download/upload)
internal/processing image thumbnails, video transcoding, per-kind dispatch
internal/webhook   signed result notifications
internal/worker    job loop with retries and graceful shutdown
db/migrations      SQL schema
docs/adr           architecture decision records
```

## Running it

Requires Docker. Go, libvips and ffmpeg are optional locally because all tooling runs in containers.

```sh
make up      # postgres + local S3 + api (http://localhost:8081) + worker
make logs
make down
```

Other targets: `make test`, `make test-integration`, `make vet`, `make lint`, `make fmt`, `make tidy`. CI runs the same checks (vet, tests with the race detector, golangci-lint, OpenAPI lint, Docker builds) plus the integration tests.

### Tests

- **Unit tests** (`make test`) cover the domain and the image and video processing with real files, in a few seconds and with no services.
- **Integration tests** (`make test-integration`) run against a real Postgres and a real S3-compatible store, behind the `integration` build tag. Each test gets its own database. They check that:
  - the queue never hands the same item to two workers (verified by removing `SKIP LOCKED` and watching the test fail: items were claimed up to five times);
  - presigned URLs work against a real store, are bound to their content type and expire;
  - deleting while a worker is processing leaves nothing behind (the worker's cleanup is removed in a mutation and the test fails, and so does a version where a worker could bring a deleted item back to life);
  - the whole flow works with the real API and worker: register, upload, process, thumbnails and web video, signed webhook, a corrupt file that fails once and is later retried, and the request validation.

  Without the services they are skipped locally, but fail when `CI` is set, so a green build cannot mean "nothing ran".

### Try it

```sh
H='Authorization: Bearer dev-api-key-change-me'
ID=$(uuidgen | tr A-Z a-z)

# 1. Register the file and get an upload URL
curl -s -H "$H" -d "{\"id\":\"$ID\",\"content_type\":\"image/jpeg\"}" localhost:8081/media

# 2. Upload to the returned upload_url
curl -X PUT -H 'Content-Type: image/jpeg' --data-binary @photo.jpg '<upload_url>'

# 3. Ask for processing, then check the status
curl -s -X POST -H "$H" localhost:8081/media/$ID/process
curl -s -H "$H" localhost:8081/media/$ID
# -> {"status":"ready", "thumbnails":{"small":"https://...","large":"https://..."}, ...}
#    videos also get "video": "https://..." (the web rendition)
```

## API

The contract is in [`openapi.yaml`](openapi.yaml) (OpenAPI 3.1, including the webhook the worker sends). CI lints it with a strict ruleset, so the spec can't rot unnoticed. Run `make openapi` to check it locally.

All routes except `/healthz` need `Authorization: Bearer <API_KEY>`.

| Route | Purpose |
|---|---|
| `POST /media` | Register a file (idempotent). Returns a presigned `upload_url` while the file is awaited. |
| `POST /media/{id}/process` | Queue processing once uploaded. `409` if the file isn't in storage yet. Safe to repeat; also retries `failed` items. |
| `DELETE /media/{id}` | Delete the media and all its files. Idempotent (`204` even if already gone), so a cascade delete can be retried. |
| `GET /media/{id}` | Current status and last error. Once `ready` it includes `thumbnails` (`small`, `large`) and, for videos, `video`: URLs valid for one hour. |
| `GET /healthz` | Liveness. |

Supported types: JPEG, PNG, WebP, HEIC, MP4, QuickTime, WebM. Limits: images 50 MiB; videos 30 seconds and 100 MiB.

## Configuration

See [`.env.example`](.env.example). For DigitalOcean Spaces, point `S3_ENDPOINT` at your region (for example `https://fra1.digitaloceanspaces.com`), set `S3_PATH_STYLE=false` and use your Spaces keys. Set `WEBHOOK_URL` and `WEBHOOK_SECRET` to receive results.

## Status and roadmap

Upload, queue, retries, webhooks, **image thumbnails and video processing** are complete and tested end to end with real files.

- [x] Image thumbnails (libvips, WebP, EXIF stripped)
- [x] Video poster frames and a low-quality web transcode (ffmpeg)
- [ ] Integration tests against a real Postgres and S3
- [ ] Migration tool (goose) instead of init scripts
- [ ] Metrics and tracing (OpenTelemetry)

## License

Copyright (c) 2026 laurabcn. **All rights reserved.** The code is public to be read and evaluated (this is a portfolio project), not to be copied or reused. See [LICENSE](LICENSE).
