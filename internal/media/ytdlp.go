package media

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

type DownloadRequest struct {
	URL     string
	Dir     string
	Format  LinkFormat
	Quality Quality
}

// LinkInfo is what a site says about the media behind a link.
type LinkInfo struct {
	Title     string
	Site      string // "youtube.com"
	Uploader  string
	Duration  float64 // seconds, 0 if unknown
	Thumbnail string  // URL, may be empty
}

// Lookup asks yt-dlp what is behind a link without downloading it.
func (t *Toolchain) Lookup(ctx context.Context, link string) (LinkInfo, error) {
	args := []string{
		"--ignore-config", "--no-playlist", "--playlist-items", "1",
		"--dump-single-json", "--no-warnings", "--socket-timeout", "15", "--retries", "2",
	}
	args = append(args, t.ytdlpExtra...)
	cmd := exec.CommandContext(ctx, t.YtDlp, append(args, "--", link)...)
	isolate(cmd)
	stderr := newTail(8 << 10)
	cmd.Stderr = stderr
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return LinkInfo{}, ctx.Err()
	}
	if err != nil {
		return LinkInfo{}, errors.New(ytdlpMessage(stderr.String()))
	}

	type entry struct {
		Title     string  `json:"title"`
		Duration  float64 `json:"duration"`
		IsLive    bool    `json:"is_live"`
		Uploader  string  `json:"uploader"`
		Channel   string  `json:"channel"`
		Site      string  `json:"webpage_url_domain"`
		Thumbnail string  `json:"thumbnail"`
	}
	var raw struct {
		entry
		Entries []entry `json:"entries"` // set when the link is a playlist
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return LinkInfo{}, errors.New("The site answered with something Prism couldn't read.")
	}
	e := raw.entry
	if len(raw.Entries) > 0 {
		e = raw.Entries[0]
	}
	if e.IsLive {
		return LinkInfo{}, errors.New("Live streams aren't supported.")
	}
	return LinkInfo{
		Title:     e.Title,
		Site:      e.Site,
		Uploader:  cmp.Or(e.Uploader, e.Channel),
		Duration:  e.Duration,
		Thumbnail: e.Thumbnail,
	}, nil
}

// DownloadEvents receives updates while yt-dlp runs. Progress is a fraction
// between 0 and 1, or negative while a step of unknown length is running.
type DownloadEvents struct {
	Title    func(string)
	Stage    func(string)
	Progress func(float64)
}

// Download fetches the media behind a link into req.Dir and returns the path
// of the finished file. Errors are worded for the person who pasted the link.
func (t *Toolchain) Download(ctx context.Context, req DownloadRequest, ev DownloadEvents) (string, error) {
	cmd := exec.CommandContext(ctx, t.YtDlp, t.ytdlpArgs(req)...)
	cmd.Dir = req.Dir
	isolate(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("yt-dlp couldn't be started: %w", err)
	}

	// Our own "prism:" lines arrive on both streams: download progress on
	// stdout, post-processing steps on stderr.
	run := &download{ev: ev, expected: 1, log: newTail(8 << 10)}
	var wg sync.WaitGroup
	wg.Go(func() { eachLine(stdout, run.line) })
	wg.Go(func() { eachLine(stderr, run.line) })
	wg.Wait()

	err = cmd.Wait()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", errors.New(ytdlpMessage(run.log.String()))
	}

	path := run.file
	if !isFileInside(req.Dir, path) {
		path = largestFile(req.Dir)
	}
	if path == "" {
		return "", errors.New("Nothing was downloaded. Live streams aren't supported, and some links don't contain a video.")
	}
	return path, nil
}

func (t *Toolchain) ytdlpArgs(req DownloadRequest) []string {
	args := []string{
		"--ignore-config", // a yt-dlp config in the server's home must not change what Prism does
		"--no-playlist", "--playlist-items", "1",
		"--match-filter", "!is_live",
		"--quiet", "--no-simulate", "--progress", "--newline", "--color", "never",
		"--progress-template", "download:prism:dl:%(progress.status)s:%(progress.downloaded_bytes)s:%(progress.total_bytes)s:%(progress.total_bytes_estimate)s",
		"--progress-template", "postprocess:prism:pp:%(progress.status)s:%(progress.postprocessor)s",
		"--print", "before_dl:prism:title:%(title)j",
		"--print", "before_dl:prism:streams:%(requested_formats.:.format_id)j",
		"--print", "after_move:prism:file:%(filepath)j",
		"--socket-timeout", "30", "--retries", "5", "--concurrent-fragments", "4",
		"--paths", req.Dir,
		"--output", "%(title).150B.%(ext)s",
	}
	args = append(args, t.ytdlpExtra...)

	switch req.Format.ID {
	case "mp3":
		args = append(args, "--format", "ba[acodec^=mp3]/ba/b", "--extract-audio",
			"--audio-format", "mp3", "--audio-quality", "0", "--embed-metadata")
	case "wav":
		args = append(args, "--format", "ba/b", "--extract-audio", "--audio-format", "wav")
	case "flac":
		args = append(args, "--format", "ba/b", "--extract-audio", "--audio-format", "flac", "--embed-metadata")
	default:
		// Prefer H.264 + AAC so the MP4 plays everywhere. A resolution cap
		// goes first so it outranks the codec preference.
		sort := "vcodec:h264,lang,quality,res,fps,hdr:12,acodec:aac"
		if h := req.Quality.height; h > 0 {
			sort = fmt.Sprintf("res:%d,vcodec:h264,lang,quality,fps,hdr:12,acodec:aac", h)
		}
		args = append(args, "--format-sort", sort, "--merge-output-format", "mp4", "--remux-video", "mp4")
	}

	// "--" stops option parsing, so a link can never be read as a flag.
	return append(args, "--", req.URL)
}

// download interprets yt-dlp's output for one run.
type download struct {
	ev DownloadEvents

	mu       sync.Mutex
	expected int // separate streams yt-dlp will fetch (video and audio usually)
	fetched  int
	file     string
	log      *tail
}

func (d *download) line(line string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	rest, ok := strings.CutPrefix(line, "prism:")
	if !ok {
		fmt.Fprintln(d.log, line)
		return
	}
	kind, payload, _ := strings.Cut(rest, ":")
	switch kind {
	case "title":
		var title string
		if json.Unmarshal([]byte(payload), &title) == nil && title != "" {
			d.ev.Title(title)
		}
	case "streams":
		var ids []json.RawMessage
		if json.Unmarshal([]byte(payload), &ids) == nil && len(ids) > 1 {
			d.expected = len(ids)
		}
	case "file":
		_ = json.Unmarshal([]byte(payload), &d.file)
	case "dl":
		d.progress(strings.Split(payload, ":"))
	case "pp":
		status, name, _ := strings.Cut(payload, ":")
		if label := stepLabel(name); status == "started" && label != "" {
			d.ev.Stage(label)
			d.ev.Progress(-1)
		}
	}
}

// progress handles "status:downloaded:total:estimate". Each stream counts from
// zero again, so the streams are laid end to end on one bar.
func (d *download) progress(f []string) {
	if len(f) < 4 {
		return
	}
	if d.fetched >= d.expected {
		d.expected = d.fetched + 1
	}
	switch f[0] {
	case "downloading":
		done, _ := strconv.ParseFloat(f[1], 64)
		total, _ := strconv.ParseFloat(f[2], 64)
		if total <= 0 {
			total, _ = strconv.ParseFloat(f[3], 64)
		}
		d.ev.Stage("Downloading")
		if total <= 0 {
			d.ev.Progress(-1) // some sites don't say how big the file is
			return
		}
		d.ev.Progress((float64(d.fetched) + min(done/total, 1)) / float64(d.expected))
	case "finished":
		d.fetched++
		d.ev.Progress(float64(d.fetched) / float64(d.expected))
	}
}

func stepLabel(postprocessor string) string {
	switch postprocessor {
	case "Merger":
		return "Merging"
	case "ExtractAudio":
		return "Converting audio"
	case "VideoConvertor":
		return "Converting"
	case "VideoRemuxer", "Metadata":
		return "Finishing"
	}
	if strings.HasPrefix(postprocessor, "Fixup") {
		return "Finishing"
	}
	return ""
}

func isFileInside(dir, path string) bool {
	if path == "" {
		return false
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// largestFile is the fallback when yt-dlp did not report where it saved.
func largestFile(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var best string
	var bestSize int64
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		switch filepath.Ext(e.Name()) {
		case ".part", ".ytdl", ".temp":
			continue
		}
		if info.Size() > bestSize {
			best, bestSize = filepath.Join(dir, e.Name()), info.Size()
		}
	}
	return best
}

var (
	ytdlpErrorLine = regexp.MustCompile(`(?m)^ERROR:\s*(.+)$`)
	// "[youtube] dQw4w9WgXcQ: " in front of the actual message.
	ytdlpExtractorPrefix = regexp.MustCompile(`^\[[^\]]+\]\s+\S+:\s+`)
)

// ytdlpMessage turns yt-dlp's error output into one readable sentence.
func ytdlpMessage(stderr string) string {
	lower := strings.ToLower(stderr)
	switch {
	case strings.Contains(lower, "failed to resolve"),
		strings.Contains(lower, "name resolution"),
		strings.Contains(lower, "name or service not known"),
		strings.Contains(lower, "getaddrinfo failed"):
		return "The server couldn't look up that site (DNS failed). Check its internet connection."
	case strings.Contains(lower, "unsupported url"):
		return "This site isn't supported, or the link doesn't lead to a video."
	case strings.Contains(lower, "is not a valid url"):
		return "That doesn't look like a valid link."
	case strings.Contains(lower, "sign in to confirm"):
		return "The site wants a sign-in to prove this isn't a bot. Try again later."
	case strings.Contains(lower, "private video"):
		return "This video is private."
	case strings.Contains(lower, "video unavailable"):
		return "This video is unavailable."
	case strings.Contains(lower, "requested format is not available"):
		return "That link has nothing downloadable in this format."
	case strings.Contains(lower, "http error 403"):
		return "The site refused the download (HTTP 403)."
	case strings.Contains(lower, "http error 404"):
		return "Nothing was found at that link (HTTP 404)."
	case strings.Contains(lower, "timed out"):
		return "The connection to the site timed out."
	}

	matches := ytdlpErrorLine.FindAllStringSubmatch(stderr, -1)
	if len(matches) == 0 {
		return "The download failed."
	}
	msg := matches[len(matches)-1][1]
	msg = ytdlpExtractorPrefix.ReplaceAllString(msg, "")
	for _, cut := range []string{" (caused by", "; please report", ". Please report"} {
		if i := strings.Index(msg, cut); i > 0 {
			msg = msg[:i]
		}
	}
	return truncate(strings.TrimSpace(msg), 220)
}
