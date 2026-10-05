# --- build stage -----------------------------------------------------------
FROM golang:1.23-alpine AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /out/omnimo ./cmd/omnimo

# --- runtime stage -----------------------------------------------------------
FROM alpine:3.20

# ffmpeg      — yt-dlp needs it to merge separate video+audio streams, and
#               for --audio/-a's audio extraction
# transmission-cli — torrent/magnet downloads
# python3/py3-pip — yt-dlp itself ships as a pip package
#
# Note: direct-file downloads no longer shell out to wget — see
# internal/download/native.go's resumable net/http downloader — so wget
# isn't installed here any more.
RUN apk add --no-cache ffmpeg transmission-cli python3 py3-pip \
    && pip install --no-cache-dir --break-system-packages yt-dlp

WORKDIR /app
COPY --from=build /out/omnimo /app/omnimo

ENTRYPOINT ["/app/omnimo"]
CMD ["serve"]
