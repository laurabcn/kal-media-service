// Package worker claims queued media from the database and processes it.
package worker

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"kal/internal/media"
)

// Processor does the actual work on one media item (thumbnails, transcoding...).
type Processor interface {
	Process(ctx context.Context, m media.Media) error
}

// Notifier reports a finished item. Failures are only logged: the Python
// side also polls GET /media/{id}, so a lost webhook is not a lost result.
type Notifier interface {
	Notify(ctx context.Context, m media.Media) error
}

type Runner struct {
	Repo        media.Repository
	Processor   Processor
	Notifier    Notifier
	Log         *slog.Logger
	MaxAttempts int
	PollEvery   time.Duration
	JobTimeout  time.Duration
}

// Run blocks until ctx is cancelled.
func (r *Runner) Run(ctx context.Context) {
	for ctx.Err() == nil {
		m, err := r.Repo.ClaimNext(ctx, 2*r.JobTimeout)
		switch {
		case errors.Is(err, media.ErrNoWork):
			sleep(ctx, r.PollEvery)
		case err != nil:
			r.Log.Error("claim media", "err", err)
			sleep(ctx, r.PollEvery)
		default:
			r.handle(ctx, m)
		}
	}
}

func (r *Runner) handle(ctx context.Context, m media.Media) {
	log := r.Log.With("media_id", m.ID, "attempt", m.Attempts)

	jobCtx, cancel := context.WithTimeout(ctx, r.JobTimeout)
	defer cancel()

	var final media.Media
	var err error
	if procErr := r.Processor.Process(jobCtx, m); procErr != nil {
		log.Error("process media", "err", procErr)
		final, err = r.Repo.Fail(context.WithoutCancel(ctx), m.ID, procErr.Error(), r.MaxAttempts)
	} else {
		final, err = r.Repo.Complete(context.WithoutCancel(ctx), m.ID)
	}
	if err != nil {
		log.Error("save result", "err", err)
		return
	}
	log.Info("media processed", "status", final.Status)

	if final.Status == media.StatusReady || final.Status == media.StatusFailed {
		if err := r.Notifier.Notify(context.WithoutCancel(ctx), final); err != nil {
			log.Warn("webhook failed", "err", err)
		}
	}
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// LogProcessor is a placeholder: it only logs. Replace it with the real
// image/video processing (libvips, ffmpeg).
type LogProcessor struct{ Log *slog.Logger }

func (p LogProcessor) Process(_ context.Context, m media.Media) error {
	p.Log.Info("TODO: process media", "media_id", m.ID, "kind", m.Kind, "key", m.ObjectKey)
	return nil
}
