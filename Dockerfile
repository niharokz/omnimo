#
#       ███╗   ██╗██╗██╗  ██╗ █████╗ ██████╗ ███████╗
#       ████╗  ██║██║██║  ██║██╔══██╗██╔══██╗██╔════╝
#       ██╔██╗ ██║██║███████║███████║██████╔╝███████╗
#       ██║╚██╗██║██║██╔══██║██╔══██║██╔══██╗╚════██║
#       ██║ ╚████║██║██║  ██║██║  ██║██║  ██║███████║
#       ╚═╝  ╚═══╝╚═╝╚═╝  ╚═╝╚═╝  ╚═╝╚═╝  ╚═╝╚══════╝
#       DRAFTED BY [https://nih.ar] ON 06-10-2026
#       SOURCE [Dockerfile] LAST MODIFIED ON 27-12-2026
#

# --- build stage -----------------------------------------------------------
# Go only patches its two newest releases: keep this on a supported one.
FROM golang:1.26-alpine AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/omnimo ./cmd/omnimo

# --- runtime stage -----------------------------------------------------------
# Nothing to install: Omnimo downloads nothing itself (/download goes to
# Trove). Alpine's CA bundle covers the Telegram and online-AI HTTPS calls.
FROM alpine:3.23

WORKDIR /app
COPY --from=build /out/omnimo /app/omnimo

# Never root. docker-compose.yml overrides this with PUID:PGID from .env so
# files written to the data folder belong to you on the host.
USER 1000:1000

ENTRYPOINT ["/app/omnimo"]
CMD ["serve"]
