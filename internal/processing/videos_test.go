package processing_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"kal/internal/media"
	"kal/internal/processing"
)

func requireFFmpeg(t *testing.T) {
	t.Helper()
	for _, bin := range []string{"ffmpeg", "ffprobe", "vipsthumbnail"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not installed (apk add ffmpeg vips-tools / apt install ffmpeg libvips-tools)", bin)
		}
	}
}

type videoSpec struct {
	size    string // WxH
	rate    int
	seconds int
	audio   bool
	codec   string // input codec; libx264 if empty (it cannot encode odd sizes)
	rotate  int    // display rotation in degrees, as phones record portrait clips
}

// makeVideo renders a test clip with ffmpeg. It carries a location tag so we
// can check that the output does not.
func makeVideo(t *testing.T, s videoSpec) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "in.mp4")
	args := []string{
		"-nostdin", "-loglevel", "error", "-f", "lavfi",
		"-i", fmt.Sprintf("testsrc=duration=%d:size=%s:rate=%d", s.seconds, s.size, s.rate),
	}
	if s.audio {
		args = append(args, "-f", "lavfi", "-i", fmt.Sprintf("sine=duration=%d", s.seconds), "-c:a", "aac")
	}
	codec := s.codec
	if codec == "" {
		codec = "libx264"
	}
	args = append(args, "-c:v", codec, "-pix_fmt", "yuv420p", "-metadata", "location=+41.38+002.17/", "-y", out)
	if b, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil { //nolint:gosec // test helper
		t.Fatalf("make video: %v\n%s", err, b)
	}
	if s.rotate != 0 {
		// Phones store landscape pixels plus a rotation flag; reproduce that.
		rotated := filepath.Join(filepath.Dir(out), "rotated.mp4")
		cmd := exec.Command("ffmpeg", "-nostdin", "-loglevel", "error", //nolint:gosec // test helper
			"-display_rotation", strconv.Itoa(s.rotate), "-i", out, "-c", "copy", "-y", rotated)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("rotate video: %v\n%s", err, b)
		}
		out = rotated
	}
	data, err := os.ReadFile(out) //nolint:gosec // our own temp file
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type streamInfo struct {
	Codec  string
	Width  int
	Height int
	FPS    float64
}

type fileInfo struct {
	Video, Audio *streamInfo
	Duration     float64
	Tags         map[string]string
}

// inspect runs ffprobe on data.
func inspect(t *testing.T, data []byte) fileInfo {
	t.Helper()
	path := filepath.Join(t.TempDir(), "x.mp4")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("ffprobe", "-v", "error", "-of", "json", //nolint:gosec // test helper
		"-show_entries", "stream=codec_type,codec_name,width,height,r_frame_rate:format=duration:format_tags",
		path).Output()
	if err != nil {
		t.Fatalf("ffprobe: %v", err)
	}
	var raw struct {
		Streams []struct {
			Type, Codec string
			Width       int
			Height      int
			Rate        string
		}
		Format struct {
			Duration string
			Tags     map[string]string
		}
	}
	// ffprobe's keys do not match our field names, so decode by hand.
	var generic map[string]json.RawMessage
	if err := json.Unmarshal(out, &generic); err != nil {
		t.Fatal(err)
	}
	var streams []map[string]any
	_ = json.Unmarshal(generic["streams"], &streams)
	_ = json.Unmarshal(generic["format"], &raw.Format)

	info := fileInfo{Tags: raw.Format.Tags}
	info.Duration, _ = strconv.ParseFloat(raw.Format.Duration, 64)
	for _, s := range streams {
		si := &streamInfo{Codec: fmt.Sprint(s["codec_name"])}
		si.Width = int(asFloat(s["width"]))
		si.Height = int(asFloat(s["height"]))
		if num, den, ok := strings.Cut(fmt.Sprint(s["r_frame_rate"]), "/"); ok {
			n, _ := strconv.ParseFloat(num, 64)
			d, _ := strconv.ParseFloat(den, 64)
			if d != 0 {
				si.FPS = n / d
			}
		}
		switch s["codec_type"] {
		case "video":
			info.Video = si
		case "audio":
			info.Audio = si
		}
	}
	return info
}

func asFloat(v any) float64 {
	f, _ := v.(float64)
	return f
}

func newVideoMedia() media.Media {
	return media.Media{ID: testID, Kind: media.KindVideo, ObjectKey: "originals/" + testID}
}

func processVideo(t *testing.T, data []byte, p processing.Videos) (*memStore, error) {
	t.Helper()
	m := newVideoMedia()
	store := &memStore{objects: map[string][]byte{m.ObjectKey: data}}
	p.Store = store
	return store, p.Process(context.Background(), m)
}

func TestVideosProduceWebRenditionAndPoster(t *testing.T) {
	requireFFmpeg(t)

	tests := []struct {
		name         string
		spec         videoSpec
		wantW, wantH int
	}{
		{"landscape is capped at 854 wide", videoSpec{"1280x720", 60, 3, true, "", 0}, 854, 480},
		{"portrait is capped at 854 tall", videoSpec{"720x1280", 30, 2, true, "", 0}, 480, 854},
		{"phone video (landscape pixels + 90 degree flag) comes out upright", videoSpec{"1280x720", 30, 2, true, "", 90}, 480, 854},
		{"small odd-sized video is not enlarged and stays even", videoSpec{"321x241", 30, 2, false, "mpeg4", 0}, 320, 240},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := makeVideo(t, tc.spec)
			store, err := processVideo(t, in, processing.Videos{})
			if err != nil {
				t.Fatal(err)
			}

			data, ok := store.objects[media.VideoKey(testID)]
			if !ok {
				t.Fatal("missing web rendition")
			}
			got := inspect(t, data)
			if got.Video == nil || got.Video.Codec != "h264" {
				t.Fatalf("video stream = %+v, want h264", got.Video)
			}
			if got.Video.Width != tc.wantW || got.Video.Height != tc.wantH {
				t.Errorf("size = %dx%d, want %dx%d", got.Video.Width, got.Video.Height, tc.wantW, tc.wantH)
			}
			if got.Video.FPS > 30.01 {
				t.Errorf("fps = %v, want at most 30", got.Video.FPS)
			}
			if tc.spec.audio && (got.Audio == nil || got.Audio.Codec != "aac") {
				t.Errorf("audio stream = %+v, want aac", got.Audio)
			}
			if got.Duration < float64(tc.spec.seconds)-0.5 || got.Duration > float64(tc.spec.seconds)+0.5 {
				t.Errorf("duration = %v, want about %d", got.Duration, tc.spec.seconds)
			}
			for k := range got.Tags {
				if strings.EqualFold(k, "location") || strings.HasPrefix(strings.ToLower(k), "com.apple") {
					t.Errorf("output still carries metadata %q", k)
				}
			}
			if len(data) >= len(in) && tc.spec.size == "1280x720" {
				t.Errorf("rendition (%d bytes) is not smaller than the original (%d bytes)", len(data), len(in))
			}

			for _, v := range media.ThumbnailVariants {
				thumb, ok := store.objects[media.ThumbnailKey(testID, v)]
				if !ok {
					t.Fatalf("missing %s poster thumbnail", v.Name)
				}
				w, h := dims(t, thumb)
				if max(w, h) > v.MaxSide {
					t.Errorf("%s thumbnail is %dx%d, bigger than %d", v.Name, w, h, v.MaxSide)
				}
			}
		})
	}
}

// hlsPointingAtLocalVideo builds a valid HLS playlist whose only segment is a
// real video elsewhere on the machine. Played as-is, ffmpeg would read that
// file, which is how crafted uploads reach other files on the server. Two
// independent layers stop it: ffmpeg will not sniff HLS from a file without a
// .m3u8 extension (ours is just "original"), and our format whitelist excludes
// HLS. This test checks the end result, not each layer on its own.
func hlsPointingAtLocalVideo(t *testing.T) []byte {
	t.Helper()
	segment := filepath.Join(t.TempDir(), "secret.ts")
	cmd := exec.Command("ffmpeg", "-nostdin", "-loglevel", "error", "-f", "lavfi", "-i", //nolint:gosec // test helper
		"testsrc=duration=1:size=64x64:rate=5", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-f", "mpegts", "-y", segment)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("make segment: %v\n%s", err, b)
	}
	return []byte("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:1\n#EXTINF:1,\nfile://" + segment + "\n#EXT-X-ENDLIST\n")
}

func TestVideosRejectBadInput(t *testing.T) {
	requireFFmpeg(t)

	longClip := makeVideo(t, videoSpec{"128x128", 5, 3, false, "", 0})
	audioOnly := func() []byte {
		out := filepath.Join(t.TempDir(), "a.mp4")
		cmd := exec.Command("ffmpeg", "-nostdin", "-loglevel", "error", "-f", "lavfi", "-i", "sine=duration=2", //nolint:gosec // test helper
			"-c:a", "aac", "-y", out)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("make audio: %v\n%s", err, b)
		}
		data, _ := os.ReadFile(out) //nolint:gosec // our own temp file
		return data
	}()

	tests := []struct {
		name string
		data []byte
		p    processing.Videos
		want string // substring expected in the error
	}{
		{"not a video", []byte("definitely not a video"), processing.Videos{}, ""},
		{"audio only", audioOnly, processing.Videos{}, "no video stream"},
		{"too long", longClip, processing.Videos{MaxDuration: time.Second}, "limit is 1 s"},
		{"too large", longClip, processing.Videos{MaxBytes: 100}, "larger than"},
		{"HLS playlist pointing at another local file", hlsPointingAtLocalVideo(t), processing.Videos{}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store, err := processVideo(t, tc.data, tc.p)
			if !errors.Is(err, media.ErrUnprocessable) {
				t.Fatalf("got %v, want ErrUnprocessable", err)
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not mention %q", err, tc.want)
			}
			if strings.Contains(err.Error(), os.TempDir()) {
				t.Errorf("error leaks a server path: %v", err)
			}
			if len(store.objects) != 1 {
				t.Errorf("nothing should be uploaded, store has %d objects", len(store.objects))
			}
		})
	}
}

func TestVideosCutClipsOfUnknownDuration(t *testing.T) {
	requireFFmpeg(t)

	// A fragmented MP4 piped from ffmpeg has no duration in its header, like
	// the WebM a browser records. Such clips are cut at the limit.
	out := filepath.Join(t.TempDir(), "stream.mkv")
	cmd := exec.Command("ffmpeg", "-nostdin", "-loglevel", "error", "-f", "lavfi", "-i", //nolint:gosec // test helper
		"testsrc=duration=4:size=128x128:rate=10", "-c:v", "libx264", "-pix_fmt", "yuv420p",
		"-f", "matroska", "-live", "1", "-y", out)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Skipf("cannot make a duration-less clip here: %v %s", err, stderr.String())
	}
	data, _ := os.ReadFile(out) //nolint:gosec // our own temp file

	store, err := processVideo(t, data, processing.Videos{MaxDuration: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	got := inspect(t, store.objects[media.VideoKey(testID)])
	if got.Duration > 2.6 {
		t.Errorf("duration = %v, want it cut near 2 s", got.Duration)
	}
}
