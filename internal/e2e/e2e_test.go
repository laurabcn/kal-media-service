//go:build integration

package e2e_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/image/webp"

	"kal/internal/httpapi"
	"kal/internal/media"
	"kal/internal/postgres"
	"kal/internal/processing"
	"kal/internal/storage"
	"kal/internal/testutil"
	"kal/internal/webhook"
	"kal/internal/worker"
)

const (
	apiKey        = "test-api-key"
	webhookSecret = "test-webhook-secret" //nolint:gosec // a fixed secret for tests only
)

// hooks records the webhooks the worker sends and checks their signatures.
type hooks struct {
	mu       sync.Mutex
	received []map[string]string
	badSigs  int
}

func (h *hooks) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	h.mu.Lock()
	defer h.mu.Unlock()
	if r.Header.Get(webhook.SignatureHeader) != want {
		h.badSigs++
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var p map[string]string
	_ = json.Unmarshal(body, &p)
	h.received = append(h.received, p)
}

func (h *hooks) forID(id string) []map[string]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []map[string]string
	for _, p := range h.received {
		if p["id"] == id {
			out = append(out, p)
		}
	}
	return out
}

type harness struct {
	api   *httptest.Server
	repo  *postgres.Repository
	store *storage.S3
	hooks *hooks
}

func requireTools(t *testing.T) {
	t.Helper()
	for _, bin := range []string{"vipsthumbnail", "ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(bin); err != nil {
			if os.Getenv("CI") != "" {
				t.Fatalf("%s is missing: integration tests must not be skipped in CI", bin)
			}
			t.Skipf("%s not installed", bin)
		}
	}
}

// start runs the real API and a real worker against a fresh database and the real store.
func start(t *testing.T) *harness {
	t.Helper()
	return startWith(t, func(s *storage.S3) processing.Store { return s })
}

// startWith lets a test put something between the image processor and the store.
func startWith(t *testing.T, imageStore func(*storage.S3) processing.Store) *harness {
	t.Helper()
	requireTools(t)

	pool := testutil.NewDB(t)
	store := testutil.NewStore(t)
	repo := postgres.NewRepository(pool)
	log := slog.New(slog.DiscardHandler)

	rec := &hooks{}
	hookSrv := httptest.NewServer(rec)
	t.Cleanup(hookSrv.Close)

	api := httptest.NewServer((&httpapi.Server{
		Media:  media.NewService(repo, store, 15*time.Minute),
		APIKey: apiKey,
		Log:    log,
	}).Routes())
	t.Cleanup(api.Close)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&worker.Runner{
			Repo: repo,
			Processor: processing.ByKind{
				media.KindImage: processing.Images{Store: imageStore(store)},
				media.KindVideo: processing.Videos{Store: store},
			},
			Notifier:    webhook.New(hookSrv.URL, webhookSecret),
			Cleaner:     store,
			Log:         log,
			MaxAttempts: 3,
			PollEvery:   50 * time.Millisecond,
			JobTimeout:  2 * time.Minute,
		}).Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	return &harness{api: api, repo: repo, store: store, hooks: rec}
}

// call sends a request to the API; key "" omits authentication.
func (h *harness) call(t *testing.T, method, path, key string, body any) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, h.api.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (h *harness) do(t *testing.T, method, path string, body any) (int, map[string]any) {
	t.Helper()
	return h.call(t, method, path, apiKey, body)
}

func (h *harness) register(t *testing.T, id, contentType string) string {
	t.Helper()
	status, res := h.do(t, http.MethodPost, "/media", map[string]string{"id": id, "content_type": contentType})
	if status != http.StatusOK || res["status"] != "awaiting_upload" {
		t.Fatalf("register: %d %v", status, res)
	}
	url, _ := res["upload_url"].(string)
	if url == "" {
		t.Fatalf("register returned no upload_url: %v", res)
	}
	return url
}

func upload(t *testing.T, url, contentType string, data []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPut, url, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload answered %d", resp.StatusCode)
	}
}

// waitFor polls the status endpoint until the media reaches want.
func (h *harness) waitFor(t *testing.T, id, want string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	var last map[string]any
	for time.Now().Before(deadline) {
		_, last = h.do(t, http.MethodGet, "/media/"+id, nil)
		if last["status"] == want {
			return last
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("media %s never reached %q; last seen: %v", id, want, last)
	return nil
}

func fetch(t *testing.T, url string) []byte {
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
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s answered %d", url, resp.StatusCode)
	}
	b, _ := io.ReadAll(resp.Body)
	return b
}

func urlsOf(t *testing.T, res map[string]any, field string) map[string]string {
	t.Helper()
	raw, _ := res[field].(map[string]any)
	out := map[string]string{}
	for k, v := range raw {
		out[k], _ = v.(string)
	}
	return out
}

func webpSize(t *testing.T, data []byte) (int, int) {
	t.Helper()
	cfg, err := webp.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("not a valid WebP: %v", err)
	}
	return cfg.Width, cfg.Height
}

func gradient(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 120, A: 255})
		}
	}
	return img
}

func jpegBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, gradient(w, h), nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, gradient(w, h)); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// exists asks the real store whether an object is there.
func (h *harness) exists(t *testing.T, key string) bool {
	t.Helper()
	ok, err := h.store.Exists(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// register + upload + ask for processing, for tests that only care about what happens next.
func (h *harness) submitPhoto(t *testing.T, id string) {
	t.Helper()
	url := h.register(t, id, "image/jpeg")
	upload(t, url, "image/jpeg", jpegBytes(t, 1200, 800))
	if status, _ := h.do(t, http.MethodPost, "/media/"+id+"/process", nil); status != http.StatusAccepted {
		t.Fatalf("process answered %d", status)
	}
}

func statusOf(t *testing.T, url string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// eventually waits for a condition that depends on an asynchronous webhook.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestPhotoFromUploadToThumbnails(t *testing.T) {
	h := start(t)
	id := testutil.NewID()

	uploadURL := h.register(t, id, "image/jpeg")

	// Registering again is harmless and gives the same answer.
	if status, res := h.do(t, http.MethodPost, "/media", map[string]string{"id": id, "content_type": "image/jpeg"}); status != http.StatusOK || res["id"] != id || res["status"] != "awaiting_upload" {
		t.Fatalf("second register: %d %v", status, res)
	}

	// Asking to process before the file is there is refused, not queued.
	if status, _ := h.do(t, http.MethodPost, "/media/"+id+"/process", nil); status != http.StatusConflict {
		t.Fatalf("process before upload answered %d, want 409", status)
	}

	upload(t, uploadURL, "image/jpeg", jpegBytes(t, 1600, 900))

	status, res := h.do(t, http.MethodPost, "/media/"+id+"/process", nil)
	if status != http.StatusAccepted || res["status"] != "queued" {
		t.Fatalf("process: %d %v", status, res)
	}

	ready := h.waitFor(t, id, "ready")
	thumbs := urlsOf(t, ready, "thumbnails")
	if len(thumbs) != 2 {
		t.Fatalf("thumbnails = %v, want small and large", thumbs)
	}
	if w, hgt := webpSize(t, fetch(t, thumbs["small"])); w != 320 || hgt != 180 {
		t.Errorf("small = %dx%d, want 320x180", w, hgt)
	}
	if w, hgt := webpSize(t, fetch(t, thumbs["large"])); w != 1280 || hgt != 720 {
		t.Errorf("large = %dx%d, want 1280x720", w, hgt)
	}

	// The worker told us, exactly once, with a signature we could verify.
	eventually(t, "the webhook", func() bool { return len(h.hooks.forID(id)) > 0 })
	got := h.hooks.forID(id)
	if len(got) != 1 || got[0]["status"] != "ready" || got[0]["kind"] != "image" {
		t.Fatalf("webhooks = %v, want one 'ready' image", got)
	}
	if h.hooks.badSigs != 0 {
		t.Errorf("%d webhooks had an invalid signature", h.hooks.badSigs)
	}

	// Asking again, as a cron would, changes nothing.
	if status, res := h.do(t, http.MethodPost, "/media/"+id+"/process", nil); status != http.StatusAccepted || res["status"] != "ready" {
		t.Fatalf("process on a ready item: %d %v", status, res)
	}
	time.Sleep(300 * time.Millisecond)
	if n := len(h.hooks.forID(id)); n != 1 {
		t.Errorf("%d webhooks after a repeated request, want still 1", n)
	}
}

func TestShortVideoFromUploadToWebRendition(t *testing.T) {
	h := start(t)
	id := testutil.NewID()

	clip := filepath.Join(t.TempDir(), "clip.mp4")
	if out, err := exec.Command("ffmpeg", "-nostdin", "-loglevel", "error", "-f", "lavfi", //nolint:gosec // test helper
		"-i", "testsrc=duration=2:size=1280x720:rate=30", "-f", "lavfi", "-i", "sine=duration=2",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-y", clip).CombinedOutput(); err != nil {
		t.Fatalf("make clip: %v\n%s", err, out)
	}
	data, err := os.ReadFile(clip) //nolint:gosec // our own temp file
	if err != nil {
		t.Fatal(err)
	}

	url := h.register(t, id, "video/mp4")
	upload(t, url, "video/mp4", data)
	if status, _ := h.do(t, http.MethodPost, "/media/"+id+"/process", nil); status != http.StatusAccepted {
		t.Fatalf("process answered %d", status)
	}

	ready := h.waitFor(t, id, "ready")
	web, _ := ready["video"].(string)
	if web == "" {
		t.Fatalf("ready video has no `video` URL: %v", ready)
	}

	rendition := fetch(t, web)
	if len(rendition) < 12 || string(rendition[4:8]) != "ftyp" {
		t.Fatal("the rendition is not an MP4 file")
	}
	path := filepath.Join(t.TempDir(), "web.mp4")
	if err := os.WriteFile(path, rendition, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", //nolint:gosec // test helper
		"-show_entries", "stream=codec_name,width,height", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got != "h264,854,480" {
		t.Errorf("rendition is %q, want h264,854,480", got)
	}

	thumbs := urlsOf(t, ready, "thumbnails")
	if w, hgt := webpSize(t, fetch(t, thumbs["small"])); w != 320 || hgt != 180 {
		t.Errorf("poster small = %dx%d, want 320x180", w, hgt)
	}

	eventually(t, "the webhook", func() bool { return len(h.hooks.forID(id)) > 0 })
	if got := h.hooks.forID(id)[0]; got["status"] != "ready" || got["kind"] != "video" {
		t.Errorf("webhook = %v, want a ready video", got)
	}
}

// This is the cron scenario: a bad upload fails once, without wasting retries,
// and the same item can be fixed and processed again later.
func TestBrokenUploadFailsOnceAndCanBeRetried(t *testing.T) {
	h := start(t)
	ctx := context.Background()
	id := testutil.NewID()

	url := h.register(t, id, "image/png")
	upload(t, url, "image/png", []byte("this is not a png"))
	h.do(t, http.MethodPost, "/media/"+id+"/process", nil)

	failed := h.waitFor(t, id, "failed")
	if msg, _ := failed["error"].(string); !strings.Contains(msg, "cannot be processed") {
		t.Errorf("error = %q, want it to say the file cannot be processed", msg)
	}
	if strings.Contains(fmt.Sprint(failed["error"]), os.TempDir()) {
		t.Errorf("error leaks a server path: %v", failed["error"])
	}
	m, err := h.repo.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if m.Attempts != 1 {
		t.Errorf("a corrupt file used %d attempts, want 1 (retrying cannot help)", m.Attempts)
	}
	if !h.exists(t, m.ObjectKey) {
		t.Error("the original of a failed item was deleted, but a retry needs it")
	}
	eventually(t, "the failure webhook", func() bool { return len(h.hooks.forID(id)) > 0 })
	if got := h.hooks.forID(id)[0]; got["status"] != "failed" || got["error"] == "" {
		t.Errorf("webhook = %v, want a failure with its reason", got)
	}

	// The user uploads a proper file to the same URL, and the cron asks again.
	upload(t, url, "image/png", pngBytes(t, 800, 600))
	status, res := h.do(t, http.MethodPost, "/media/"+id+"/process", nil)
	if status != http.StatusAccepted || res["status"] != "queued" {
		t.Fatalf("retry: %d %v", status, res)
	}
	ready := h.waitFor(t, id, "ready")
	if ready["error"] != nil {
		t.Errorf("a ready item still shows an error: %v", ready["error"])
	}
	eventually(t, "the second webhook", func() bool { return len(h.hooks.forID(id)) == 2 })
}

func TestRequestsAreChecked(t *testing.T) {
	h := start(t)
	id := testutil.NewID()

	tests := []struct {
		name   string
		method string
		path   string
		key    string
		body   any
		want   int
	}{
		{"no API key", http.MethodGet, "/media/" + id, "", nil, http.StatusUnauthorized},
		{"wrong API key", http.MethodGet, "/media/" + id, "nope", nil, http.StatusUnauthorized},
		{"unknown id", http.MethodGet, "/media/" + id, apiKey, nil, http.StatusNotFound},
		{"id is not a UUID", http.MethodGet, "/media/not-a-uuid", apiKey, nil, http.StatusBadRequest},
		{"process: id is not a UUID", http.MethodPost, "/media/not-a-uuid/process", apiKey, nil, http.StatusBadRequest},
		{"process: unknown id", http.MethodPost, "/media/" + id + "/process", apiKey, nil, http.StatusNotFound},
		{"register: unsupported type", http.MethodPost, "/media", apiKey, map[string]string{"id": id, "content_type": "application/pdf"}, http.StatusUnprocessableEntity},
		{"register: id is not a UUID", http.MethodPost, "/media", apiKey, map[string]string{"id": "x", "content_type": "image/png"}, http.StatusBadRequest},
		{"delete: no API key", http.MethodDelete, "/media/" + id, "", nil, http.StatusUnauthorized},
		{"delete: id is not a UUID", http.MethodDelete, "/media/not-a-uuid", apiKey, nil, http.StatusBadRequest},
		{"health needs no key", http.MethodGet, "/healthz", "", nil, http.StatusOK},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if status, res := h.call(t, tc.method, tc.path, tc.key, tc.body); status != tc.want {
				t.Fatalf("got %d (%v), want %d", status, res, tc.want)
			}
		})
	}
}

func TestOnlyTheRenditionsAreKeptOnceReady(t *testing.T) {
	h := start(t)
	id := testutil.NewID()
	h.submitPhoto(t, id)
	h.waitFor(t, id, "ready")

	original := "originals/" + id
	eventually(t, "the original to be deleted", func() bool { return !h.exists(t, original) })
	for _, v := range media.ThumbnailVariants {
		if !h.exists(t, media.ThumbnailKey(id, v)) {
			t.Errorf("the %s thumbnail is missing", v.Name)
		}
	}
}

func TestDeleteRemovesEverythingAndIsRepeatable(t *testing.T) {
	h := start(t)
	id := testutil.NewID()
	h.submitPhoto(t, id)
	ready := h.waitFor(t, id, "ready")
	smallURL := urlsOf(t, ready, "thumbnails")["small"]
	if statusOf(t, smallURL) != http.StatusOK {
		t.Fatal("the thumbnail should be reachable before the delete")
	}

	// Python does this for each photo when a kal is removed, and may repeat it.
	for i := range 2 {
		if status, _ := h.do(t, http.MethodDelete, "/media/"+id, nil); status != http.StatusNoContent {
			t.Fatalf("delete #%d answered %d, want 204", i+1, status)
		}
	}
	if status, _ := h.do(t, http.MethodGet, "/media/"+id, nil); status != http.StatusNotFound {
		t.Errorf("GET after delete answered %d, want 404", status)
	}
	if status, _ := h.do(t, http.MethodPost, "/media/"+id+"/process", nil); status != http.StatusNotFound {
		t.Errorf("process after delete answered %d, want 404", status)
	}
	for _, key := range media.ObjectKeys(media.Media{ID: id, Kind: media.KindImage, ObjectKey: "originals/" + id}) {
		if h.exists(t, key) {
			t.Errorf("%s is still in the store", key)
		}
	}
	if statusOf(t, smallURL) == http.StatusOK {
		t.Error("a thumbnail URL issued earlier still works after the delete")
	}

	// Deleting something that never existed is also fine.
	if status, _ := h.do(t, http.MethodDelete, "/media/"+testutil.NewID(), nil); status != http.StatusNoContent {
		t.Errorf("deleting an unknown id answered %d, want 204", status)
	}

	// The ID can be used again afterwards.
	h.register(t, id, "image/jpeg")
}

// gatedStore stops the first upload until released, so a test can delete the
// media at the moment the worker has read the original but not written anything.
type gatedStore struct {
	processing.Store
	reached chan struct{}
	release chan struct{}
	once    sync.Once
	uploads atomic.Int32
}

func (g *gatedStore) Upload(ctx context.Context, key, contentType string, body io.ReadSeeker) error {
	g.once.Do(func() {
		close(g.reached)
		<-g.release
	})
	err := g.Store.Upload(ctx, key, contentType, body)
	g.uploads.Add(1)
	return err
}

// The dangerous race: the worker writes its thumbnails after the delete has
// already swept the store. Nobody would ever remove them without the worker's
// own cleanup.
func TestDeleteWhileTheWorkerIsProcessingLeavesNothingBehind(t *testing.T) {
	gate := &gatedStore{reached: make(chan struct{}), release: make(chan struct{})}
	h := startWith(t, func(s *storage.S3) processing.Store {
		gate.Store = s
		return gate
	})
	id := testutil.NewID()
	h.submitPhoto(t, id)

	select {
	case <-gate.reached:
	case <-time.After(20 * time.Second):
		t.Fatal("the worker never got to uploading")
	}
	if status, _ := h.do(t, http.MethodDelete, "/media/"+id, nil); status != http.StatusNoContent {
		t.Fatalf("delete answered %d", status)
	}

	close(gate.release) // now the worker writes its thumbnails into a store we already swept
	eventually(t, "the worker to write both thumbnails", func() bool { return int(gate.uploads.Load()) == len(media.ThumbnailVariants) })

	keys := media.ObjectKeys(media.Media{ID: id, Kind: media.KindImage, ObjectKey: "originals/" + id})
	eventually(t, "the leftovers to be cleaned up", func() bool {
		for _, k := range keys {
			if h.exists(t, k) {
				return false
			}
		}
		return true
	})
	if _, err := h.repo.Get(context.Background(), id); err == nil {
		t.Error("the record is still in the database")
	}
	time.Sleep(300 * time.Millisecond)
	if got := h.hooks.forID(id); len(got) != 0 {
		t.Errorf("a deleted media produced webhooks: %v", got)
	}
}
