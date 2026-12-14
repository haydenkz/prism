// Package server is Prism's web interface: one page, and the HTML fragments
// htmx swaps into it.
package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"

	"prism/internal/jobs"
	"prism/internal/media"
)

type Config struct {
	MaxUpload int64 // bytes
}

type Server struct {
	cfg   Config
	jobs  *jobs.Manager
	tools *media.Toolchain
	log   *slog.Logger

	tmpl         *template.Template
	assetVersion string
	handler      http.Handler
	lookups      chan struct{} // limits how many link previews run at once
}

const contentSecurityPolicy = "default-src 'self'; " +
	"img-src 'self' blob: data:; media-src 'self' blob:; " +
	"style-src 'self' 'unsafe-inline'; " +
	"object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// New wires the routes. assets must contain the "templates" and "static"
// directories.
func New(cfg Config, mgr *jobs.Manager, tools *media.Toolchain, assets fs.FS, log *slog.Logger) (*Server, error) {
	tmpl, err := template.ParseFS(assets, "templates/*.html")
	if err != nil {
		return nil, err
	}
	static, err := fs.Sub(assets, "static")
	if err != nil {
		return nil, err
	}
	version, err := hashFiles(static)
	if err != nil {
		return nil, err
	}

	s := &Server{cfg: cfg, jobs: mgr, tools: tools, log: log, tmpl: tmpl, assetVersion: version,
		lookups: make(chan struct{}, 3)}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("POST /detect", s.handleDetect)
	mux.HandleFunc("POST /lookup", s.handleLookup)
	mux.HandleFunc("POST /jobs", s.handleCreate)
	mux.HandleFunc("GET /jobs/{id}", s.handleJob)
	mux.HandleFunc("DELETE /jobs/{id}", s.handleRemove)
	mux.HandleFunc("GET /jobs/{id}/file", s.handleFile)
	mux.Handle("GET /static/", http.StripPrefix("/static/", s.staticFiles(static)))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "ok\n")
	})

	// Refuses state-changing requests that another website makes the browser send.
	sameOrigin := http.NewCrossOriginProtection()
	s.handler = securityHeaders(sameOrigin.Handler(mux))
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// staticFiles serves the embedded assets. URLs carrying the current asset
// version never change, so browsers may keep them indefinitely.
func (s *Server) staticFiles(static fs.FS) http.Handler {
	files := http.FileServerFS(static)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "" || strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r) // no directory listings
			return
		}
		if r.URL.Query().Get("v") == s.assetVersion {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=3600")
		}
		files.ServeHTTP(w, r)
	})
}

func hashFiles(fsys fs.FS) (string, error) {
	h := sha256.New()
	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		io.WriteString(h, path)
		h.Write(data)
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:12], err
}

// render executes a template into a buffer first, so a template error never
// leaves half a page on the wire.
func (s *Server) render(w http.ResponseWriter, name string, data any) {
	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		s.log.Error("render failed", "template", name, "err", err)
		http.Error(w, "Something went wrong rendering this page.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	buf.WriteTo(w)
}

// userError is a failure whose message is meant to be shown to the user.
type userError struct {
	status int
	msg    string
}

func (e *userError) Error() string { return e.msg }

func failf(status int, msg string) error { return &userError{status: status, msg: msg} }

// fail answers with plain text; the page shows it under the form.
func (s *Server) fail(w http.ResponseWriter, err error) {
	var ue *userError
	if !errors.As(err, &ue) {
		s.log.Error("request failed", "err", err)
		ue = &userError{http.StatusInternalServerError, "Something went wrong on the server."}
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(ue.status)
	io.WriteString(w, ue.msg)
}
