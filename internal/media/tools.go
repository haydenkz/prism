package media

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Toolchain records which external programs are installed and what they can do.
type Toolchain struct {
	FFmpeg  string
	FFprobe string
	YtDlp   string

	FFmpegVersion string

	encoders   map[string]bool
	av1Encoder string
	ytdlpExtra []string

	mu           sync.RWMutex
	ytdlpVersion string
}

// Detect looks the tools up on PATH. Missing tools are not an error: the
// features that need them are switched off instead.
func Detect(ctx context.Context) *Toolchain {
	t := &Toolchain{encoders: map[string]bool{}}
	t.FFmpeg, _ = exec.LookPath("ffmpeg")
	t.FFprobe, _ = exec.LookPath("ffprobe")
	t.YtDlp, _ = exec.LookPath("yt-dlp")

	if t.FFmpeg != "" {
		t.FFmpegVersion = parseFFmpegVersion(output(ctx, t.FFmpeg, "-version"))
		t.encoders = parseEncoders(output(ctx, t.FFmpeg, "-hide_banner", "-encoders"))
		for _, enc := range []string{"libaom-av1", "libsvtav1", "librav1e"} {
			if t.encoders[enc] {
				t.av1Encoder = enc
				break
			}
		}
	}
	if t.YtDlp != "" {
		t.ytdlpVersion = strings.TrimSpace(output(ctx, t.YtDlp, "--version"))
		// YouTube needs a JavaScript runtime. yt-dlp only looks for Deno on
		// its own, so point it at Node when that is all there is.
		if _, err := exec.LookPath("deno"); err != nil {
			if _, err := exec.LookPath("node"); err == nil {
				t.ytdlpExtra = []string{"--js-runtimes", "node"}
			}
		}
	}
	return t
}

func (t *Toolchain) CanConvert() bool  { return t.FFmpeg != "" && t.FFprobe != "" }
func (t *Toolchain) CanDownload() bool { return t.YtDlp != "" && t.FFmpeg != "" }

func (t *Toolchain) YtDlpVersion() string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.ytdlpVersion
}

func (t *Toolchain) supports(f Format) bool {
	if f.ID == "avif" {
		return t.av1Encoder != ""
	}
	for _, enc := range f.encoders {
		if !t.encoders[enc] {
			return false
		}
	}
	return true
}

// KeepYtDlpUpdated runs yt-dlp's self-update now and then once a day until
// ctx ends. Sites change often enough that a stale yt-dlp stops working.
// It only makes sense for the standalone yt-dlp binary, as in the Docker image.
func (t *Toolchain) KeepYtDlpUpdated(ctx context.Context, log *slog.Logger) {
	if t.YtDlp == "" {
		return
	}
	tick := time.NewTicker(24 * time.Hour)
	defer tick.Stop()
	for {
		t.updateYtDlp(ctx, log)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (t *Toolchain) updateYtDlp(ctx context.Context, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, t.YtDlp, "--update").CombinedOutput()
	if err != nil {
		log.Warn("yt-dlp self-update failed", "err", err, "output", lastLine(string(out)))
		return
	}
	version := strings.TrimSpace(output(ctx, t.YtDlp, "--version"))
	if version == "" {
		return
	}
	t.mu.Lock()
	changed := version != t.ytdlpVersion
	t.ytdlpVersion = version
	t.mu.Unlock()
	if changed {
		log.Info("yt-dlp updated", "version", version)
	}
}

func output(ctx context.Context, name string, args ...string) string {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, name, args...).Output()
	return string(out)
}

// parseFFmpegVersion turns "ffmpeg version n7.1.1-1+b1 Copyright…" into "7.1.1".
func parseFFmpegVersion(out string) string {
	fields := strings.Fields(out)
	if len(fields) < 3 || fields[1] != "version" {
		return ""
	}
	v := strings.TrimPrefix(fields[2], "n")
	if i := strings.IndexAny(v, "-+"); i > 0 {
		v = v[:i]
	}
	return v
}

// parseEncoders reads the table printed by `ffmpeg -encoders`, whose rows look
// like " V....D libx264              libx264 H.264 / AVC".
func parseEncoders(out string) map[string]bool {
	encoders := map[string]bool{}
	_, table, found := strings.Cut(out, "------")
	if !found {
		return encoders
	}
	for line := range strings.Lines(table) {
		if fields := strings.Fields(line); len(fields) >= 2 {
			encoders[fields[1]] = true
		}
	}
	return encoders
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// tail is an io.Writer that keeps only the most recent bytes written to it.
type tail struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func newTail(max int) *tail { return &tail{max: max} }

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if extra := len(t.buf) - t.max; extra > 0 {
		t.buf = t.buf[extra:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// eachLine calls fn for every line read from r. Unlike bufio.Scanner it never
// stops on an over-long line, which would leave the writing process blocked on
// a full pipe; the excess is dropped instead.
func eachLine(r io.Reader, fn func(string)) {
	const maxLine = 64 << 10
	br := bufio.NewReaderSize(r, 16<<10)
	var line []byte
	for {
		chunk, isPrefix, err := br.ReadLine()
		if len(line) < maxLine {
			line = append(line, chunk...)
		}
		if !isPrefix && (err == nil || len(line) > 0) {
			fn(string(bytes.TrimRight(line, "\r")))
			line = line[:0]
		}
		if err != nil {
			return
		}
	}
}
