// Package media holds the domain of the media service: what a media item is,
// its lifecycle, and the rules for moving it through that lifecycle.
package media

import (
	"context"
	"errors"
	"regexp"
	"time"
)

type Status string

const (
	StatusAwaitingUpload Status = "awaiting_upload"
	StatusQueued         Status = "queued"
	StatusProcessing     Status = "processing"
	StatusReady          Status = "ready"
	StatusFailed         Status = "failed"
)

type Kind string

const (
	KindImage Kind = "image"
	KindVideo Kind = "video"
)

var (
	ErrNotFound        = errors.New("media not found")
	ErrInvalidID       = errors.New("id must be a UUID")
	ErrUnsupportedType = errors.New("unsupported content type")
	ErrNotUploaded     = errors.New("file has not been uploaded yet")
	ErrNoWork          = errors.New("no media to process")
	// ErrUnprocessable marks a file that can never be processed (corrupt,
	// not really an image, too large). Retrying it would be pointless.
	ErrUnprocessable = errors.New("file cannot be processed")
)

// Media is one uploaded photo or video. The ID is chosen by the caller (the
// Python backend), which is what makes every operation idempotent.
type Media struct {
	ID          string
	Kind        Kind
	ContentType string
	ObjectKey   string
	Status      Status
	Attempts    int
	LastError   string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// Repository persists media. Implemented by internal/postgres.
type Repository interface {
	// Create inserts m, or returns the existing item when the ID is taken.
	Create(ctx context.Context, m Media) (Media, error)
	Get(ctx context.Context, id string) (Media, error)
	// Enqueue moves awaiting_upload/failed items to queued (resetting
	// attempts). Items in any other state are returned unchanged.
	Enqueue(ctx context.Context, id string) (Media, error)
	// ClaimNext atomically takes one queued item (or one stuck in
	// processing for longer than staleAfter). Returns ErrNoWork if none.
	ClaimNext(ctx context.Context, staleAfter time.Duration) (Media, error)
	Complete(ctx context.Context, id string) (Media, error)
	// Fail records an error: the item is requeued with a backoff, or marked
	// failed once it has used maxAttempts.
	Fail(ctx context.Context, id, reason string, maxAttempts int) (Media, error)
}

// Storage is the object store (S3 / DigitalOcean Spaces). Implemented by internal/storage.
type Storage interface {
	PresignUpload(ctx context.Context, key, contentType string, ttl time.Duration) (string, error)
	PresignDownload(ctx context.Context, key string, ttl time.Duration) (string, error)
	Exists(ctx context.Context, key string) (bool, error)
}

// Variant is a derived rendition of an image.
type Variant struct {
	Name    string
	MaxSide int // longest side in pixels; images are never enlarged
}

// ThumbnailVariants are generated for every image, in this order.
var ThumbnailVariants = []Variant{
	{Name: "small", MaxSide: 320},
	{Name: "large", MaxSide: 1280},
}

// ThumbnailKey is where a thumbnail lives in the object store. The key is
// deterministic, so reprocessing overwrites it and the API needs no extra state.
func ThumbnailKey(id string, v Variant) string {
	return "thumbnails/" + id + "/" + v.Name + ".webp"
}

// VideoKey is where the web rendition of a video lives in the object store.
func VideoKey(id string) string {
	return "videos/" + id + "/web.mp4"
}

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

var contentTypes = map[string]Kind{
	"image/jpeg":      KindImage,
	"image/png":       KindImage,
	"image/webp":      KindImage,
	"image/heic":      KindImage,
	"video/mp4":       KindVideo,
	"video/quicktime": KindVideo,
	"video/webm":      KindVideo,
}

func KindFromContentType(ct string) (Kind, error) {
	k, ok := contentTypes[ct]
	if !ok {
		return "", ErrUnsupportedType
	}
	return k, nil
}
