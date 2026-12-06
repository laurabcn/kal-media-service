# 0006. Accept only short videos and re-encode them at low quality

Status: Accepted (the decision to keep originals is superseded by [0008](0008-delete-through-the-service-and-drop-originals.md))
Date: 2026-12-06

## Context

Members of a knitting meetup share short clips: a stitch pattern, a finished piece, a moment from the day. Raw phone videos are large (a 6 second 1080p60 clip is about 12 MB) and storing, transcoding and streaming long ones is expensive. Nobody needs studio quality to see how a cable stitch is worked.

## Decision

Accept videos of at most **30 seconds** and **100 MiB**, and produce one web rendition: MP4 with H.264 video (CRF 30, `veryfast`, at most 30 fps, fitting in 854 px, never enlarged) and AAC audio at 64 kbit/s, with `+faststart` so playback starts before the download ends. Metadata such as location and device is removed. The same small and large WebP thumbnails as photos are made from a frame near the start.

Longer clips fail immediately with a clear error. A clip whose container does not state its duration (common with browser-recorded WebM) cannot be checked in advance, so it is cut at 30 seconds instead.

## Alternatives considered

- **Keep the original and serve it.** Cheapest to build, but phone clips are large, often HEVC (which many browsers cannot play), and carry location data.
- **Adaptive streaming (HLS or DASH, several resolutions).** The right answer for long, high-quality video; large cost in complexity, storage and processing for clips of a few seconds.
- **Higher quality or a longer limit.** The limits are constants in `internal/processing/videos.go` and cheap to change; they are low because the use case is.

## Consequences

- A 6 second 1080p60 clip of 11.7 MB becomes about 234 KB, which keeps storage, transcoding time and bandwidth small.
- Every video plays in any browser. The original stays in the bucket under `originals/` and is not deleted, so a better rendition can be produced later.
- Users who upload long videos get an error and must trim them first. The limit should be surfaced in the Python backend and the UI, not only here.
- Processing is CPU-bound but short; one worker handles clips one at a time. Resource limits on the worker container are still to be set before opening the service to many users.
