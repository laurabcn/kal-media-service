package processing_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"

	"golang.org/x/image/webp"

	"kal/internal/media"
	"kal/internal/processing"
)

const testID = "0b6b5f6e-3a55-4b43-9d3c-2f8f1f0f6a11"

type memStore struct{ objects map[string][]byte }

func (s *memStore) Download(_ context.Context, key string, dst io.Writer) error {
	_, err := dst.Write(s.objects[key])
	return err
}

func (s *memStore) Upload(_ context.Context, key, _ string, body io.ReadSeeker) error {
	b, err := io.ReadAll(body)
	s.objects[key] = b
	return err
}

func requireVips(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("vipsthumbnail"); err != nil {
		t.Skip("vipsthumbnail not installed (apk add vips-tools / apt install libvips-tools)")
	}
}

func jpegBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func newMedia() media.Media {
	return media.Media{ID: testID, Kind: media.KindImage, ObjectKey: "originals/" + testID}
}

func dims(t *testing.T, data []byte) (int, int) {
	t.Helper()
	cfg, err := webp.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("not a valid WebP: %v", err)
	}
	return cfg.Width, cfg.Height
}

func TestImagesCreatesThumbnails(t *testing.T) {
	requireVips(t)

	tests := []struct {
		name          string
		w, h          int
		wantSmall     [2]int
		wantLarge     [2]int
		wantUntouched bool
	}{
		{name: "large landscape is shrunk to fit", w: 2000, h: 1000, wantSmall: [2]int{320, 160}, wantLarge: [2]int{1280, 640}},
		{name: "portrait is bounded by its height", w: 1000, h: 2000, wantSmall: [2]int{160, 320}, wantLarge: [2]int{640, 1280}},
		{name: "small image is never enlarged", w: 200, h: 100, wantSmall: [2]int{200, 100}, wantLarge: [2]int{200, 100}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := newMedia()
			store := &memStore{objects: map[string][]byte{m.ObjectKey: jpegBytes(t, tc.w, tc.h)}}

			if err := (processing.Images{Store: store}).Process(context.Background(), m); err != nil {
				t.Fatal(err)
			}

			for i, v := range media.ThumbnailVariants {
				data, ok := store.objects[media.ThumbnailKey(m.ID, v)]
				if !ok {
					t.Fatalf("missing %s thumbnail", v.Name)
				}
				w, h := dims(t, data)
				want := [][2]int{tc.wantSmall, tc.wantLarge}[i]
				if w != want[0] || h != want[1] {
					t.Errorf("%s = %dx%d, want %dx%d", v.Name, w, h, want[0], want[1])
				}
			}
		})
	}
}

func TestImagesRejectsFilesThatAreNotImages(t *testing.T) {
	requireVips(t)
	m := newMedia()
	store := &memStore{objects: map[string][]byte{m.ObjectKey: []byte("definitely not an image")}}

	err := (processing.Images{Store: store}).Process(context.Background(), m)
	if !errors.Is(err, media.ErrUnprocessable) {
		t.Fatalf("got %v, want ErrUnprocessable", err)
	}
	if strings.Contains(err.Error(), os.TempDir()) {
		t.Errorf("error leaks a server path: %v", err)
	}
	if len(store.objects) != 1 {
		t.Errorf("nothing should have been uploaded, store has %d objects", len(store.objects))
	}
}

func TestImagesRejectsOversizedOriginals(t *testing.T) {
	m := newMedia()
	store := &memStore{objects: map[string][]byte{m.ObjectKey: make([]byte, 1000)}}

	err := (processing.Images{Store: store, MaxBytes: 999}).Process(context.Background(), m)
	if !errors.Is(err, media.ErrUnprocessable) {
		t.Fatalf("got %v, want ErrUnprocessable", err)
	}
}

func TestByKindSkipsKindsWithoutProcessor(t *testing.T) {
	p := processing.ByKind{}
	if err := p.Process(context.Background(), media.Media{Kind: media.KindVideo}); err != nil {
		t.Fatalf("got %v, want nil", err)
	}
}
