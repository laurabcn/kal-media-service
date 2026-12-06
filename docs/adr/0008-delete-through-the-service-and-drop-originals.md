# 0008. Delete through the service, and drop originals once processed

Status: Accepted
Date: 2026-12-06

## Context

Images and videos appear in the chat of a kal. Users, kals and permissions belong to the Python backend, but the files belong to this service: only it holds the storage credentials. Two questions follow.

- When a kal or a user is removed, or someone deletes one photo, who removes the files?
- The goal of processing is that only small, re-encoded renditions reach the chat. Is there any reason to keep the original?

## Decision

**Deletion goes through the API.** `DELETE /media/{id}` removes the renditions, any original still there and the record. The Python backend calls it for each item it has linked to a kal or user, which is how a cascade delete is done. The backend never needs, and does not get, access to the bucket.

The operation is idempotent (`204` even if the item is gone), and it is ordered so that an interruption can be resumed: the record is first marked `deleting` (hidden from clients and skipped by workers), then the files are removed, and only then the record. If it fails half way, the record still exists and repeating the call finishes the job.

A worker may be processing the item at that moment and write thumbnails after the delete has swept the store. To avoid orphans, `Complete` and `Fail` only act on an item that is still `processing`; when they find it gone the worker removes everything it wrote (`media.ObjectKeys` lists every possible object, and deleting a key that was never written is harmless).

**The original is deleted once the item is `ready`** (`KEEP_ORIGINALS=true` keeps it). A failed item keeps its original, because a retry needs it. This supersedes the part of [0006](0006-short-low-quality-videos.md) that kept originals.

## Alternatives considered

- **The Python backend deletes objects itself.** It would need bucket credentials, and two systems would know the storage layout (keys, renditions). Any change to the renditions would have to be made in both.
- **Delete the record first, then the files.** A failure in between leaves files nobody can find or remove. Marking first and deleting last never loses track of anything.
- **Lifecycle rules in the bucket instead of an API.** Fine as a safety net for abandoned uploads, but it cannot express "delete this user's photos now".
- **Keep originals.** Lets us reprocess at higher quality later. But the original is never served, so it only costs storage and keeps an un-re-encoded file of unknown content in the bucket; the renditions are what the app needs.

## Consequences

- Storage shrinks to the renditions, and the only copy of a user's file that is ever served has been re-encoded by us.
- Reprocessing an item at another quality is no longer possible after it is `ready`. If that becomes a need, set `KEEP_ORIGINALS=true` for new uploads; it does not bring back deleted ones.
- Deleting a kal with hundreds of photos means hundreds of calls. A batch endpoint can be added when that hurts.
- A client holding a presigned upload URL can still `PUT` to it for up to 15 minutes after the item is ready or deleted, recreating an original nobody refers to. A later `DELETE` removes it, and a bucket lifecycle rule on `originals/` would catch the rest.
- The state `deleting` is internal and never appears in the API: reads answer `404`, and registering the same ID again answers `409` until the delete has finished.
