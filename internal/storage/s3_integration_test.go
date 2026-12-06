//go:build integration

package storage_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"kal/internal/testutil"
)

func put(t *testing.T, url, contentType string, body []byte) int {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPut, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func get(t *testing.T, url string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func TestUploadDownloadAndExists(t *testing.T) {
	store := testutil.NewStore(t)
	ctx := context.Background()
	key := "it/" + testutil.NewID()
	data := []byte("some bytes that are not an image")

	ok, err := store.Exists(ctx, key)
	if err != nil || ok {
		t.Fatalf("Exists before upload: %v, %v; want false", ok, err)
	}

	if err := store.Upload(ctx, key, "application/octet-stream", bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.Exists(ctx, key); err != nil || !ok {
		t.Fatalf("Exists after upload: %v, %v; want true", ok, err)
	}

	var got bytes.Buffer
	if err := store.Download(ctx, key, &got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Bytes(), data) {
		t.Fatalf("downloaded %q, want %q", got.Bytes(), data)
	}

	if err := store.Download(ctx, "it/"+testutil.NewID(), io.Discard); err == nil {
		t.Fatal("downloading a missing object should fail")
	}
}

func TestPresignedUploadAndDownload(t *testing.T) {
	store := testutil.NewStore(t)
	ctx := context.Background()
	key := "it/" + testutil.NewID()
	data := []byte("pretend this is a jpeg")

	url, err := store.PresignUpload(ctx, key, "image/jpeg", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if status := put(t, url, "image/jpeg", data); status != http.StatusOK {
		t.Fatalf("PUT to the presigned URL answered %d, want 200", status)
	}
	if ok, err := store.Exists(ctx, key); err != nil || !ok {
		t.Fatalf("the uploaded object is not visible to the service: %v, %v", ok, err)
	}

	dl, err := store.PresignDownload(ctx, key, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	status, body := get(t, dl)
	if status != http.StatusOK || !bytes.Equal(body, data) {
		t.Fatalf("GET of the presigned URL: %d %q, want 200 %q", status, body, data)
	}
}

func TestPresignedURLsExpire(t *testing.T) {
	store := testutil.NewStore(t)
	ctx := context.Background()
	key := "it/" + testutil.NewID()
	if err := store.Upload(ctx, key, "text/plain", bytes.NewReader([]byte("x"))); err != nil {
		t.Fatal(err)
	}

	dl, err := store.PresignDownload(ctx, key, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := get(t, dl); status != http.StatusOK {
		t.Fatalf("a fresh URL answered %d, want 200", status)
	}

	time.Sleep(2500 * time.Millisecond)
	if status, _ := get(t, dl); status == http.StatusOK {
		t.Fatal("the URL still works after it should have expired")
	}
}

func TestPresignedUploadIsBoundToItsContentType(t *testing.T) {
	store := testutil.NewStore(t)
	key := "it/" + testutil.NewID()

	url, err := store.PresignUpload(context.Background(), key, "image/jpeg", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if status := put(t, url, "application/x-msdownload", []byte("MZ...")); status == http.StatusOK {
		t.Fatal("the store accepted a different content type than the one that was signed")
	}
}

func TestDeleteRemovesObjectsAndIgnoresMissingOnes(t *testing.T) {
	store := testutil.NewStore(t)
	ctx := context.Background()
	prefix := "it/" + testutil.NewID() + "/"
	keys := []string{prefix + "a", prefix + "b", prefix + "c"}
	for _, k := range keys {
		if err := store.Upload(ctx, k, "text/plain", bytes.NewReader([]byte("x"))); err != nil {
			t.Fatal(err)
		}
	}

	// Mixing real and missing keys must succeed: cleanup does not know how far processing got.
	if err := store.Delete(ctx, append(keys[:2:2], prefix+"never-existed")...); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	for i, k := range keys {
		ok, err := store.Exists(ctx, k)
		if err != nil {
			t.Fatal(err)
		}
		if want := i == 2; ok != want { // only the third was left alone
			t.Errorf("Exists(%s) = %v, want %v", k, ok, want)
		}
	}

	if err := store.Delete(ctx); err != nil {
		t.Fatalf("Delete with no keys: %v", err)
	}
	if err := store.Delete(ctx, keys[0]); err != nil {
		t.Fatalf("deleting the same key twice: %v", err)
	}
}
