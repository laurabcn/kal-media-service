// Package processing turns uploaded originals into the renditions the app serves.
package processing

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"kal/internal/media"
)

// Store is the part of the object store that processing needs.
type Store interface {
	Download(ctx context.Context, key string, dst io.Writer) error
	Upload(ctx context.Context, key, contentType string, body io.ReadSeeker) error
}

const (
	// defaultMaxBytes bounds what a worker will download and decode.
	defaultMaxBytes = 50 << 20
	webpQuality     = 80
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
	if err := p.download(ctx, m.ObjectKey, original); err != nil {
		return err
	}

	for _, v := range media.ThumbnailVariants {
		out := filepath.Join(dir, v.Name+".webp")
		if err := makeThumbnail(ctx, original, out, v.MaxSide); err != nil {
			return fmt.Errorf("%s thumbnail: %w", v.Name, err)
		}
		if err := p.upload(ctx, media.ThumbnailKey(m.ID, v), out); err != nil {
			return err
		}
	}
	return nil
}

func (p Images) download(ctx context.Context, key, path string) error {
	f, err := os.Create(path) //nolint:gosec // path is inside our own temp dir
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	defer func() { _ = f.Close() }()

	limit := p.MaxBytes
	if limit == 0 {
		limit = defaultMaxBytes
	}
	w := &limitedWriter{w: f, remaining: limit}
	if err := p.Store.Download(ctx, key, w); err != nil {
		if errors.Is(err, errTooLarge) {
			return fmt.Errorf("%w: original is larger than %d bytes", media.ErrUnprocessable, limit)
		}
		return fmt.Errorf("download original: %w", err)
	}
	return nil
}

func (p Images) upload(ctx context.Context, key, path string) error {
	f, err := os.Open(path) //nolint:gosec // path is inside our own temp dir
	if err != nil {
		return fmt.Errorf("open thumbnail: %w", err)
	}
	defer func() { _ = f.Close() }()

	if err := p.Store.Upload(ctx, key, "image/webp", f); err != nil {
		return fmt.Errorf("upload %s: %w", key, err)
	}
	return nil
}

// makeThumbnail fits src inside a side x side box without ever enlarging it.
func makeThumbnail(ctx context.Context, src, dst string, side int) error {
	size := strconv.Itoa(side) + "x" + strconv.Itoa(side) + ">" // ">" = only shrink
	cmd := exec.CommandContext(ctx, "vipsthumbnail", src,       //nolint:gosec // fixed binary, args are not user-controlled
		"--size", size,
		"--output", dst+"[Q="+strconv.Itoa(webpQuality)+",strip]",
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err() // timed out or shutting down: worth retrying
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			// libvips understood the call but rejected the file. The message
			// reaches API clients, so it must not reveal our temp paths.
			msg := bytes.ReplaceAll(stderr.Bytes(), []byte(src), []byte("original"))
			msg = bytes.ReplaceAll(msg, []byte(dst), []byte("thumbnail"))
			return fmt.Errorf("%w: %s", media.ErrUnprocessable, bytes.TrimSpace(msg))
		}
		return fmt.Errorf("run vipsthumbnail: %w", err) // e.g. binary missing
	}
	return nil
}

var errTooLarge = errors.New("too large")

// limitedWriter fails once more than `remaining` bytes have been written.
type limitedWriter struct {
	w         io.Writer
	remaining int64
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > l.remaining {
		return 0, errTooLarge
	}
	l.remaining -= int64(len(p))
	return l.w.Write(p)
}
