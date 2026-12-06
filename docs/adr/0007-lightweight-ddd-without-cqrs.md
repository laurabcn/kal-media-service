# 0007. Lightweight domain layer, no CQRS

Status: Accepted
Date: 2026-12-06

## Context

The service has real rules (the media lifecycle, what can be queued or retried, which types are supported) and several things that change independently: the database, the object store, the HTTP API and the processing tools. It is also small, and Go favours plain code over layers of abstraction.

## Decision

Keep the rules and use cases in `internal/media`, which imports nothing from HTTP, Postgres or S3. It defines the two small interfaces it needs (`Repository`, `Storage`), where they are used, and the adapters (`internal/postgres`, `internal/storage`, `internal/httpapi`) implement them. Packages are organised by what they do, not by technical layer. No CQRS, event sourcing or generic framework.

The `worker` and `processing` packages follow the same idea: the worker depends on a `Processor` interface and does not know about libvips or ffmpeg.

## Alternatives considered

- **A flat package with handlers calling SQL directly.** The quickest start, and fine for a prototype. The lifecycle rules would end up scattered and could only be tested through HTTP and a database.
- **Full DDD with aggregates, repositories per aggregate, domain events and CQRS.** Powerful for large domains with many writers and complex reads. Here there is one entity with five states, so it would add ceremony, files and indirection with nothing to gain.

## Consequences

- The business rules are unit-tested with in-memory fakes in milliseconds, with no database or network.
- Swapping the store (for example from Spaces to another S3-compatible service) touches one package.
- Reads and writes share the same model and service. If read patterns diverge sharply (search, feeds, reporting), a separate read model can be added then.
- The boundary is only as good as discipline: nothing in the compiler stops `media` from importing an adapter. The package layout and review are what keep it honest.
