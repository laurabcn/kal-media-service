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

// Cleaner removes objects from the store.
type Cleaner interface {
	Delete(ctx context.Context, keys ...string) error
}

type Runner struct {
	Repo      media.Repository
	Processor Processor
	Notifier  Notifier
	// Cleaner removes the original once an item is ready (unless KeepOriginals),
	// and whatever a worker wrote for an item that was deleted while it worked.
	Cleaner Cleaner
	// KeepOriginals keeps the uploaded file after processing. By default it is
	// deleted: only the re-encoded renditions are ever served.
	KeepOriginals bool
	Log           *slog.Logger
	MaxAttempts   int
	PollEvery     time.Duration
	JobTimeout    time.Duration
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
		maxAttempts := r.MaxAttempts
		if errors.Is(procErr, media.ErrUnprocessable) {
			maxAttempts = m.Attempts // this file will never work: give up now
		}
		final, err = r.Repo.Fail(context.WithoutCancel(ctx), m.ID, procErr.Error(), maxAttempts)
	} else {
		final, err = r.Repo.Complete(context.WithoutCancel(ctx), m.ID)
	}
	if errors.Is(err, media.ErrNotFound) {
		// Deleted while we were working on it. Delete may already have swept
		// the store before we wrote our output, so remove it again.
		log.Info("media was deleted while processing; removing its files")
		if cerr := r.Cleaner.Delete(context.WithoutCancel(ctx), media.ObjectKeys(m)...); cerr != nil {
			log.Error("remove files of a deleted media", "err", cerr)
		}
		return
	}
	if err != nil {
		log.Error("save result", "err", err)
		return
	}
	log.Info("media processed", "status", final.Status)

	// A failed item keeps its original: a retry needs it.
	if final.Status == media.StatusReady && !r.KeepOriginals {
		if err := r.Cleaner.Delete(context.WithoutCancel(ctx), m.ObjectKey); err != nil {
			log.Warn("could not delete the original", "err", err)
		}
	}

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
