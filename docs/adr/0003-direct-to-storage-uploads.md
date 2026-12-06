# 0003. Upload directly to object storage with presigned URLs

Status: Accepted
Date: 2026-12-06

## Context

Users upload photos and videos, some of them tens of megabytes. Streaming those through the Python backend and then the Go API would tie up both for the length of every upload and double the bandwidth.

## Decision

`POST /media` returns a presigned `PUT` URL, valid for 15 minutes and bound to the declared content type. The client uploads straight to the bucket. Afterwards, `POST /media/{id}/process` checks with `HEAD` that the object exists (`409` if not) before queueing it.

The presigned URL is signed against a separate public endpoint (`S3_PUBLIC_ENDPOINT`), because the address the service uses inside Docker or a private network is not the one a browser can reach.

## Alternatives considered

- **Proxy uploads through the API.** Simplest to reason about and lets us validate the bytes on arrival, but it makes the API the bottleneck and keeps connections open for as long as the slowest phone.
- **Multipart or resumable uploads (tus, S3 multipart).** Useful for large files on bad networks. Not needed for clips of at most 30 seconds, and easy to add later behind the same registration call.

## Consequences

- The API and Python backend stay light, and uploads scale with the object store.
- **The size of an upload cannot be enforced at upload time**: a presigned `PUT` does not guarantee a maximum length. The cap is checked by the worker after downloading (50 MiB for images, 100 MiB for videos), so an oversized file is stored briefly before it is rejected. A lifecycle rule on the bucket would limit the damage, and a presigned POST policy with a size condition would prevent it where the provider supports one (to be checked for DigitalOcean Spaces before production).
- Browser uploads need CORS configured on the bucket.
- The bytes are untrusted until the worker has decoded them; the declared content type is not proof of what the file is (see [0004](0004-external-tools-instead-of-cgo.md)).
