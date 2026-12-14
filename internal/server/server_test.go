package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"prism/internal/jobs"
	"prism/internal/media"
)

func newTestServer(t *testing.T, maxUpload int64) (*httptest.Server, *media.Toolchain) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr, err := jobs.New(t.TempDir(), 2, time.Hour, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	tools := media.Detect(context.Background())
	app, err := New(Config{MaxUpload: maxUpload}, mgr, tools, os.DirFS("../.."), log)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(app)
	t.Cleanup(ts.Close)
	return ts, tools
}

func get(t *testing.T, url string) (*http.Response, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

func postForm(t *testing.T, target string, values url.Values, header map[string]string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, target, strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

// postJob sends the multipart form the page sends. file may be nil.
func postJob(t *testing.T, base string, fields map[string]string, fileName string, file []byte) (*http.Response, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if file != nil {
		part, _ := mw.CreateFormFile("file", fileName)
		part.Write(file)
	}
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	mw.Close()
	resp, err := http.Post(base+"/jobs", mw.FormDataContentType(), &buf)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

// wav builds a short 8 kHz mono PCM file with a square wave in it.
func wav(seconds int) []byte {
	const rate = 8000
	samples := make([]int16, rate*seconds)
	for i := range samples {
		if i/20%2 == 0 {
			samples[i] = 8000
		} else {
			samples[i] = -8000
		}
	}
	var b bytes.Buffer
	dataLen := uint32(len(samples) * 2)
	b.WriteString("RIFF")
	binary.Write(&b, binary.LittleEndian, 36+dataLen)
	b.WriteString("WAVEfmt ")
	binary.Write(&b, binary.LittleEndian, struct {
		Size             uint32
		Format, Channels uint16
		Rate, ByteRate   uint32
		Align, Bits      uint16
	}{16, 1, 1, rate, rate * 2, 2, 16})
	b.WriteString("data")
	binary.Write(&b, binary.LittleEndian, dataLen)
	binary.Write(&b, binary.LittleEndian, samples)
	return b.Bytes()
}

var jobID = regexp.MustCompile(`id="job-([0-9a-f]{32})"`)

func waitForJob(t *testing.T, base, card string) (id, final string) {
	t.Helper()
	m := jobID.FindStringSubmatch(card)
	if m == nil {
		t.Fatalf("no job card in response: %s", card)
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		_, body := get(t, base+"/jobs/"+m[1])
		if strings.Contains(body, `data-state="done"`) || strings.Contains(body, `data-state="failed"`) {
			return m[1], body
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the job did not finish in time")
	return "", ""
}

func TestPageAndHeaders(t *testing.T) {
	ts, _ := newTestServer(t, 1<<20)
	resp, body := get(t, ts.URL+"/")
	if resp.StatusCode != 200 || !strings.Contains(body, `id="composer"`) {
		t.Fatalf("index: %d", resp.StatusCode)
	}
	// Nothing on the page may come from another origin.
	if m := regexp.MustCompile(`(src|href)="(https?:)?//[^"]*"`).FindString(body); m != "" {
		t.Errorf("the page references a third-party resource: %s", m)
	}
	if strings.Contains(body, "<script>") || regexp.MustCompile(`\son[a-z]+="`).MatchString(body) {
		t.Error("the page has inline script, which the CSP forbids")
	}
	for _, h := range []string{"Content-Security-Policy", "X-Content-Type-Options", "X-Frame-Options", "Referrer-Policy"} {
		if resp.Header.Get(h) == "" {
			t.Errorf("missing %s header", h)
		}
	}

	for path, want := range map[string]int{
		"/static/app.css": 200, "/static/app.js": 200, "/static/fonts/Geist-Variable.woff2": 200,
		"/static/": 404, "/static/fonts/": 404, "/static/../main.go": 404, "/nope": 404, "/healthz": 200,
		"/jobs/00000000000000000000000000000000": 404, "/jobs/00000000000000000000000000000000/file": 404,
	} {
		if resp, _ := get(t, ts.URL+path); resp.StatusCode != want {
			t.Errorf("GET %s = %d; want %d", path, resp.StatusCode, want)
		}
	}
	// A stale card polls into an empty 404, which the page uses to drop it.
	if _, body := get(t, ts.URL+"/jobs/00000000000000000000000000000000"); body != "" {
		t.Errorf("unknown job body = %q; want empty", body)
	}
}

func TestDetect(t *testing.T) {
	ts, tools := newTestServer(t, 1<<20)

	_, body := postForm(t, ts.URL+"/detect", url.Values{"url": {"https://exam"}}, nil)
	if strings.TrimSpace(body) != "" {
		t.Errorf("a half-typed link should produce no options, got %q", body)
	}
	_, body = postForm(t, ts.URL+"/detect", url.Values{"filename": {"notes.pdf"}, "size": {"10"}}, nil)
	if !strings.Contains(body, "can&#39;t convert this type") && !strings.Contains(body, "needs ffmpeg") {
		t.Errorf("unsupported file: %q", body)
	}

	resp, _ := postForm(t, ts.URL+"/detect", url.Values{"url": {"https://example.com/v"}},
		map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"})
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("cross-origin POST = %d; want 403", resp.StatusCode)
	}

	if tools.CanDownload() {
		_, body = postForm(t, ts.URL+"/detect", url.Values{"url": {"https://example.com/v"}}, nil)
		if !strings.Contains(body, `data-kind="link"`) || !strings.Contains(body, `name="quality"`) {
			t.Errorf("link options: %q", body)
		}
	}
	if tools.CanConvert() {
		_, body = postForm(t, ts.URL+"/detect", url.Values{"filename": {"a.png"}, "mime": {"image/png"}, "size": {"10"}}, nil)
		if !strings.Contains(body, `data-kind="image"`) || !strings.Contains(body, `id="crop-toggle"`) || !strings.Contains(body, `id="strip-metadata"`) || strings.Contains(body, `id="trimmer"`) {
			t.Errorf("image options should offer crop and metadata strip and not trim: %q", body)
		}
		if !strings.Contains(body, `value="jpg" data-hint="High quality. Transparency becomes white." checked`) {
			t.Errorf("a PNG should preselect a different format: %q", body)
		}
		_, body = postForm(t, ts.URL+"/detect", url.Values{"filename": {"a.mov"}, "size": {"10"}}, nil)
		if !strings.Contains(body, `id="trimmer"`) || strings.Contains(body, `id="crop-toggle"`) || !strings.Contains(body, "Audio only") {
			t.Errorf("video options should offer trim and audio extraction: %q", body)
		}
		_, body = postForm(t, ts.URL+"/detect", url.Values{"filename": {"big.mp4"}, "size": {"99999999"}}, nil)
		if !strings.Contains(body, "The limit is 1 MB") {
			t.Errorf("oversize notice: %q", body)
		}
	}
}

func TestCreateRejects(t *testing.T) {
	ts, tools := newTestServer(t, 64<<10)
	if !tools.CanConvert() {
		t.Skip("ffmpeg is not installed")
	}
	cases := []struct {
		name   string
		fields map[string]string
		file   string
		data   []byte
		status int
		want   string
	}{
		{"nothing", map[string]string{"format": "mp3"}, "", nil, 400, "Paste a link or choose a file first."},
		{"empty file", map[string]string{"format": "mp3"}, "a.wav", []byte{}, 400, "That file is empty."},
		{"unknown type", map[string]string{"format": "mp3"}, "a.pdf", []byte("x"), 415, "can't convert this type"},
		{"wrong format", map[string]string{"format": "mp4"}, "a.wav", wav(1), 422, "Pick one of the listed formats."},
		{"bad trim", map[string]string{"format": "mp3", "trim_start": "soon"}, "a.wav", wav(1), 422, "Trim start: use a time like"},
		{"backwards trim", map[string]string{"format": "mp3", "trim_start": "5", "trim_end": "2"}, "a.wav", wav(1), 422, "end after it starts"},
		{"bad crop", map[string]string{"format": "png", "crop": "on", "crop_x": "0,drawtext=text=x", "crop_y": "0", "crop_w": "5", "crop_h": "5"}, "a.jpg", []byte("x"), 422, "crop area isn't valid"},
		{"too large", map[string]string{"format": "mp3"}, "a.wav", wav(30), 413, "larger than the 64 KB limit"},
		{"file and link", map[string]string{"format": "mp3", "url": "https://example.com/v"}, "a.wav", wav(1), 400, "not both"},
		{"not a link", map[string]string{"url": "javascript:alert(1)"}, "", nil, 422, "doesn't look like a link"},
	}
	for _, c := range cases {
		if strings.Contains(c.name, "link") && !tools.CanDownload() {
			continue
		}
		resp, body := postJob(t, ts.URL, c.fields, c.file, c.data)
		if resp.StatusCode != c.status || !strings.Contains(body, c.want) {
			t.Errorf("%s: got %d %q; want %d containing %q", c.name, resp.StatusCode, strings.TrimSpace(body), c.status, c.want)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
			t.Errorf("%s: errors should be plain text, got %s", c.name, ct)
		}
	}

	// Rejected requests must not leave anything in the queue.
	if _, body := get(t, ts.URL+"/"); strings.Contains(body, `class="job"`) {
		t.Error("a rejected request left a job behind")
	}
}

func TestConvertEndToEnd(t *testing.T) {
	ts, tools := newTestServer(t, 8<<20)
	if !tools.CanConvert() {
		t.Skip("ffmpeg is not installed")
	}

	resp, card := postJob(t, ts.URL, map[string]string{"format": "flac", "trim_start": "0:01", "trim_end": "0:02.5"},
		`my "song" <1>.wav`, wav(4))
	if resp.StatusCode != 200 {
		t.Fatalf("create: %d %s", resp.StatusCode, card)
	}
	if !strings.Contains(card, "WAV → FLAC · 0:01–0:02.5") || !strings.Contains(card, `hx-trigger="every 1s, refresh"`) {
		t.Errorf("new job card: %s", card)
	}
	if strings.Contains(card, "<1>") {
		t.Error("the file name was not escaped in the card")
	}

	id, final := waitForJob(t, ts.URL, card)
	if !strings.Contains(final, `data-state="done"`) || strings.Contains(final, "hx-trigger") {
		t.Fatalf("finished card should be done and stop polling: %s", final)
	}

	resp, err := http.Get(ts.URL + "/jobs/" + id + "/file")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !bytes.HasPrefix(data, []byte("fLaC")) {
		t.Fatalf("download: %d, %d bytes, starts %q", resp.StatusCode, len(data), data[:min(4, len(data))])
	}
	if ct := resp.Header.Get("Content-Type"); ct != "audio/flac" {
		t.Errorf("Content-Type = %q", ct)
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment; filename=") || !strings.Contains(cd, "song") || !strings.Contains(cd, ".flac") {
		t.Errorf("Content-Disposition = %q", cd)
	}

	// Removing the job takes its file with it.
	req, _ := http.NewRequest(http.MethodDelete, ts.URL+"/jobs/"+id, nil)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 200 {
		t.Fatalf("delete: %v", err)
	}
	if resp, _ := get(t, ts.URL+"/jobs/"+id+"/file"); resp.StatusCode != 404 {
		t.Errorf("file after delete = %d; want 404", resp.StatusCode)
	}

	// A file that is not what its name says fails with a readable message.
	_, card = postJob(t, ts.URL, map[string]string{"format": "png"}, "fake.jpg", []byte("not an image"))
	if _, final := waitForJob(t, ts.URL, card); !strings.Contains(final, "damaged or isn&#39;t a media file") {
		t.Errorf("fake image: %s", final)
	}
}

func TestStripMetadataEndToEnd(t *testing.T) {
	ts, tools := newTestServer(t, 8<<20)
	if !tools.CanConvert() {
		t.Skip("ffmpeg is not installed")
	}

	// Build a valid 4x4 PNG containing an embedded text metadata chunk.
	pngBytes := pngWithComment(t, "SECRET_PRISM_EXIF_MARKER")
	if !bytes.Contains(pngBytes, []byte("SECRET_PRISM_EXIF_MARKER")) {
		t.Fatal("test fixture missing metadata marker")
	}

	resp, card := postJob(t, ts.URL, map[string]string{"format": "png", "strip_metadata": "on"}, "photo.png", pngBytes)
	if resp.StatusCode != 200 {
		t.Fatalf("create: %d %s", resp.StatusCode, card)
	}
	if !strings.Contains(card, "PNG → PNG · metadata stripped") {
		t.Errorf("expected metadata stripped detail in card: %s", card)
	}

	id, final := waitForJob(t, ts.URL, card)
	if !strings.Contains(final, `data-state="done"`) || !strings.Contains(final, `class="btn btn-ghost btn-sm copy-image"`) {
		t.Fatalf("finished image card should include copy button: %s", final)
	}

	outResp, err := http.Get(ts.URL + "/jobs/" + id + "/file")
	if err != nil {
		t.Fatal(err)
	}
	defer outResp.Body.Close()
	outData, _ := io.ReadAll(outResp.Body)
	if outResp.StatusCode != 200 || !bytes.HasPrefix(outData, []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatalf("download: %d, %d bytes", outResp.StatusCode, len(outData))
	}
	if bytes.Contains(outData, []byte("SECRET_PRISM_EXIF_MARKER")) {
		t.Error("stripped PNG still contains original metadata marker")
	}
}

func pngWithComment(t *testing.T, comment string) []byte {
	t.Helper()
	// Minimal 1x1 black PNG with a tEXt chunk inserted before IEND.
	base := []byte{
		0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01, 0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53, 0xde,
		0x00, 0x00, 0x00, 0x0c, 'I', 'D', 'A', 'T', 0x08, 0xd7, 0x63, 0x60, 0x60, 0x60, 0x00, 0x00, 0x00, 0x04, 0x00, 0x01, 0x27, 0x34, 0x27, 0x0a,
	}
	iend := []byte{0x00, 0x00, 0x00, 0x00, 'I', 'E', 'N', 'D', 0xae, 0x42, 0x60, 0x82}
	payload := append([]byte("Comment\x00"), []byte(comment)...)
	var out bytes.Buffer
	out.Write(base)
	binary.Write(&out, binary.BigEndian, uint32(len(payload)))
	chunk := append([]byte("tEXt"), payload...)
	out.Write(chunk)
	binary.Write(&out, binary.BigEndian, crc32.ChecksumIEEE(chunk))
	out.Write(iend)
	return out.Bytes()
}

func TestNormalizeURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://youtu.be/abc":                 "https://youtu.be/abc",
		"  youtube.com/watch?v=1&t=2  ":        "https://youtube.com/watch?v=1&t=2",
		"http://example.com":                   "http://example.com",
		"https://192.168.1.20:8096/video/1":    "https://192.168.1.20:8096/video/1",
		"https://[2001:db8::1]/v":              "https://[2001:db8::1]/v",
		"HTTPS://Example.COM/Path":             "https://Example.COM/Path",
		"https://example.com/a b":              "",
		"https://exam":                         "",
		"hello":                                "",
		"ftp://example.com/file":               "",
		"file:///etc/passwd":                   "",
		"javascript:alert(1)":                  "",
		"--exec=id":                            "",
		"https://user:pass@example.com/":       "",
		"ytsearch:cats":                        "",
		"":                                     "",
		"https://" + strings.Repeat("a", 2100): "",
	} {
		u, ok := normalizeURL(in)
		got := ""
		if ok {
			got = u.String()
		}
		if got != want {
			t.Errorf("normalizeURL(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{
		"photo.jpg":           "photo.jpg",
		"a/b\\c\x00\n.png":    "abc.png",
		"..":                  "file",
		"":                    "file",
		"  spaced name.mp4  ": "spaced name.mp4",
	} {
		if got := cleanName(in); got != want {
			t.Errorf("cleanName(%q) = %q; want %q", in, got, want)
		}
	}
	long := cleanName(strings.Repeat("é", 400) + ".webm")
	if n := len([]rune(long)); n != 180 || !strings.HasSuffix(long, ".webm") {
		t.Errorf("long name: %d runes, %q", n, long[len(long)-10:])
	}
}

func TestHumanize(t *testing.T) {
	for in, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1 KB", 1536: "1.5 KB", 2 << 30: "2 GB", 157286400: "150 MB", 5 << 40: "5 TB", 4000 << 40: "4000 TB"} {
		if got := humanBytes(in); got != want {
			t.Errorf("humanBytes(%d) = %q; want %q", in, got, want)
		}
	}
}

func TestTrimLabel(t *testing.T) {
	cases := []struct {
		start, end string
		want       string
		isNil      bool
	}{
		{"", "", "", true},
		{"0", "", "", true},
		{"5", "", "from 0:05", false},
		{"", "1:30", "first 1:30", false},
		{"0:05", "0:12.5", "0:05–0:12.5", false},
	}
	for _, c := range cases {
		trim, err := parseTrim(map[string]string{"trim_start": c.start, "trim_end": c.end})
		if err != nil || (trim == nil) != c.isNil {
			t.Errorf("parseTrim(%q, %q) = %v, %v", c.start, c.end, trim, err)
			continue
		}
		if trim != nil && trimLabel(trim) != c.want {
			t.Errorf("trimLabel(%q, %q) = %q; want %q", c.start, c.end, trimLabel(trim), c.want)
		}
	}
}
