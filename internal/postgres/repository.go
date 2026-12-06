// Package postgres implements media.Repository on top of PostgreSQL.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"kal/internal/media"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const cols = `id, kind, content_type, object_key, status, attempts, last_error, created_at, updated_at`

type Repository struct{ pool *pgxpool.Pool }

func NewRepository(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

func scan(row pgx.Row) (media.Media, error) {
	var (
		m              media.Media
		kind, statusDB string
	)
	err := row.Scan(&m.ID, &kind, &m.ContentType, &m.ObjectKey, &statusDB,
		&m.Attempts, &m.LastError, &m.CreatedAt, &m.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return media.Media{}, media.ErrNotFound
	}
	if err != nil {
		return media.Media{}, err
	}
	m.Kind = media.Kind(kind)
	m.Status = media.Status(statusDB)
	return m, nil
}

func (r *Repository) Create(ctx context.Context, m media.Media) (media.Media, error) {
	_, err := r.pool.Exec(ctx,
		`INSERT INTO media (id, kind, content_type, object_key) VALUES ($1, $2, $3, $4)
		 ON CONFLICT (id) DO NOTHING`,
		m.ID, string(m.Kind), m.ContentType, m.ObjectKey)
	if err != nil {
		return media.Media{}, fmt.Errorf("insert: %w", err)
	}
	return r.Get(ctx, m.ID)
}

func (r *Repository) Get(ctx context.Context, id string) (media.Media, error) {
	return scan(r.pool.QueryRow(ctx, `SELECT `+cols+` FROM media WHERE id = $1`, id))
}

func (r *Repository) Enqueue(ctx context.Context, id string) (media.Media, error) {
	m, err := scan(r.pool.QueryRow(ctx,
		`UPDATE media
		    SET status = 'queued', attempts = 0, last_error = '', run_after = now(), updated_at = now()
		  WHERE id = $1 AND status IN ('awaiting_upload', 'failed')
		  RETURNING `+cols, id))
	if errors.Is(err, media.ErrNotFound) {
		// Nothing to change: unknown id, or already queued/processing/ready.
		return r.Get(ctx, id)
	}
	return m, err
}

func (r *Repository) ClaimNext(ctx context.Context, staleAfter time.Duration) (media.Media, error) {
	m, err := scan(r.pool.QueryRow(ctx,
		`UPDATE media
		    SET status = 'processing', attempts = attempts + 1, updated_at = now()
		  WHERE id = (
		        SELECT id FROM media
		         WHERE (status = 'queued' AND run_after <= now())
		            OR (status = 'processing' AND updated_at < now() - make_interval(secs => $1))
		         ORDER BY run_after
		           FOR UPDATE SKIP LOCKED
		         LIMIT 1)
		  RETURNING `+cols, staleAfter.Seconds()))
	if errors.Is(err, media.ErrNotFound) {
		return media.Media{}, media.ErrNoWork
	}
	return m, err
}

func (r *Repository) Complete(ctx context.Context, id string) (media.Media, error) {
	return scan(r.pool.QueryRow(ctx,
		`UPDATE media SET status = 'ready', last_error = '', updated_at = now()
		  WHERE id = $1 AND status = 'processing' RETURNING `+cols, id))
}

func (r *Repository) Fail(ctx context.Context, id, reason string, maxAttempts int) (media.Media, error) {
	return scan(r.pool.QueryRow(ctx,
		`UPDATE media
		    SET status = CASE WHEN attempts >= $3 THEN 'failed' ELSE 'queued' END,
		        last_error = $2,
		        run_after = now() + make_interval(secs => attempts * 30),
		        updated_at = now()
		  WHERE id = $1 AND status = 'processing' RETURNING `+cols, id, reason, maxAttempts))
}

func (r *Repository) MarkDeleting(ctx context.Context, id string) (media.Media, error) {
	return scan(r.pool.QueryRow(ctx,
		`UPDATE media SET status = 'deleting', updated_at = now()
		  WHERE id = $1 RETURNING `+cols, id))
}

func (r *Repository) Delete(ctx context.Context, id string) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM media WHERE id = $1 AND status = 'deleting'`, id)
	return err
}
