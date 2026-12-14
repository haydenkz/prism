package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Crop is a rectangle in pixels of the image as it is displayed (after any
// EXIF rotation).
type Crop struct{ X, Y, W, H int }

// Trim keeps the part of a recording between Start and End, in seconds.
// A zero End means "to the end".
type Trim struct{ Start, End float64 }

type ConvertRequest struct {
	Input         string
	Output        string
	Format        Format
	Crop          *Crop
	Trim          *Trim
	StripMetadata bool
}

// Convert runs ffmpeg and reports progress as a fraction between 0 and 1.
// Errors are worded for the person who uploaded the file.
func (t *Toolchain) Convert(ctx context.Context, req ConvertRequest, progress func(float64)) error {
	info, err := t.probe(ctx, req.Input)
	if err != nil {
		return err
	}
	args, duration, err := t.ffmpegArgs(req, info)
	if err != nil {
		return err
	}

	cmd := exec.CommandContext(ctx, t.FFmpeg, args...)
	isolate(cmd)
	stderr := newTail(8 << 10)
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("ffmpeg couldn't be started: %w", err)
	}

	// With -progress, ffmpeg prints key=value lines every half second.
	eachLine(stdout, func(line string) {
		key, value, _ := strings.Cut(line, "=")
		if key != "out_time_us" || duration <= 0 {
			return
		}
		if us, err := strconv.ParseFloat(value, 64); err == nil && us >= 0 {
			progress(min(us/1e6/duration, 1))
		}
	})

	err = cmd.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return errors.New(ffmpegMessage(stderr.String()))
	}
	if st, err := os.Stat(req.Output); err != nil || st.Size() == 0 {
		return errors.New("ffmpeg finished without producing a file.")
	}
	return nil
}

type mediaInfo struct {
	Duration float64 // seconds, 0 if unknown

	HasVideo      bool
	VideoCodec    string
	PixFmt        string
	Width, Height int // as stored, before any rotation

	HasAudio   bool
	AudioCodec string
}

func (t *Toolchain) probe(ctx context.Context, path string) (mediaInfo, error) {
	cmd := exec.CommandContext(ctx, t.FFprobe,
		"-v", "error", "-protocol_whitelist", "file",
		"-print_format", "json", "-show_format", "-show_streams", path)
	isolate(cmd)
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return mediaInfo{}, ctx.Err()
	}
	if err != nil {
		return mediaInfo{}, errors.New("This file is damaged or isn't a media file Prism can read.")
	}

	var raw struct {
		Streams []struct {
			CodecType   string `json:"codec_type"`
			CodecName   string `json:"codec_name"`
			PixFmt      string `json:"pix_fmt"`
			Width       int    `json:"width"`
			Height      int    `json:"height"`
			Disposition struct {
				AttachedPic int `json:"attached_pic"`
			} `json:"disposition"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return mediaInfo{}, fmt.Errorf("ffprobe gave an answer Prism couldn't read: %w", err)
	}

	var info mediaInfo
	info.Duration, _ = strconv.ParseFloat(raw.Format.Duration, 64)
	for _, s := range raw.Streams {
		switch {
		// Cover art inside an audio file is a video stream too; it does not count.
		case s.CodecType == "video" && !info.HasVideo && s.Disposition.AttachedPic == 0:
			info.HasVideo, info.VideoCodec, info.PixFmt = true, s.CodecName, s.PixFmt
			info.Width, info.Height = s.Width, s.Height
		case s.CodecType == "audio" && !info.HasAudio:
			info.HasAudio, info.AudioCodec = true, s.CodecName
		}
	}
	return info, nil
}

// Codecs that each container can carry as-is. When both streams of the input
// qualify and nothing has to be cut, they are copied instead of re-encoded,
// which is lossless and takes seconds instead of minutes.
var (
	copyableVideo = map[string][]string{
		"mp4":  {"h264"},
		"mov":  {"h264"},
		"mkv":  {"h264", "hevc", "vp8", "vp9", "av1", "mpeg4", "mpeg2video"},
		"webm": {"vp8", "vp9", "av1"},
	}
	copyableAudio = map[string][]string{
		"mp4":  {"aac"},
		"mov":  {"aac"},
		"mkv":  {"aac", "mp3", "opus", "vorbis", "flac", "ac3", "eac3"},
		"webm": {"opus", "vorbis"},
	}
)

const (
	// H.264 with 4:2:0 chroma needs even dimensions.
	evenSize = "scale=trunc(iw/2)*2:trunc(ih/2)*2"
	// Paint a white background behind transparent pixels.
	flatten  = "split[bg][fg];[bg]drawbox=c=white@1:replace=1:t=fill[white];[white][fg]overlay=format=auto"
	gifChain = "fps=12,scale='min(480,iw)':-2:flags=lanczos,split[a][b];[a]palettegen=stats_mode=diff[p];[b][p]paletteuse=dither=bayer:bayer_scale=5"
)

// ffmpegArgs builds the command line and returns the length of the output in
// seconds (0 if unknown) for progress reporting.
func (t *Toolchain) ffmpegArgs(req ConvertRequest, info mediaInfo) ([]string, float64, error) {
	// -protocol_whitelist keeps crafted playlists from making ffmpeg fetch URLs.
	args := []string{"-hide_banner", "-nostdin", "-y", "-loglevel", "error", "-protocol_whitelist", "file"}

	duration := info.Duration
	if req.Trim != nil && req.Format.Kind != Image {
		start, end := req.Trim.Start, req.Trim.End
		if info.Duration > 0 {
			if start >= info.Duration {
				return nil, 0, fmt.Errorf("The trim starts at %s, but the file is only %s long.",
					FormatTimecode(start), FormatTimecode(info.Duration))
			}
			if end == 0 || end > info.Duration {
				end = info.Duration
			}
		}
		// As input options these seek by timestamp, and re-encoding makes the cut frame-accurate.
		if start > 0 {
			args = append(args, "-ss", seconds(start))
		}
		if end > 0 {
			args = append(args, "-to", seconds(end))
			duration = end - start
		} else {
			duration = 0
		}
	}
	args = append(args, "-i", req.Input)

	switch req.Format.Kind {
	case Image:
		if !info.HasVideo {
			return nil, 0, errors.New("This file doesn't contain an image.")
		}
		if c := req.Crop; c != nil && !c.fits(info.Width, info.Height) {
			return nil, 0, errors.New("The crop area doesn't fit inside the image.")
		}
		args = append(args, t.imageArgs(req, info)...)
		duration = 0
	case Audio:
		if !info.HasAudio {
			return nil, 0, errors.New("This file has no audio track.")
		}
		args = append(args, "-map", "0:a:0")
		args = append(args, audioArgs(req.Format.ID)...)
	case Video:
		if !info.HasVideo {
			return nil, 0, errors.New("This file has no video track.")
		}
		args = append(args, videoArgs(req, info)...)
	}

	if req.StripMetadata {
		args = append(args, "-map_metadata", "-1", "-fflags", "+bitexact")
		if req.Format.Kind == Image || req.Format.Kind == Video {
			args = append(args, "-flags:v", "+bitexact")
		}
		if req.Format.Kind != Image {
			args = append(args, "-map_chapters", "-1")
		}
	}

	args = append(args, "-progress", "pipe:1", "-nostats", req.Output)
	return args, duration, nil
}

// fits reports whether the rectangle lies inside a w×h image. ffprobe gives the
// stored size, and a photo with EXIF rotation is displayed with the sides
// swapped, so either orientation is accepted. Without this check ffmpeg would
// quietly move an out-of-bounds rectangle back inside.
func (c *Crop) fits(w, h int) bool {
	if w <= 0 || h <= 0 {
		return true // size unknown; let ffmpeg decide
	}
	inside := func(w, h int) bool { return c.X+c.W <= w && c.Y+c.H <= h }
	return inside(w, h) || inside(h, w)
}

func (t *Toolchain) imageArgs(req ConvertRequest, info mediaInfo) []string {
	id := req.Format.ID
	var filters []string
	if c := req.Crop; c != nil {
		// exact=1 stops the filter from rounding to the chroma grid of JPEGs.
		filters = append(filters, fmt.Sprintf("crop=%d:%d:%d:%d:exact=1", c.W, c.H, c.X, c.Y))
	}
	if (id == "jpg" || id == "avif") && hasAlpha(info.PixFmt) {
		filters = append(filters, flatten)
	}

	args := []string{"-frames:v", "1"}
	if len(filters) > 0 {
		args = append(args, "-vf", strings.Join(filters, ","))
	}
	switch id {
	case "jpg":
		args = append(args, "-q:v", "2")
	case "webp":
		args = append(args, "-c:v", "libwebp", "-quality", "90")
	case "avif":
		args = append(args, "-c:v", t.av1Encoder, "-pix_fmt", "yuv420p")
		switch t.av1Encoder {
		case "libaom-av1":
			args = append(args, "-crf", "24", "-still-picture", "1")
		case "libsvtav1":
			args = append(args, "-crf", "26")
		}
	}
	return args
}

func audioArgs(id string) []string {
	switch id {
	case "mp3":
		return []string{"-c:a", "libmp3lame", "-q:a", "2"}
	case "m4a":
		return []string{"-c:a", "aac", "-b:a", "192k", "-movflags", "+faststart"}
	case "aac":
		return []string{"-c:a", "aac", "-b:a", "192k"}
	case "wav":
		return []string{"-c:a", "pcm_s16le"}
	case "flac":
		return []string{"-c:a", "flac"}
	case "ogg":
		return []string{"-c:a", "libvorbis", "-q:a", "5"}
	}
	return nil
}

func videoArgs(req ConvertRequest, info mediaInfo) []string {
	id := req.Format.ID
	if id == "gif" {
		return []string{"-map", "0:v:0", "-vf", gifChain, "-loop", "0"}
	}

	// Subtitles and data tracks are left out: many of them cannot be carried
	// into another container and would make the whole conversion fail.
	args := []string{"-map", "0:v:0", "-map", "0:a:0?"}
	whole := req.Trim == nil

	if whole && canCopyVideo(id, info) {
		args = append(args, "-c:v", "copy")
	} else {
		switch id {
		case "webm":
			args = append(args, "-c:v", "libvpx-vp9", "-crf", "32", "-b:v", "0",
				"-deadline", "good", "-cpu-used", "4", "-row-mt", "1", "-pix_fmt", "yuv420p")
		case "avi":
			args = append(args, "-c:v", "mpeg4", "-vtag", "xvid", "-q:v", "4", "-pix_fmt", "yuv420p", "-vf", evenSize)
		default:
			args = append(args, "-c:v", "libx264", "-preset", "fast", "-crf", "20", "-pix_fmt", "yuv420p", "-vf", evenSize)
		}
	}

	if info.HasAudio {
		if whole && slices.Contains(copyableAudio[id], info.AudioCodec) {
			args = append(args, "-c:a", "copy")
		} else {
			switch id {
			case "webm":
				// libopus rejects some surround layouts, so mix down to stereo.
				args = append(args, "-c:a", "libopus", "-b:a", "128k", "-ac", "2")
			case "avi":
				args = append(args, "-c:a", "libmp3lame", "-q:a", "3")
			default:
				args = append(args, "-c:a", "aac", "-b:a", "192k")
			}
		}
	}

	if id == "mp4" || id == "mov" {
		args = append(args, "-movflags", "+faststart")
	}
	return args
}

// canCopyVideo reports whether the video stream can go into the container
// untouched. MP4 and MOV are picked to play everywhere, which only 8-bit 4:2:0
// H.264 does; MKV and WebM take whatever their players can decode.
func canCopyVideo(id string, info mediaInfo) bool {
	if !slices.Contains(copyableVideo[id], info.VideoCodec) {
		return false
	}
	if id == "mp4" || id == "mov" {
		return info.PixFmt == "yuv420p" || info.PixFmt == "yuvj420p"
	}
	return true
}

func hasAlpha(pixFmt string) bool {
	if pixFmt == "pal8" { // palette images may have a transparent entry
		return true
	}
	for _, marker := range []string{"rgba", "bgra", "argb", "abgr", "yuva", "gbrap"} {
		if strings.Contains(pixFmt, marker) {
			return true
		}
	}
	return strings.HasPrefix(pixFmt, "ya") // gray + alpha
}

func seconds(v float64) string {
	return strconv.FormatFloat(v, 'f', 3, 64)
}

var ffmpegLogPrefix = regexp.MustCompile(`^\[[^\]]*\]\s*`)

// ffmpegMessage picks the line of ffmpeg's error output worth showing.
func ffmpegMessage(stderr string) string {
	lower := strings.ToLower(stderr)
	switch {
	case strings.Contains(lower, "no space left on device"):
		return "The server ran out of disk space."
	case strings.Contains(lower, "invalid data found when processing input"),
		strings.Contains(lower, "moov atom not found"):
		return "This file is damaged or isn't a media file Prism can read."
	case strings.Contains(lower, "invalid too big or non positive size"),
		strings.Contains(lower, "failed to configure input pad on parsed_crop"):
		return "The crop area doesn't fit inside the image."
	}

	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		for ffmpegLogPrefix.MatchString(line) {
			line = ffmpegLogPrefix.ReplaceAllString(line, "")
		}
		// These closing lines only say that something went wrong, not what.
		if line == "" || strings.HasPrefix(line, "Conversion failed") ||
			strings.HasPrefix(line, "Error opening output file") {
			continue
		}
		return "ffmpeg: " + truncate(line, 220)
	}
	return "The conversion failed."
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

// OutputPath returns where a converted file goes inside dir.
func OutputPath(dir string, f Format) string {
	return filepath.Join(dir, "output."+f.ID)
}
