# --- build stage -----------------------------------------------------------
FROM golang:1.23-alpine AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/omnimo ./cmd/omnimo

# --- runtime stage -----------------------------------------------------------
# Nothing to install: Omnimo downloads nothing itself (/download goes to
# Trove). Alpine's CA bundle covers the Telegram and online-AI HTTPS calls.
FROM alpine:3.20

WORKDIR /app
COPY --from=build /out/omnimo /app/omnimo

ENTRYPOINT ["/app/omnimo"]
CMD ["serve"]
