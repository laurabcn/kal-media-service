package processing

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"kal/internal/media"
)

// Store is the part of the object store that processing needs.
type Store interface {
	Download(ctx context.Context, key string, dst io.Writer) error
	Upload(ctx context.Context, key, contentType string, body io.ReadSeeker) error
}

// runTool runs an external program (libvips, ffmpeg) on untrusted input and
// returns its stdout.
//
// redact is a list of old/new string pairs applied to error output: messages
// end up in API responses, so temp paths must not leak.
//
// A program that exits with an error has judged the file bad: that is
// media.ErrUnprocessable and will not be retried. Being killed by a signal
// (for example out of memory) or running out of time is not the file's fault
// and stays retryable.
func runTool(ctx context.Context, name string, args []string, redact ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // callers pass fixed program names and our own temp paths
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() >= 0 {
			msg := strings.NewReplacer(redact...).Replace(strings.TrimSpace(stderr.String()))
			if len(msg) > 500 {
				msg = msg[:500] + "..."
			}
			return nil, fmt.Errorf("%w: %s", media.ErrUnprocessable, msg)
		}
		return nil, fmt.Errorf("run %s: %w", name, err)
	}
	return stdout.Bytes(), nil
}

// download copies an object into a file, refusing anything above limit bytes.
func download(ctx context.Context, store Store, key, path string, limit int64) error {
	f, err := os.Create(path) //nolint:gosec // path is inside our own temp dir
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	defer func() { _ = f.Close() }()

	if err := store.Download(ctx, key, &limitedWriter{w: f, remaining: limit}); err != nil {
		if errors.Is(err, errTooLarge) {
			return fmt.Errorf("%w: original is larger than %d MiB", media.ErrUnprocessable, limit>>20)
		}
		return fmt.Errorf("download original: %w", err)
	}
	return nil
}

func upload(ctx context.Context, store Store, key, contentType, path string) error {
	f, err := os.Open(path) //nolint:gosec // path is inside our own temp dir
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	if err := store.Upload(ctx, key, contentType, f); err != nil {
		return fmt.Errorf("upload %s: %w", key, err)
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
