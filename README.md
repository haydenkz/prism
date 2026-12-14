# Prism

A self-hosted media converter and link downloader. Single Go binary, zero third-party Go dependencies, no external network requests from the browser.

## Features

- **Convert video, audio, and images** via `ffmpeg` (MP4, WebM, MKV, MOV, AVI, GIF, MP3, M4A, WAV, FLAC, OGG, AAC, PNG, JPG, WebP, AVIF)
- **Download links** from YouTube, TikTok, X, Vimeo, and other sites supported by `yt-dlp`
- **Trim video and audio** with a filmstrip / waveform timeline (`Space` to play/pause, `←`/`→` to step, `I`/`O` to mark in/out)
- **Crop images** with aspect-ratio presets
- **Inspect and strip EXIF & metadata** (including GPS coordinates) client-side before converting
- **Copy converted images** straight to the clipboard from the queue
- **Keyboard shortcuts:** `⌘/Ctrl+Enter` to submit, `Esc` to reset, paste or drag files/links anywhere on the page

## Run with Docker

```yaml
services:
  prism:
    image: ghcr.io/haydenkz/prism:latest
    ports:
      - "6767:6767"
    init: true
    restart: unless-stopped
    environment:
      PRISM_WORKERS: "3"
      PRISM_TTL: 1h
      PRISM_MAX_UPLOAD: 2GB
    volumes:
      - work:/data

volumes:
  work:
```

```sh
docker compose up -d
```

Open `http://localhost:6767`.

## Run locally

Requires Go 1.25+, `ffmpeg`/`ffprobe` (for file conversion), and optionally `yt-dlp` + a JS runtime such as Deno or Node (for links).

```sh
go run .
```

## Configuration

| Variable | Default | Description |
| --- | --- | --- |
| `PRISM_PORT` | `6767` | Port to listen on |
| `PRISM_WORKDIR` | `$TMPDIR/prism` | Directory for temporary job files (`/data` in Docker) |
| `PRISM_WORKERS` | `3` | Concurrent conversions / downloads |
| `PRISM_TTL` | `1h` | How long finished files are kept before cleanup |
| `PRISM_MAX_UPLOAD` | `2GB` | Maximum upload size |
| `PRISM_YTDLP_UPDATE` | `false` | Daily `yt-dlp --update` (`true` in Docker) |
