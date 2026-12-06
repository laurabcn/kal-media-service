package media_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"kal/internal/media"
)

const testID = "0b6b5f6e-3a55-4b43-9d3c-2f8f1f0f6a11"

type fakeRepo struct{ items map[string]media.Media }

func newFakeRepo() *fakeRepo { return &fakeRepo{items: map[string]media.Media{}} }

func (r *fakeRepo) Create(_ context.Context, m media.Media) (media.Media, error) {
	if existing, ok := r.items[m.ID]; ok {
		return existing, nil
	}
	m.Status = media.StatusAwaitingUpload
	r.items[m.ID] = m
	return m, nil
}

func (r *fakeRepo) Get(_ context.Context, id string) (media.Media, error) {
	m, ok := r.items[id]
	if !ok {
		return media.Media{}, media.ErrNotFound
	}
	return m, nil
}

func (r *fakeRepo) Enqueue(_ context.Context, id string) (media.Media, error) {
	m := r.items[id]
	m.Status = media.StatusQueued
	r.items[id] = m
	return m, nil
}

func (r *fakeRepo) ClaimNext(context.Context, time.Duration) (media.Media, error) {
	return media.Media{}, media.ErrNoWork
}

func (r *fakeRepo) Complete(context.Context, string) (media.Media, error) { return media.Media{}, nil }

func (r *fakeRepo) Fail(context.Context, string, string, int) (media.Media, error) {
	return media.Media{}, nil
}

type fakeStore struct{ exists bool }

func (s fakeStore) PresignUpload(_ context.Context, key, _ string, _ time.Duration) (string, error) {
	return "https://store.example/" + key, nil
}

func (s fakeStore) PresignDownload(_ context.Context, key string, _ time.Duration) (string, error) {
	return "https://store.example/get/" + key, nil
}

func (s fakeStore) Exists(context.Context, string) (bool, error) { return s.exists, nil }

func TestRegister(t *testing.T) {
	svc := media.NewService(newFakeRepo(), fakeStore{}, time.Minute)
	ctx := context.Background()

	t.Run("rejects invalid id", func(t *testing.T) {
		_, _, err := svc.Register(ctx, "nope", "image/jpeg")
		if !errors.Is(err, media.ErrInvalidID) {
			t.Fatalf("got %v, want ErrInvalidID", err)
		}
	})

	t.Run("rejects unsupported type", func(t *testing.T) {
		_, _, err := svc.Register(ctx, testID, "application/pdf")
		if !errors.Is(err, media.ErrUnsupportedType) {
			t.Fatalf("got %v, want ErrUnsupportedType", err)
		}
	})

	t.Run("is idempotent", func(t *testing.T) {
		first, url1, err := svc.Register(ctx, testID, "image/jpeg")
		if err != nil || url1 == "" {
			t.Fatalf("first call: url=%q err=%v", url1, err)
		}
		second, url2, err := svc.Register(ctx, testID, "image/jpeg")
		if err != nil || second.ID != first.ID || url2 == "" {
			t.Fatalf("second call: %+v url=%q err=%v", second, url2, err)
		}
	})
}

func TestRequestProcessing(t *testing.T) {
	ctx := context.Background()

	t.Run("fails while file is missing", func(t *testing.T) {
		repo := newFakeRepo()
		svc := media.NewService(repo, fakeStore{exists: false}, time.Minute)
		if _, _, err := svc.Register(ctx, testID, "video/mp4"); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.RequestProcessing(ctx, testID); !errors.Is(err, media.ErrNotUploaded) {
			t.Fatalf("got %v, want ErrNotUploaded", err)
		}
	})

	t.Run("queues once file exists, and repeats are no-ops", func(t *testing.T) {
		repo := newFakeRepo()
		svc := media.NewService(repo, fakeStore{exists: true}, time.Minute)
		if _, _, err := svc.Register(ctx, testID, "video/mp4"); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			m, err := svc.RequestProcessing(ctx, testID)
			if err != nil || m.Status != media.StatusQueued {
				t.Fatalf("got %+v err=%v, want queued", m, err)
			}
		}
	})
}

func TestInvalidIDsAreRejected(t *testing.T) {
	svc := media.NewService(newFakeRepo(), fakeStore{exists: true}, time.Minute)
	ctx := context.Background()

	if _, err := svc.Get(ctx, "not-a-uuid"); !errors.Is(err, media.ErrInvalidID) {
		t.Fatalf("Get: got %v, want ErrInvalidID", err)
	}
	if _, err := svc.RequestProcessing(ctx, "not-a-uuid"); !errors.Is(err, media.ErrInvalidID) {
		t.Fatalf("RequestProcessing: got %v, want ErrInvalidID", err)
	}
}

func TestThumbnailURLs(t *testing.T) {
	svc := media.NewService(newFakeRepo(), fakeStore{}, time.Minute)
	ctx := context.Background()

	ready := media.Media{ID: testID, Kind: media.KindImage, Status: media.StatusReady}
	urls, err := svc.ThumbnailURLs(ctx, ready)
	if err != nil || len(urls) != len(media.ThumbnailVariants) {
		t.Fatalf("ready image: urls=%v err=%v", urls, err)
	}
	if got, want := urls["small"], "https://store.example/get/thumbnails/"+testID+"/small.webp"; got != want {
		t.Fatalf("small url = %q, want %q", got, want)
	}

	video := media.Media{ID: testID, Kind: media.KindVideo, Status: media.StatusReady}
	if urls, err := svc.ThumbnailURLs(ctx, video); err != nil || len(urls) != len(media.ThumbnailVariants) {
		t.Errorf("ready video should have poster thumbnails: urls=%v err=%v", urls, err)
	}

	queued := media.Media{ID: testID, Kind: media.KindImage, Status: media.StatusQueued}
	if urls, err := svc.ThumbnailURLs(ctx, queued); err != nil || urls != nil {
		t.Errorf("queued image: urls=%v err=%v, want none", urls, err)
	}
}

func TestVideoURL(t *testing.T) {
	svc := media.NewService(newFakeRepo(), fakeStore{}, time.Minute)
	ctx := context.Background()

	ready := media.Media{ID: testID, Kind: media.KindVideo, Status: media.StatusReady}
	u, err := svc.VideoURL(ctx, ready)
	if want := "https://store.example/get/videos/" + testID + "/web.mp4"; err != nil || u != want {
		t.Fatalf("got %q, %v; want %q", u, err, want)
	}

	for name, m := range map[string]media.Media{
		"video not ready": {ID: testID, Kind: media.KindVideo, Status: media.StatusProcessing},
		"image":           {ID: testID, Kind: media.KindImage, Status: media.StatusReady},
	} {
		if u, err := svc.VideoURL(ctx, m); err != nil || u != "" {
			t.Errorf("%s: got %q, %v; want none", name, u, err)
		}
	}
}
