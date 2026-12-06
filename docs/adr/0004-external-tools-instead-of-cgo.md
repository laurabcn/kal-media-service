# 0004. Run libvips and ffmpeg as external programs, not through cgo

Status: Accepted
Date: 2026-12-06

## Context

The worker must decode untrusted images and videos, including HEIC from phones, and produce thumbnails and a small web video. The mature tools for this are libvips and ffmpeg, both written in C. Go can use them through cgo bindings or by running their command-line tools.

## Decision

Run `vipsthumbnail`, `ffprobe` and `ffmpeg` as child processes (`internal/processing/tools.go`). The Go build stays `CGO_ENABLED=0`, and only the worker image installs the tools; the API image stays minimal.

How exit codes are interpreted matters: a program that exits with an error has judged the *file* bad, which is `ErrUnprocessable` and is not retried. Being killed by a signal (for example out of memory) or hitting the job timeout is not the file's fault, so it is retried. Error output is passed through a redaction step so temp paths never reach API clients.

## Alternatives considered

- **govips or similar cgo bindings.** Faster (no process start, no temp files) and a richer API, but the build needs a C toolchain and the dev headers, binaries stop being static, cross-compiling gets harder, and a bug in the C library can crash the worker process itself. Running the tool separately gives a crash boundary for free.
- **Pure Go image libraries.** No dependencies, but slower, with weaker format support (no HEIC) and nothing comparable for video.
- **A hosted media service.** Convenient, but it adds cost and sends users' photos to a third party for a problem we can solve in a few hundred lines.

## Consequences

- Simple build, small API image, and a process boundary around decoders that parse hostile input.
- Each job pays a process start-up cost and writes temp files. For clips of a few seconds this is negligible.
- Behaviour depends on the installed tool versions, so tests run the real binaries and CI installs them. Locally they are skipped if the tools are missing, rather than failing.
- Untrusted input is hardened at the tool level: `VIPS_BLOCK_UNTRUSTED=1` for libvips, and a format and protocol whitelist for ffmpeg, so a crafted playlist cannot make it read other local files.
