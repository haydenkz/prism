package server

import (
	"cmp"
	"context"
	"fmt"
	"html/template"
	"math"
	"net/url"
	"strings"

	"prism/internal/jobs"
	"prism/internal/media"
)

type pageView struct {
	AssetVersion string
	Jobs         []jobView
	CanDownload  bool
	CanConvert   bool
	MaxUpload    string
}

func (s *Server) pageView() pageView {
	v := pageView{
		AssetVersion: s.assetVersion,
		CanDownload:  s.tools.CanDownload(),
		CanConvert:   s.tools.CanConvert(),
		MaxUpload:    humanBytes(s.cfg.MaxUpload),
	}
	for _, snap := range s.jobs.List() {
		v.Jobs = append(v.Jobs, viewJob(snap))
	}
	return v
}

// linkView is the preview of a pasted link.
type linkView struct {
	Title string
	Meta  string
	Thumb template.URL // a data: URI, so the page never contacts the site itself
}

func (s *Server) linkView(ctx context.Context, u *url.URL, info media.LinkInfo) linkView {
	site := cmp.Or(info.Site, strings.TrimPrefix(u.Hostname(), "www."))
	parts := []string{site}
	if info.Uploader != "" {
		parts = append(parts, info.Uploader)
	}
	if info.Duration > 0 {
		parts = append(parts, media.FormatTimecode(math.Floor(info.Duration)))
	}
	return linkView{
		Title: cmp.Or(info.Title, site),
		Meta:  strings.Join(parts, " · "),
		Thumb: template.URL(fetchThumbnail(ctx, info.Thumbnail)),
	}
}

type optionsView struct {
	Kind      string // "link", "image", "audio" or "video"; empty renders nothing
	Notice    string // shown instead of options when the input can't be handled
	Groups    []pillGroup
	Qualities []pill
	Submit    string
}

type pillGroup struct {
	Label string
	Pills []pill
}

type pill struct {
	Value   string
	Label   string
	Hint    string
	Checked bool
}

func (s *Server) linkOptions() optionsView {
	if !s.tools.CanDownload() {
		return optionsView{Notice: "Links need yt-dlp and ffmpeg, which aren't installed on this server."}
	}
	v := optionsView{Kind: "link", Submit: "Download"}
	group := pillGroup{Label: "Format"}
	for i, f := range media.LinkFormats {
		group.Pills = append(group.Pills, pill{Value: f.ID, Label: f.Label, Hint: f.Hint, Checked: i == 0})
	}
	v.Groups = []pillGroup{group}
	for i, q := range media.Qualities {
		v.Qualities = append(v.Qualities, pill{Value: q.ID, Label: q.Label, Checked: i == 0})
	}
	return v
}

func (s *Server) fileOptions(name, mimeType string, size int64) optionsView {
	if !s.tools.CanConvert() {
		return optionsView{Notice: "Converting files needs ffmpeg, which isn't installed on this server."}
	}
	kind, ok := media.KindOf(name, mimeType)
	if !ok {
		return optionsView{Notice: "Prism can't convert this type of file. It handles video, audio and images."}
	}
	if size > s.cfg.MaxUpload {
		return optionsView{Notice: fmt.Sprintf("This file is %s. The limit is %s.", humanBytes(size), humanBytes(s.cfg.MaxUpload))}
	}

	outputs := s.tools.Outputs(kind)
	if len(outputs) == 0 {
		return optionsView{Notice: "The ffmpeg on this server can't write any format for this file."}
	}

	// Preselect the first format that differs from the input, except for
	// video, where MP4 is the usual target even for an MP4 (to trim it).
	selected := outputs[0].ID
	if kind != media.Video {
		ext := media.Ext(name)
		if alias, ok := map[string]string{"jpeg": "jpg", "jfif": "jpg", "oga": "ogg"}[ext]; ok {
			ext = alias
		}
		for _, f := range outputs {
			if f.ID != ext {
				selected = f.ID
				break
			}
		}
	}

	// Outputs come grouped by kind, so a new group starts whenever the kind changes.
	v := optionsView{Kind: string(kind), Submit: "Convert"}
	var last media.Kind
	for _, f := range outputs {
		if f.Kind != last {
			label := "Format"
			if kind == media.Video {
				label = map[media.Kind]string{media.Video: "Video", media.Audio: "Audio only"}[f.Kind]
			}
			v.Groups = append(v.Groups, pillGroup{Label: label})
			last = f.Kind
		}
		g := &v.Groups[len(v.Groups)-1]
		g.Pills = append(g.Pills, pill{Value: f.ID, Label: f.Label, Hint: f.Hint, Checked: f.ID == selected})
	}
	return v
}

type jobView struct {
	jobs.Snapshot
	Active        bool
	Percent       int
	ShowPercent   bool
	Indeterminate bool
	Status        string
}

func viewJob(snap jobs.Snapshot) jobView {
	v := jobView{Snapshot: snap}
	switch snap.State {
	case jobs.Queued:
		v.Active = true
		v.Status = "Queued"
	case jobs.Running:
		v.Active = true
		v.Status = cmp.Or(snap.Stage, "Working")
		if snap.Progress < 0 {
			v.Indeterminate = true
			v.Status += "…"
		} else {
			v.Percent = int(snap.Progress * 100)
			v.ShowPercent = true
		}
	case jobs.Done:
		v.Percent = 100
		v.Status = humanBytes(snap.FileSize)
	case jobs.Failed:
		v.Status = snap.Error
	}
	return v
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	value := float64(n)
	for _, suffix := range []string{"KB", "MB", "GB", "TB"} {
		value /= unit
		if value < unit || suffix == "TB" {
			if value >= 100 || value == float64(int64(value)) {
				return fmt.Sprintf("%.0f %s", value, suffix)
			}
			return fmt.Sprintf("%.1f %s", value, suffix)
		}
	}
	return ""
}
