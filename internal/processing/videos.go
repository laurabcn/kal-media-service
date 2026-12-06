package processing

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"kal/internal/media"
)

const (
	defaultMaxVideoBytes = 100 << 20
	defaultMaxDuration   = 30 * time.Second
	// durationSlack forgives clips that are a hair over the limit, such as a
	// phone's "30 second" video that really lasts 30.03 s.
	durationSlack = 500 * time.Millisecond

	videoMaxSide = 854 // a 480p-class rendition; videos are never enlarged
	videoCRF     = 30  // low quality on purpose: short clips, small files
	videoMaxFPS  = 30
)

// Demuxers and protocols ffmpeg may use on an upload. Everything else is
// refused. This is defence in depth against crafted playlists (HLS, concat...)
// that make ffmpeg read other local files or fetch URLs: ffmpeg already
// declines to sniff HLS from a file without a .m3u8 name, but we should not
// depend on that alone.
const (
	allowedFormats   = "mov,mp4,m4a,3gp,3g2,mj2,matroska,webm"
	allowedProtocols = "file"
)

// Videos makes a small web rendition of a short clip, plus a poster frame
// that goes through the same thumbnail pipeline as images. Output is H.264/AAC
// MP4 with metadata (location, device) stripped and the moov atom up front, so
// it starts playing before it has fully downloaded.
type Videos struct {
	Store Store
	// MaxBytes caps the size of an original; 0 means 100 MiB.
	MaxBytes int64
	// MaxDuration is the longest accepted clip; 0 means 30 seconds.
	MaxDuration time.Duration
}

func (p Videos) Process(ctx context.Context, m media.Media) error {
	dir, err := os.MkdirTemp("", "kal-video-*")
	if err != nil {
		return fmt.Errorf("create temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	original := filepath.Join(dir, "original")
	limit := p.MaxBytes
	if limit == 0 {
		limit = defaultMaxVideoBytes
	}
	if err := download(ctx, p.Store, m.ObjectKey, original, limit); err != nil {
		return err
	}

	maxDur := p.MaxDuration
	if maxDur == 0 {
		maxDur = defaultMaxDuration
	}
	dur, known, err := probe(ctx, original)
	if err != nil {
		return err
	}
	if known && dur > maxDur+durationSlack {
		return fmt.Errorf("%w: video lasts %.0f s, the limit is %.0f s",
			media.ErrUnprocessable, dur.Seconds(), maxDur.Seconds())
	}

	poster := filepath.Join(dir, "poster.jpg")
	if err := extractPoster(ctx, original, poster, posterTime(dur, known)); err != nil {
		return fmt.Errorf("poster frame: %w", err)
	}
	if err := uploadThumbnails(ctx, p.Store, m.ID, poster, dir); err != nil {
		return err
	}

	web := filepath.Join(dir, "web.mp4")
	if err := transcode(ctx, original, web, maxDur); err != nil {
		return fmt.Errorf("transcode: %w", err)
	}
	return upload(ctx, p.Store, media.VideoKey(m.ID), "video/mp4", web)
}

// probe checks that the file is a readable video and reports its duration.
// known is false when the container does not say (typical of browser-recorded
// WebM); the transcode then cuts at the limit instead.
func probe(ctx context.Context, path string) (d time.Duration, known bool, err error) {
	out, err := runTool(ctx, "ffprobe", []string{
		"-v", "error",
		"-format_whitelist", allowedFormats, "-protocol_whitelist", allowedProtocols,
		"-show_entries", "format=duration:stream=codec_type",
		"-of", "json", path,
	}, path, "original")
	if err != nil {
		return 0, false, err
	}

	var res struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return 0, false, fmt.Errorf("%w: unreadable ffprobe output", media.ErrUnprocessable)
	}

	hasVideo := false
	for _, s := range res.Streams {
		hasVideo = hasVideo || s.CodecType == "video"
	}
	if !hasVideo {
		return 0, false, fmt.Errorf("%w: no video stream", media.ErrUnprocessable)
	}

	secs, perr := strconv.ParseFloat(res.Format.Duration, 64)
	if perr != nil || math.IsNaN(secs) || math.IsInf(secs, 0) || secs <= 0 {
		return 0, false, nil
	}
	return time.Duration(secs * float64(time.Second)), true, nil
}

// posterTime picks a frame a little way in, to skip fade-ins and black starts.
func posterTime(d time.Duration, known bool) time.Duration {
	if !known {
		return 0
	}
	return min(time.Second, d/2)
}

func extractPoster(ctx context.Context, src, dst string, at time.Duration) error {
	_, err := runTool(ctx, "ffmpeg", append(inputArgs(src),
		"-ss", strconv.FormatFloat(at.Seconds(), 'f', 3, 64),
		"-frames:v", "1", "-q:v", "2", "-y", dst,
	), src, "original", dst, "poster")
	// ffmpeg exits 0 without a frame when -ss lands past the end.
	if err == nil {
		if st, serr := os.Stat(dst); serr != nil || st.Size() == 0 {
			return fmt.Errorf("%w: no video frame could be read", media.ErrUnprocessable)
		}
	}
	return err
}

func transcode(ctx context.Context, src, dst string, maxDur time.Duration) error {
	_, err := runTool(ctx, "ffmpeg", append(inputArgs(src),
		"-t", strconv.FormatFloat(maxDur.Seconds(), 'f', 3, 64), // safety net if the duration was unknown
		"-map", "0:v:0", "-map", "0:a:0?",
		"-vf", scaleFilter(videoMaxSide), "-fpsmax", strconv.Itoa(videoMaxFPS),
		"-c:v", "libx264", "-preset", "veryfast", "-crf", strconv.Itoa(videoCRF), "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-b:a", "64k", "-ac", "2",
		"-movflags", "+faststart",
		"-map_metadata", "-1", "-map_chapters", "-1",
		"-y", dst,
	), src, "original", dst, "web")
	return err
}

// inputArgs are the options shared by every ffmpeg call on an upload.
func inputArgs(src string) []string {
	return []string{
		"-nostdin", "-hide_banner", "-loglevel", "error",
		"-format_whitelist", allowedFormats, "-protocol_whitelist", allowedProtocols,
		"-i", src,
	}
}

// scaleFilter fits the video inside side x side, keeping its aspect ratio,
// never enlarging it, and keeping both dimensions even (H.264 needs that).
func scaleFilter(side int) string {
	s := strconv.Itoa(side)
	// The long side is capped; the other one (-2) follows the aspect ratio.
	w := "if(gt(a,1),trunc(min(" + s + ",iw)/2)*2,-2)"
	h := "if(gt(a,1),-2,trunc(min(" + s + ",ih)/2)*2)"
	// Commas inside an expression must be escaped: ffmpeg also uses them to
	// separate filters.
	esc := func(e string) string { return strings.ReplaceAll(e, ",", `\,`) }
	return "scale=w=" + esc(w) + ":h=" + esc(h)
}
