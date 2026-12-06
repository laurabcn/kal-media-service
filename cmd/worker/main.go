package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"kal/internal/config"
	"kal/internal/media"
	"kal/internal/postgres"
	"kal/internal/processing"
	"kal/internal/storage"
	"kal/internal/webhook"
	"kal/internal/worker"

	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("worker stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	store, err := storage.NewS3(ctx, cfg.S3)
	if err != nil {
		return err
	}

	log.Info("worker started")
	(&worker.Runner{
		Repo: postgres.NewRepository(pool),
		Processor: processing.ByKind{
			media.KindImage: processing.Images{Store: store},
			media.KindVideo: processing.Videos{Store: store},
		},
		Notifier:      webhook.New(cfg.WebhookURL, cfg.WebhookSecret),
		Cleaner:       store,
		KeepOriginals: cfg.KeepOriginals,
		Log:           log,
		MaxAttempts:   cfg.MaxAttempts,
		PollEvery:     2 * time.Second,
		JobTimeout:    10 * time.Minute,
	}).Run(ctx)
	return nil
}
