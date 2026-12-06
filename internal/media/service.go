package media

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// DownloadTTL is how long the thumbnail URLs returned by the API stay valid.
const DownloadTTL = time.Hour

type Service struct {
	repo      Repository
	store     Storage
	uploadTTL time.Duration
}

func NewService(repo Repository, store Storage, uploadTTL time.Duration) *Service {
	return &Service{repo: repo, store: store, uploadTTL: uploadTTL}
}

// ThumbnailURLs returns time-limited URLs for the thumbnails of a media item
// that has finished processing (for a video, of its poster frame), keyed by
// variant name. Before that it returns nil.
func (s *Service) ThumbnailURLs(ctx context.Context, m Media) (map[string]string, error) {
	if m.Status != StatusReady {
		return nil, nil
	}
	urls := make(map[string]string, len(ThumbnailVariants))
	for _, v := range ThumbnailVariants {
		u, err := s.store.PresignDownload(ctx, ThumbnailKey(m.ID, v), DownloadTTL)
		if err != nil {
			return nil, fmt.Errorf("presign %s thumbnail: %w", v.Name, err)
		}
		urls[v.Name] = u
	}
	return urls, nil
}

// Register creates the media record (once) and, while the file is still
// awaited, returns a presigned URL the client can PUT the file to.
// Calling it again with the same id is safe and returns the same state.
func (s *Service) Register(ctx context.Context, id, contentType string) (Media, string, error) {
	if !uuidRe.MatchString(id) {
		return Media{}, "", ErrInvalidID
	}
	kind, err := KindFromContentType(contentType)
	if err != nil {
		return Media{}, "", err
	}

	m, err := s.repo.Create(ctx, Media{
		ID:          id,
		Kind:        kind,
		ContentType: contentType,
		ObjectKey:   "originals/" + id,
	})
	if err != nil {
		return Media{}, "", fmt.Errorf("create media: %w", err)
	}
	if m.Status == StatusDeleting {
		return Media{}, "", ErrDeleting
	}
	if m.Status != StatusAwaitingUpload {
		return m, "", nil
	}

	url, err := s.store.PresignUpload(ctx, m.ObjectKey, m.ContentType, s.uploadTTL)
	if err != nil {
		return Media{}, "", fmt.Errorf("presign upload: %w", err)
	}
	return m, url, nil
}

// VideoURL returns a time-limited URL for the web rendition of a video that is
// ready, or "" for anything else.
func (s *Service) VideoURL(ctx context.Context, m Media) (string, error) {
	if m.Kind != KindVideo || m.Status != StatusReady {
		return "", nil
	}
	u, err := s.store.PresignDownload(ctx, VideoKey(m.ID), DownloadTTL)
	if err != nil {
		return "", fmt.Errorf("presign video: %w", err)
	}
	return u, nil
}

// RequestProcessing queues the media for processing once the file is in the
// store. It is what the Python cron calls after an upload, or again later to
// retry a failed item. Safe to call repeatedly.
func (s *Service) RequestProcessing(ctx context.Context, id string) (Media, error) {
	if !uuidRe.MatchString(id) {
		return Media{}, ErrInvalidID
	}
	m, err := s.Get(ctx, id)
	if err != nil {
		return Media{}, err
	}
	if m.Status != StatusAwaitingUpload && m.Status != StatusFailed {
		return m, nil
	}

	ok, err := s.store.Exists(ctx, m.ObjectKey)
	if err != nil {
		return Media{}, fmt.Errorf("check upload: %w", err)
	}
	if !ok {
		return Media{}, ErrNotUploaded
	}
	return s.repo.Enqueue(ctx, id)
}

// Get returns the media, or ErrNotFound if it does not exist or is being deleted.
func (s *Service) Get(ctx context.Context, id string) (Media, error) {
	if !uuidRe.MatchString(id) {
		return Media{}, ErrInvalidID
	}
	m, err := s.repo.Get(ctx, id)
	if err != nil {
		return Media{}, err
	}
	if m.Status == StatusDeleting {
		return Media{}, ErrNotFound
	}
	return m, nil
}

// Delete removes a media item and all its files. It is idempotent: deleting
// something that is already gone succeeds, so the caller can retry freely.
//
// The order matters. The item is first marked as deleting (hidden, and no
// longer picked up by workers), then its files go, and only then its row. If
// anything fails half way the row is still there, and repeating the call
// finishes the job instead of leaving files nobody knows about.
func (s *Service) Delete(ctx context.Context, id string) error {
	if !uuidRe.MatchString(id) {
		return ErrInvalidID
	}
	m, err := s.repo.MarkDeleting(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("mark deleting: %w", err)
	}
	if err := s.store.Delete(ctx, ObjectKeys(m)...); err != nil {
		return fmt.Errorf("delete files: %w", err)
	}
	if err := s.repo.Delete(ctx, id); err != nil {
		return fmt.Errorf("delete record: %w", err)
	}
	return nil
}
