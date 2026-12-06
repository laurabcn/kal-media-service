// Package processing turns uploaded originals into the renditions the app serves.
package processing

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"kal/internal/media"
)

const (
	defaultMaxImageBytes = 50 << 20
	webpQuality          = 80
)

// Images creates WebP thumbnails with libvips (the vipsthumbnail CLI).
//
// Shelling out keeps the build free of cgo, and libvips decodes JPEG with
// shrink-on-load and streams the rest, so memory stays small. Metadata (EXIF,
// including GPS position) is stripped and orientation is applied, so
// thumbnails are safe to share and display upright.
type Images struct {
	Store Store
	// MaxBytes caps the size of an original; 0 means 50 MiB.
	MaxBytes int64
}

func (p Images) Process(ctx context.Context, m media.Media) error {
	dir, err := os.MkdirTemp("", "kal-image-*")
	if err != nil {
		return fmt.Errorf("create temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	original := filepath.Join(dir, "original")
	limit := p.MaxBytes
	if limit == 0 {
		limit = defaultMaxImageBytes
	}
	if err := download(ctx, p.Store, m.ObjectKey, original, limit); err != nil {
		return err
	}
	return uploadThumbnails(ctx, p.Store, m.ID, original, dir)
}

// uploadThumbnails renders every thumbnail variant of src and uploads it.
func uploadThumbnails(ctx context.Context, store Store, id, src, dir string) error {
	for _, v := range media.ThumbnailVariants {
		out := filepath.Join(dir, v.Name+".webp")
		if err := makeThumbnail(ctx, src, out, v.MaxSide); err != nil {
			return fmt.Errorf("%s thumbnail: %w", v.Name, err)
		}
		if err := upload(ctx, store, media.ThumbnailKey(id, v), "image/webp", out); err != nil {
			return err
		}
	}
	return nil
}

// makeThumbnail fits src inside a side x side box without ever enlarging it.
func makeThumbnail(ctx context.Context, src, dst string, side int) error {
	size := strconv.Itoa(side) + "x" + strconv.Itoa(side) + ">" // ">" = only shrink
	_, err := runTool(ctx, "vipsthumbnail",
		[]string{src, "--size", size, "--output", dst + "[Q=" + strconv.Itoa(webpQuality) + ",strip]"},
		src, "original", dst, "thumbnail")
	return err
}
