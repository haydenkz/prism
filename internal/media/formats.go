// Package media wraps ffmpeg, ffprobe and yt-dlp.
package media

import (
	"path/filepath"
	"strings"
)

type Kind string

const (
	Image Kind = "image"
	Audio Kind = "audio"
	Video Kind = "video"
)

// Format is an output a file can be converted to. ID doubles as the form
// value and the file extension.
type Format struct {
	ID    string
	Label string
	Kind  Kind
	Hint  string

	encoders []string // ffmpeg encoders that must all be present
}

var formats = []Format{
	{ID: "mp4", Label: "MP4", Kind: Video, Hint: "H.264 + AAC. Plays everywhere.", encoders: []string{"libx264", "aac"}},
	{ID: "webm", Label: "WebM", Kind: Video, Hint: "VP9 + Opus. Small files for the web, slow to encode.", encoders: []string{"libvpx-vp9", "libopus"}},
	{ID: "mkv", Label: "MKV", Kind: Video, Hint: "Matroska. Streams are copied untouched when possible.", encoders: []string{"libx264", "aac"}},
	{ID: "mov", Label: "MOV", Kind: Video, Hint: "H.264 + AAC for QuickTime and Apple apps.", encoders: []string{"libx264", "aac"}},
	{ID: "avi", Label: "AVI", Kind: Video, Hint: "MPEG-4 + MP3 for older players.", encoders: []string{"mpeg4", "libmp3lame"}},
	{ID: "gif", Label: "GIF", Kind: Video, Hint: "Animated, 12 fps, up to 480 px wide, no sound.", encoders: []string{"gif"}},

	{ID: "mp3", Label: "MP3", Kind: Audio, Hint: "Plays everywhere. Variable bitrate, about 190 kbps.", encoders: []string{"libmp3lame"}},
	{ID: "m4a", Label: "M4A", Kind: Audio, Hint: "AAC at 192 kbps in an MP4 container.", encoders: []string{"aac"}},
	{ID: "wav", Label: "WAV", Kind: Audio, Hint: "Uncompressed 16-bit PCM.", encoders: []string{"pcm_s16le"}},
	{ID: "flac", Label: "FLAC", Kind: Audio, Hint: "Lossless compression.", encoders: []string{"flac"}},
	{ID: "ogg", Label: "OGG", Kind: Audio, Hint: "Vorbis, about 160 kbps.", encoders: []string{"libvorbis"}},
	{ID: "aac", Label: "AAC", Kind: Audio, Hint: "Raw AAC stream at 192 kbps.", encoders: []string{"aac"}},

	{ID: "png", Label: "PNG", Kind: Image, Hint: "Lossless. Keeps transparency.", encoders: []string{"png"}},
	{ID: "jpg", Label: "JPG", Kind: Image, Hint: "High quality. Transparency becomes white.", encoders: []string{"mjpeg"}},
	{ID: "webp", Label: "WebP", Kind: Image, Hint: "Quality 90. Keeps transparency.", encoders: []string{"libwebp"}},
	{ID: "avif", Label: "AVIF", Kind: Image, Hint: "Smallest files. Transparency becomes white."},
}

// Outputs lists the formats a file of the given kind can become, limited to
// what the local ffmpeg can encode. Video files can also be reduced to audio.
func (t *Toolchain) Outputs(input Kind) []Format {
	var out []Format
	for _, f := range formats {
		if (f.Kind == input || (input == Video && f.Kind == Audio)) && t.supports(f) {
			out = append(out, f)
		}
	}
	return out
}

// Output looks up one format for the given kind of input.
func (t *Toolchain) Output(input Kind, id string) (Format, bool) {
	for _, f := range t.Outputs(input) {
		if f.ID == id {
			return f, true
		}
	}
	return Format{}, false
}

var extKinds = map[string]Kind{
	"mp4": Video, "m4v": Video, "mov": Video, "mkv": Video, "webm": Video, "avi": Video,
	"wmv": Video, "flv": Video, "mpg": Video, "mpeg": Video, "ts": Video, "mts": Video,
	"m2ts": Video, "3gp": Video, "ogv": Video, "vob": Video, "gif": Video,

	"mp3": Audio, "wav": Audio, "flac": Audio, "ogg": Audio, "oga": Audio, "opus": Audio,
	"m4a": Audio, "aac": Audio, "wma": Audio, "aiff": Audio, "aif": Audio, "ac3": Audio,
	"mka": Audio, "weba": Audio, "amr": Audio, "caf": Audio,

	"png": Image, "jpg": Image, "jpeg": Image, "jfif": Image, "webp": Image, "avif": Image,
	"bmp": Image, "tif": Image, "tiff": Image, "heic": Image, "heif": Image, "jxl": Image,
}

// KindOf classifies an upload by its extension, falling back to the MIME type
// the browser reported.
func KindOf(filename, mimeType string) (Kind, bool) {
	if k, ok := extKinds[Ext(filename)]; ok {
		return k, true
	}
	switch major, _, _ := strings.Cut(strings.ToLower(mimeType), "/"); major {
	case "video":
		return Video, true
	case "audio":
		return Audio, true
	case "image":
		return Image, true
	}
	return "", false
}

// Ext returns the lower-case extension of filename without the dot, or "" if
// it is missing or not plain alphanumerics.
func Ext(filename string) string {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(filename), "."))
	if ext == "" || len(ext) > 8 {
		return ""
	}
	for _, r := range ext {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return ""
		}
	}
	return ext
}

// LinkFormat is something a link can be downloaded as.
type LinkFormat struct {
	ID    string
	Label string
	Hint  string
	Video bool
}

var LinkFormats = []LinkFormat{
	{ID: "mp4", Label: "MP4", Hint: "Video in H.264 + AAC. Plays everywhere.", Video: true},
	{ID: "mp3", Label: "MP3", Hint: "Audio only, best available quality."},
	{ID: "wav", Label: "WAV", Hint: "Audio only, uncompressed."},
	{ID: "flac", Label: "FLAC", Hint: "Audio only, lossless container."},
}

func LinkFormatByID(id string) (LinkFormat, bool) {
	for _, f := range LinkFormats {
		if f.ID == id {
			return f, true
		}
	}
	return LinkFormat{}, false
}

// Quality caps the resolution of a downloaded video.
type Quality struct {
	ID     string
	Label  string
	height int // 0 means no cap
}

var Qualities = []Quality{
	{ID: "best", Label: "Best"},
	{ID: "1080", Label: "1080p", height: 1080},
	{ID: "720", Label: "720p", height: 720},
	{ID: "480", Label: "480p", height: 480},
}

func QualityByID(id string) (Quality, bool) {
	for _, q := range Qualities {
		if q.ID == id {
			return q, true
		}
	}
	return Quality{}, false
}
