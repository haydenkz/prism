# syntax=docker/dockerfile:1
ARG TARGETARCH

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod main.go ./
COPY internal ./internal
COPY templates ./templates
COPY static ./static
# No third-party modules, so this needs no network.
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /prism .

# yt-dlp's self-contained build, one stage per CPU architecture.
FROM scratch AS ytdlp-amd64
ADD --chmod=755 https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp_linux /yt-dlp
FROM scratch AS ytdlp-arm64
ADD --chmod=755 https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp_linux_aarch64 /yt-dlp
FROM ytdlp-${TARGETARCH} AS ytdlp

FROM debian:trixie-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ffmpeg ca-certificates \
 && rm -rf /var/lib/apt/lists/* \
 && useradd --system --create-home --uid 10001 prism \
 && install -d -o prism -g prism /data /opt/prism/bin

# YouTube needs a JavaScript runtime; yt-dlp looks for Deno.
COPY --from=denoland/deno:bin /deno /usr/local/bin/deno
# Owned by the app user so yt-dlp can update itself in place.
COPY --from=ytdlp --chown=prism:prism /yt-dlp /opt/prism/bin/yt-dlp
COPY --from=build /prism /usr/local/bin/prism

USER prism
ENV PATH=/opt/prism/bin:$PATH \
    PRISM_PORT=6767 \
    PRISM_WORKDIR=/data \
    PRISM_YTDLP_UPDATE=true
VOLUME /data
EXPOSE 6767
ENTRYPOINT ["prism"]
