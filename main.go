// Prism is a self-hosted converter for media files and links.
package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"prism/internal/jobs"
	"prism/internal/media"
	"prism/internal/server"
)

//go:embed templates static
var assets embed.FS

type config struct {
	Port        string
	WorkDir     string
	Workers     int
	TTL         time.Duration
	MaxUpload   int64
	UpdateYtDlp bool
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("prism stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	tools := media.Detect(ctx)
	if !tools.CanConvert() {
		log.Warn("ffmpeg/ffprobe not found on PATH: file conversion is disabled")
	}
	if !tools.CanDownload() {
		log.Warn("yt-dlp (with ffmpeg) not found on PATH: link downloads are disabled")
	}
	if cfg.UpdateYtDlp {
		go tools.KeepYtDlpUpdated(ctx, log)
	}

	mgr, err := jobs.New(cfg.WorkDir, cfg.Workers, cfg.TTL, log)
	if err != nil {
		return err
	}
	defer mgr.Close()

	app, err := server.New(server.Config{MaxUpload: cfg.MaxUpload}, mgr, tools, assets, log)
	if err != nil {
		return err
	}
	// No read or write timeout: uploads and downloads of large files take as long as they take.
	srv := &http.Server{
		Addr:              net.JoinHostPort("", cfg.Port),
		Handler:           app,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()

	log.Info("prism is listening", "url", "http://localhost:"+cfg.Port, "workdir", cfg.WorkDir,
		"workers", cfg.Workers, "ttl", cfg.TTL.String(), "ffmpeg", tools.FFmpegVersion, "yt-dlp", tools.YtDlpVersion())
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func loadConfig() (config, error) {
	cfg := config{
		Port:    env("PRISM_PORT", "6767"),
		WorkDir: env("PRISM_WORKDIR", filepath.Join(os.TempDir(), "prism")),
	}
	var err error
	if cfg.Workers, err = strconv.Atoi(env("PRISM_WORKERS", "3")); err != nil || cfg.Workers < 1 {
		return cfg, errors.New("PRISM_WORKERS must be a whole number of at least 1")
	}
	if cfg.TTL, err = time.ParseDuration(env("PRISM_TTL", "1h")); err != nil || cfg.TTL < time.Minute {
		return cfg, errors.New("PRISM_TTL must be a duration of at least one minute, like 30m or 2h")
	}
	if cfg.MaxUpload, err = parseSize(env("PRISM_MAX_UPLOAD", "2GB")); err != nil {
		return cfg, fmt.Errorf("PRISM_MAX_UPLOAD: %w", err)
	}
	if cfg.UpdateYtDlp, err = strconv.ParseBool(env("PRISM_YTDLP_UPDATE", "false")); err != nil {
		return cfg, errors.New("PRISM_YTDLP_UPDATE must be true or false")
	}
	return cfg, nil
}

func env(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// parseSize reads sizes like "500MB" or "2GB".
func parseSize(s string) (int64, error) {
	s = strings.ToUpper(strings.TrimSpace(s))
	multiplier := int64(1)
	for _, u := range []struct {
		suffix string
		size   int64
	}{{"GB", 1 << 30}, {"MB", 1 << 20}, {"KB", 1 << 10}, {"B", 1}} {
		if rest, ok := strings.CutSuffix(s, u.suffix); ok {
			s, multiplier = strings.TrimSpace(rest), u.size
			break
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 1 || n > (1<<62)/multiplier {
		return 0, errors.New(`expected a size like "500MB" or "2GB"`)
	}
	return n * multiplier, nil
}
