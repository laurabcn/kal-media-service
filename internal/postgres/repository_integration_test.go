//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"kal/internal/media"
	"kal/internal/postgres"
	"kal/internal/testutil"
)

const staleAfter = 20 * time.Minute

func newRepo(t *testing.T) (*postgres.Repository, *pgxpool.Pool) {
	t.Helper()
	pool := testutil.NewDB(t)
	return postgres.NewRepository(pool), pool
}

func newMedia() media.Media {
	id := testutil.NewID()
	return media.Media{ID: id, Kind: media.KindImage, ContentType: "image/jpeg", ObjectKey: "originals/" + id}
}

// queued creates an item and moves it to queued.
func queued(t *testing.T, repo *postgres.Repository) media.Media {
	t.Helper()
	ctx := context.Background()
	m, err := repo.Create(ctx, newMedia())
	if err != nil {
		t.Fatal(err)
	}
	m, err = repo.Enqueue(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestCreateAndGet(t *testing.T) {
	repo, _ := newRepo(t)
	ctx := context.Background()

	in := newMedia()
	created, err := repo.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if created.Status != media.StatusAwaitingUpload || created.Attempts != 0 || created.CreatedAt.IsZero() {
		t.Fatalf("unexpected new item: %+v", created)
	}

	// The same ID again returns the original, even if the caller now says something else.
	again := in
	again.ContentType = "image/png"
	got, err := repo.Create(ctx, again)
	if err != nil {
		t.Fatal(err)
	}
	if got.ContentType != "image/jpeg" || !got.CreatedAt.Equal(created.CreatedAt) {
		t.Fatalf("second Create changed the item: %+v", got)
	}

	if _, err := repo.Get(ctx, testutil.NewID()); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("Get unknown id: got %v, want ErrNotFound", err)
	}
}

func TestEnqueue(t *testing.T) {
	repo, pool := newRepo(t)
	ctx := context.Background()

	m, err := repo.Create(ctx, newMedia())
	if err != nil {
		t.Fatal(err)
	}

	for range 2 { // repeating it changes nothing
		got, err := repo.Enqueue(ctx, m.ID)
		if err != nil || got.Status != media.StatusQueued {
			t.Fatalf("got %+v, %v; want queued", got, err)
		}
	}

	if _, err := repo.Enqueue(ctx, testutil.NewID()); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("Enqueue unknown id: got %v, want ErrNotFound", err)
	}

	// A ready item is left alone.
	if _, err := repo.ClaimNext(ctx, staleAfter); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Complete(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Enqueue(ctx, m.ID)
	if err != nil || got.Status != media.StatusReady {
		t.Fatalf("Enqueue on a ready item: got %+v, %v; want it unchanged", got, err)
	}

	// A failed item can be retried, and gets its attempts back.
	if _, err := pool.Exec(ctx, `UPDATE media SET status = 'failed', attempts = 5, last_error = 'boom' WHERE id = $1`, m.ID); err != nil {
		t.Fatal(err)
	}
	got, err = repo.Enqueue(ctx, m.ID)
	if err != nil || got.Status != media.StatusQueued || got.Attempts != 0 || got.LastError != "" {
		t.Fatalf("Enqueue on a failed item: got %+v, %v; want queued with attempts reset", got, err)
	}
}

func TestClaimNext(t *testing.T) {
	repo, pool := newRepo(t)
	ctx := context.Background()

	if _, err := repo.ClaimNext(ctx, staleAfter); !errors.Is(err, media.ErrNoWork) {
		t.Fatalf("empty queue: got %v, want ErrNoWork", err)
	}

	// Waiting for an upload is not claimable.
	if _, err := repo.Create(ctx, newMedia()); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ClaimNext(ctx, staleAfter); !errors.Is(err, media.ErrNoWork) {
		t.Fatalf("awaiting_upload item was claimed: %v", err)
	}

	want := queued(t, repo)
	got, err := repo.ClaimNext(ctx, staleAfter)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != want.ID || got.Status != media.StatusProcessing || got.Attempts != 1 {
		t.Fatalf("claimed %+v, want %s processing on attempt 1", got, want.ID)
	}

	// Claimed means taken: nobody else gets it while it is being worked on.
	if _, err := repo.ClaimNext(ctx, staleAfter); !errors.Is(err, media.ErrNoWork) {
		t.Fatalf("an item in progress was claimed again: %v", err)
	}

	// ... until its worker has clearly died.
	if _, err := pool.Exec(ctx, `UPDATE media SET updated_at = now() - interval '1 hour' WHERE id = $1`, got.ID); err != nil {
		t.Fatal(err)
	}
	reclaimed, err := repo.ClaimNext(ctx, staleAfter)
	if err != nil {
		t.Fatalf("stale item was not reclaimed: %v", err)
	}
	if reclaimed.ID != got.ID || reclaimed.Attempts != 2 {
		t.Fatalf("reclaimed %+v, want %s on attempt 2", reclaimed, got.ID)
	}
}

func TestEachItemIsClaimedByExactlyOneWorker(t *testing.T) {
	repo, _ := newRepo(t)
	ctx := context.Background()

	const items, workers = 40, 10
	for range items {
		queued(t, repo)
	}

	var (
		mu     sync.Mutex
		claims = map[string]int{}
		wg     sync.WaitGroup
	)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				m, err := repo.ClaimNext(ctx, staleAfter)
				if errors.Is(err, media.ErrNoWork) {
					return
				}
				if err != nil {
					t.Errorf("ClaimNext: %v", err)
					return
				}
				mu.Lock()
				claims[m.ID]++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if len(claims) != items {
		t.Errorf("%d of %d items were claimed", len(claims), items)
	}
	for id, n := range claims {
		if n != 1 {
			t.Errorf("item %s was claimed %d times", id, n)
		}
	}
}

func TestFailRetriesWithBackoffThenGivesUp(t *testing.T) {
	repo, pool := newRepo(t)
	ctx := context.Background()
	const maxAttempts = 2

	m := queued(t, repo)
	if _, err := repo.ClaimNext(ctx, staleAfter); err != nil { // attempt 1
		t.Fatal(err)
	}

	got, err := repo.Fail(ctx, m.ID, "first failure", maxAttempts)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != media.StatusQueued || got.LastError != "first failure" {
		t.Fatalf("after attempt 1: %+v, want queued with the error recorded", got)
	}
	// It waits before the next try instead of being picked up straight away.
	if _, err := repo.ClaimNext(ctx, staleAfter); !errors.Is(err, media.ErrNoWork) {
		t.Fatalf("a failed item was retried without waiting: %v", err)
	}

	// Make the wait pass, then fail the last allowed attempt.
	if _, err := pool.Exec(ctx, `UPDATE media SET run_after = now() WHERE id = $1`, m.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ClaimNext(ctx, staleAfter); err != nil { // attempt 2
		t.Fatal(err)
	}
	got, err = repo.Fail(ctx, m.ID, "second failure", maxAttempts)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != media.StatusFailed || got.Attempts != maxAttempts {
		t.Fatalf("after attempt %d: %+v, want failed", maxAttempts, got)
	}
	if _, err := repo.ClaimNext(ctx, staleAfter); !errors.Is(err, media.ErrNoWork) {
		t.Fatalf("a failed item is still being claimed: %v", err)
	}
}

func TestFailWithAttemptsAsLimitGivesUpAtOnce(t *testing.T) {
	// The worker does this for files that can never be processed.
	repo, _ := newRepo(t)
	ctx := context.Background()

	m := queued(t, repo)
	claimed, err := repo.ClaimNext(ctx, staleAfter)
	if err != nil {
		t.Fatal(err)
	}
	got, err := repo.Fail(ctx, m.ID, "not an image", claimed.Attempts)
	if err != nil || got.Status != media.StatusFailed {
		t.Fatalf("got %+v, %v; want failed on the first attempt", got, err)
	}
}

func TestComplete(t *testing.T) {
	repo, pool := newRepo(t)
	ctx := context.Background()

	m := queued(t, repo)
	if _, err := repo.ClaimNext(ctx, staleAfter); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Fail(ctx, m.ID, "transient", 5); err != nil {
		t.Fatal(err)
	}
	// Retry: wait is over, a worker takes it again, and this time it works.
	if _, err := pool.Exec(ctx, `UPDATE media SET run_after = now() WHERE id = $1`, m.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ClaimNext(ctx, staleAfter); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Complete(ctx, m.ID)
	if err != nil || got.Status != media.StatusReady || got.LastError != "" {
		t.Fatalf("got %+v, %v; want ready with the old error cleared", got, err)
	}

	if _, err := repo.Complete(ctx, testutil.NewID()); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("Complete unknown id: got %v, want ErrNotFound", err)
	}
	// Only an item being processed can be completed or failed.
	if _, err := repo.Complete(ctx, m.ID); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("Complete on a ready item: got %v, want ErrNotFound", err)
	}
}

func TestDeletingHidesItFromWorkersAndCannotBeUndone(t *testing.T) {
	repo, pool := newRepo(t)
	ctx := context.Background()

	m := queued(t, repo)
	if _, err := repo.ClaimNext(ctx, staleAfter); err != nil { // a worker is on it
		t.Fatal(err)
	}

	got, err := repo.MarkDeleting(ctx, m.ID)
	if err != nil || got.Status != media.StatusDeleting {
		t.Fatalf("MarkDeleting: %+v, %v", got, err)
	}
	if again, err := repo.MarkDeleting(ctx, m.ID); err != nil || again.Status != media.StatusDeleting {
		t.Fatalf("MarkDeleting is not repeatable: %+v, %v", again, err)
	}

	// The worker finishes after the fact: it must not bring the item back.
	if _, err := repo.Complete(ctx, m.ID); !errors.Is(err, media.ErrNotFound) {
		t.Errorf("Complete on a deleting item: got %v, want ErrNotFound", err)
	}
	if _, err := repo.Fail(ctx, m.ID, "boom", 5); !errors.Is(err, media.ErrNotFound) {
		t.Errorf("Fail on a deleting item: got %v, want ErrNotFound", err)
	}
	if after, _ := repo.Get(ctx, m.ID); after.Status != media.StatusDeleting {
		t.Errorf("status is %q after the worker finished, want it to stay deleting", after.Status)
	}

	// Not even a stale claim (a worker that died) may pick it up again.
	if _, err := pool.Exec(ctx, `UPDATE media SET updated_at = now() - interval '1 hour' WHERE id = $1`, m.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ClaimNext(ctx, staleAfter); !errors.Is(err, media.ErrNoWork) {
		t.Errorf("a deleting item was claimed: %v", err)
	}

	if _, err := repo.MarkDeleting(ctx, testutil.NewID()); !errors.Is(err, media.ErrNotFound) {
		t.Errorf("MarkDeleting unknown id: got %v, want ErrNotFound", err)
	}
}

func TestDelete(t *testing.T) {
	repo, _ := newRepo(t)
	ctx := context.Background()

	keep, err := repo.Create(ctx, newMedia())
	if err != nil {
		t.Fatal(err)
	}
	gone := queued(t, repo)

	// Only an item already marked as deleting can be removed.
	if err := repo.Delete(ctx, gone.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Get(ctx, gone.ID); err != nil {
		t.Fatalf("Delete removed an item that was not marked: %v", err)
	}

	if _, err := repo.MarkDeleting(ctx, gone.ID); err != nil {
		t.Fatal(err)
	}
	for range 2 { // and removing it twice is fine
		if err := repo.Delete(ctx, gone.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := repo.Get(ctx, gone.ID); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("Get after Delete: got %v, want ErrNotFound", err)
	}
	if _, err := repo.Get(ctx, keep.ID); err != nil {
		t.Fatalf("an unrelated item disappeared: %v", err)
	}
}
