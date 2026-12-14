package server

import (
	"cmp"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"prism/internal/jobs"
	"prism/internal/media"
)

const (
	maxFieldBytes = 4 << 10
	maxFields     = 32
	// Room for the multipart boundaries and the small fields around the file.
	formOverhead = 64 << 10
)

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	s.render(w, "page", s.pageView())
}

// handleDetect answers "what can I do with this?" for a link or a file name
// with the matching options, or with nothing while a link is still being typed.
func (s *Server) handleDetect(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, formOverhead)
	if err := r.ParseForm(); err != nil {
		s.fail(w, failf(http.StatusBadRequest, "That request couldn't be read."))
		return
	}

	link := strings.TrimSpace(r.PostForm.Get("url"))
	name := strings.TrimSpace(r.PostForm.Get("filename"))
	switch {
	case link != "":
		if _, ok := normalizeURL(link); !ok {
			s.render(w, "options", optionsView{})
			return
		}
		s.render(w, "options", s.linkOptions())
	case name != "":
		size, _ := strconv.ParseInt(r.PostForm.Get("size"), 10, 64)
		s.render(w, "options", s.fileOptions(name, r.PostForm.Get("mime"), size))
	default:
		s.render(w, "options", optionsView{})
	}
}

// handleLookup previews a link: title, length and thumbnail. It is separate
// from handleDetect because asking the site takes a few seconds.
func (s *Server) handleLookup(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, formOverhead)
	u, ok := normalizeURL(r.PostFormValue("url"))
	if !ok {
		s.fail(w, failf(http.StatusUnprocessableEntity, "That doesn't look like a link. It should start with https://"))
		return
	}
	if !s.tools.CanDownload() {
		s.fail(w, failf(http.StatusServiceUnavailable, "Links need yt-dlp and ffmpeg, which aren't installed on this server."))
		return
	}

	// The request's context ends when the page gives up on this link, which stops yt-dlp too.
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	select {
	case s.lookups <- struct{}{}:
		defer func() { <-s.lookups }()
	case <-ctx.Done():
		return
	}

	info, err := s.tools.Lookup(ctx, u.String())
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		if errors.Is(err, context.DeadlineExceeded) {
			err = errors.New("The site took too long to answer.")
		}
		s.fail(w, failf(http.StatusUnprocessableEntity, err.Error()))
		return
	}
	s.render(w, "link", s.linkView(ctx, u, info))
}

func (s *Server) handleCreate(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength > s.cfg.MaxUpload+formOverhead {
		s.fail(w, s.tooLarge())
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxUpload+formOverhead)
	mr, err := r.MultipartReader()
	if err != nil {
		s.fail(w, failf(http.StatusBadRequest, "That request couldn't be read."))
		return
	}

	id, dir, err := s.jobs.Reserve()
	if err != nil {
		s.fail(w, err)
		return
	}
	started := false
	defer func() {
		if !started {
			s.jobs.Discard(id)
		}
	}()

	form, up, err := s.readForm(mr, dir)
	if err != nil {
		s.fail(w, err)
		return
	}

	var meta jobs.Meta
	var task jobs.Task
	switch link := form["url"]; {
	case link != "" && up != nil:
		err = failf(http.StatusBadRequest, "Send either a link or a file, not both.")
	case link != "":
		meta, task, err = s.linkJob(form, dir)
	case up != nil:
		meta, task, err = s.fileJob(form, up, dir)
	default:
		err = failf(http.StatusBadRequest, "Paste a link or choose a file first.")
	}
	if err != nil {
		s.fail(w, err)
		return
	}

	snap, err := s.jobs.Start(id, meta, task)
	if err != nil {
		if errors.Is(err, jobs.ErrBusy) {
			err = failf(http.StatusServiceUnavailable, "Too many jobs are waiting. Try again in a moment.")
		}
		s.fail(w, err)
		return
	}
	started = true
	s.log.Info("job queued", "id", id, "title", meta.Title, "detail", meta.Detail)
	s.render(w, "job", viewJob(snap))
}

type upload struct {
	name string // as the user named it, cleaned for display
	path string
	kind media.Kind
}

// readForm streams the multipart body: the file goes straight to disk and the
// handful of text fields into a map.
func (s *Server) readForm(mr *multipart.Reader, dir string) (map[string]string, *upload, error) {
	form := map[string]string{}
	var up *upload
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			return form, up, nil
		}
		if err != nil {
			return nil, nil, s.bodyError(err)
		}

		if part.FormName() == "file" {
			if part.FileName() == "" {
				continue // the file input was left empty
			}
			if up != nil {
				return nil, nil, failf(http.StatusBadRequest, "Send one file at a time.")
			}
			kind, ok := media.KindOf(part.FileName(), part.Header.Get("Content-Type"))
			if !ok {
				return nil, nil, failf(http.StatusUnsupportedMediaType, "Prism can't convert this type of file.")
			}
			// The stored name is ours; the user's file name never touches the disk.
			path := filepath.Join(dir, "input."+cmp.Or(media.Ext(part.FileName()), "bin"))
			if err := saveUpload(path, part); err != nil {
				return nil, nil, s.bodyError(err)
			}
			up = &upload{name: cleanName(part.FileName()), path: path, kind: kind}
			continue
		}

		if len(form) >= maxFields {
			return nil, nil, failf(http.StatusBadRequest, "That request has too many fields.")
		}
		value, err := io.ReadAll(io.LimitReader(part, maxFieldBytes+1))
		if err != nil {
			return nil, nil, s.bodyError(err)
		}
		if len(value) > maxFieldBytes {
			return nil, nil, failf(http.StatusBadRequest, "That link is too long.")
		}
		form[part.FormName()] = strings.TrimSpace(string(value))
	}
}

func saveUpload(path string, src io.Reader) error {
	dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(dst, src)
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err == nil && n == 0 {
		err = failf(http.StatusBadRequest, "That file is empty.")
	}
	return err
}

func (s *Server) bodyError(err error) error {
	var ue *userError
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &ue):
		return err
	case errors.As(err, &tooBig):
		return s.tooLarge()
	case errors.Is(err, syscall.ENOSPC):
		return failf(http.StatusInsufficientStorage, "The server ran out of disk space.")
	}
	s.log.Warn("upload failed", "err", err)
	return failf(http.StatusBadRequest, "The upload was interrupted. Try again.")
}

func (s *Server) tooLarge() error {
	return failf(http.StatusRequestEntityTooLarge, "That file is larger than the "+humanBytes(s.cfg.MaxUpload)+" limit.")
}

func (s *Server) linkJob(form map[string]string, dir string) (jobs.Meta, jobs.Task, error) {
	if !s.tools.CanDownload() {
		return jobs.Meta{}, nil, failf(http.StatusServiceUnavailable, "Links need yt-dlp and ffmpeg, which aren't installed on this server.")
	}
	u, ok := normalizeURL(form["url"])
	if !ok {
		return jobs.Meta{}, nil, failf(http.StatusUnprocessableEntity, "That doesn't look like a link. It should start with https://")
	}
	// Pressing Enter right after pasting submits before the options load; default to video.
	format, ok := media.LinkFormatByID(cmp.Or(form["format"], media.LinkFormats[0].ID))
	if !ok {
		return jobs.Meta{}, nil, failf(http.StatusUnprocessableEntity, "Pick one of the listed formats.")
	}
	quality := media.Qualities[0]
	target := format.Label
	if format.Video {
		if quality, ok = media.QualityByID(cmp.Or(form["quality"], quality.ID)); !ok {
			return jobs.Meta{}, nil, failf(http.StatusUnprocessableEntity, "Pick one of the listed qualities.")
		}
		if quality.ID != media.Qualities[0].ID {
			target += " " + quality.Label
		}
	}

	site := strings.TrimPrefix(u.Hostname(), "www.")
	detail := site + " → " + target

	req := media.DownloadRequest{URL: u.String(), Dir: dir, Format: format, Quality: quality}
	icon := "audio"
	if format.Video {
		icon = "video"
	}
	// The page sends the title it already looked up; until yt-dlp confirms it, the link stands in.
	title := truncate(site+u.RequestURI(), 80)
	if form["title"] != "" {
		title = truncate(cleanName(form["title"]), 200)
	}
	meta := jobs.Meta{Icon: icon, Title: title, Detail: detail}
	task := func(ctx context.Context, r *jobs.Reporter) (jobs.Result, error) {
		r.Stage("Connecting")
		path, err := s.tools.Download(ctx, req, media.DownloadEvents{Title: r.Title, Stage: r.Stage, Progress: r.Progress})
		if err != nil {
			return jobs.Result{}, err
		}
		return jobs.Result{Path: path, Name: filepath.Base(path)}, nil
	}
	return meta, task, nil
}

func (s *Server) fileJob(form map[string]string, up *upload, dir string) (jobs.Meta, jobs.Task, error) {
	if !s.tools.CanConvert() {
		return jobs.Meta{}, nil, failf(http.StatusServiceUnavailable, "Converting files needs ffmpeg, which isn't installed on this server.")
	}
	format, ok := s.tools.Output(up.kind, form["format"])
	if !ok {
		return jobs.Meta{}, nil, failf(http.StatusUnprocessableEntity, "Pick one of the listed formats.")
	}

	req := media.ConvertRequest{Input: up.path, Output: media.OutputPath(dir, format), Format: format}
	from := strings.ToUpper(cmp.Or(media.Ext(up.name), string(up.kind)))
	detail := from + " → " + format.Label

	if up.kind == media.Image && form["crop"] == "on" {
		crop, err := parseCrop(form)
		if err != nil {
			return jobs.Meta{}, nil, err
		}
		req.Crop = crop
		detail += " · cropped to " + strconv.Itoa(crop.W) + "×" + strconv.Itoa(crop.H)
	}
	if form["strip_metadata"] == "on" {
		req.StripMetadata = true
		detail += " · metadata stripped"
	}
	if up.kind != media.Image {
		trim, err := parseTrim(form)
		if err != nil {
			return jobs.Meta{}, nil, err
		}
		if trim != nil {
			req.Trim = trim
			detail += " · " + trimLabel(trim)
		}
	}

	base := strings.TrimSuffix(up.name, filepath.Ext(up.name))
	name := cmp.Or(base, "converted") + "." + format.ID
	meta := jobs.Meta{Icon: string(format.Kind), Title: up.name, Detail: detail}
	task := func(ctx context.Context, r *jobs.Reporter) (jobs.Result, error) {
		r.Stage("Converting")
		if err := s.tools.Convert(ctx, req, r.Progress); err != nil {
			return jobs.Result{}, err
		}
		os.Remove(up.path) // the original is no longer needed; free the space now
		return jobs.Result{Path: req.Output, Name: name}, nil
	}
	return meta, task, nil
}

func parseCrop(form map[string]string) (*media.Crop, error) {
	var v [4]int
	for i, key := range []string{"crop_x", "crop_y", "crop_w", "crop_h"} {
		n, err := strconv.Atoi(form[key])
		if err != nil || n < 0 || n > 100_000 {
			return nil, failf(http.StatusUnprocessableEntity, "The crop area isn't valid. Drag a new one and try again.")
		}
		v[i] = n
	}
	if v[2] == 0 || v[3] == 0 {
		return nil, failf(http.StatusUnprocessableEntity, "The crop area is empty. Drag a new one and try again.")
	}
	return &media.Crop{X: v[0], Y: v[1], W: v[2], H: v[3]}, nil
}

// parseTrim returns nil when both fields are blank, which means "keep it all".
func parseTrim(form map[string]string) (*media.Trim, error) {
	var trim media.Trim
	for _, f := range []struct {
		label string
		value string
		dst   *float64
	}{
		{"start", form["trim_start"], &trim.Start},
		{"end", form["trim_end"], &trim.End},
	} {
		if f.value == "" {
			continue
		}
		v, err := media.ParseTimecode(f.value)
		if err != nil {
			return nil, failf(http.StatusUnprocessableEntity, "Trim "+f.label+": "+err.Error()+".")
		}
		*f.dst = v
	}
	if trim.End != 0 && trim.End <= trim.Start {
		return nil, failf(http.StatusUnprocessableEntity, "The trim has to end after it starts.")
	}
	if trim.Start == 0 && trim.End == 0 {
		return nil, nil
	}
	return &trim, nil
}

func trimLabel(t *media.Trim) string {
	switch {
	case t.End == 0:
		return "from " + media.FormatTimecode(t.Start)
	case t.Start == 0:
		return "first " + media.FormatTimecode(t.End)
	}
	return media.FormatTimecode(t.Start) + "–" + media.FormatTimecode(t.End)
}

func (s *Server) handleJob(w http.ResponseWriter, r *http.Request) {
	snap, ok := s.jobs.Get(r.PathValue("id"))
	if !ok {
		// An empty 404: the page swaps it in, which removes the stale card.
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNotFound)
		return
	}
	s.render(w, "job", viewJob(snap))
}

func (s *Server) handleRemove(w http.ResponseWriter, r *http.Request) {
	if s.jobs.Remove(r.PathValue("id")) {
		s.log.Info("job removed", "id", r.PathValue("id"))
	}
	w.WriteHeader(http.StatusOK) // empty body replaces the card
}

var contentTypes = map[string]string{
	".mp4": "video/mp4", ".webm": "video/webm", ".mkv": "video/x-matroska", ".mov": "video/quicktime",
	".avi": "video/x-msvideo", ".gif": "image/gif",
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".wav": "audio/wav", ".flac": "audio/flac",
	".ogg": "audio/ogg", ".aac": "audio/aac", ".opus": "audio/ogg",
	".png": "image/png", ".jpg": "image/jpeg", ".webp": "image/webp", ".avif": "image/avif",
}

func (s *Server) handleFile(w http.ResponseWriter, r *http.Request) {
	path, name, ok := s.jobs.File(r.PathValue("id"))
	if !ok {
		http.Error(w, "This file has expired or was removed.", http.StatusNotFound)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		http.Error(w, "This file is gone.", http.StatusNotFound)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		http.Error(w, "This file is gone.", http.StatusNotFound)
		return
	}

	h := w.Header()
	h.Set("Content-Type", cmp.Or(contentTypes[strings.ToLower(filepath.Ext(name))], "application/octet-stream"))
	// FormatMediaType encodes non-ASCII names per RFC 2231 and returns "" for names it cannot represent.
	h.Set("Content-Disposition", cmp.Or(mime.FormatMediaType("attachment", map[string]string{"filename": name}), "attachment"))
	h.Set("Cache-Control", "private, no-store")
	http.ServeContent(w, r, "", info.ModTime(), f)
}

// normalizeURL accepts http(s) links, adding the scheme when a bare
// "example.com/watch" was pasted. It is deliberately strict about what counts
// as a host, so half-typed input isn't treated as a link.
func normalizeURL(raw string) (*url.URL, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 || strings.ContainsFunc(raw, unicode.IsSpace) {
		return nil, false
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return nil, false
	}
	host := u.Hostname()
	if strings.Contains(host, ":") { // IPv6 literal
		return u, true
	}
	dot := strings.LastIndex(host, ".")
	if dot <= 0 || len(host)-dot-1 < 2 {
		return nil, false
	}
	return u, true
}

// cleanName makes an uploaded file name safe to show and to offer back as a
// download name.
func cleanName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '/' || r == '\\' {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if r := []rune(name); len(r) > 180 {
		// Keep the extension when shortening.
		ext := filepath.Ext(name)
		name = string(r[:180-len([]rune(ext))]) + ext
	}
	if strings.Trim(name, ".") == "" {
		return "file"
	}
	return name
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}
