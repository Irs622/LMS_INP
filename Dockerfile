# Multi-stage Dockerfile for deploying INPARTNER LMS (e.g. Render preview/demo).
# Relies on committed templ (*_templ.go) and minified CSS (web/static/css/app.css)
# embedded directly into the Go binary via web/embed.go.

FROM golang:1.26-alpine AS builder
WORKDIR /src

RUN apk add --no-cache ca-certificates tzdata

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG VERSION=render-preview
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags "-s -w -X inpartner-lms/internal/buildinfo.Version=${VERSION}" -o /out/server ./cmd/server \
 && CGO_ENABLED=0 GOOS=linux go build -ldflags "-s -w" -o /out/migrate ./cmd/migrate \
 && CGO_ENABLED=0 GOOS=linux go build -ldflags "-s -w" -o /out/seed ./cmd/seed

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata

WORKDIR /app
COPY --from=builder /out/server /app/server
COPY --from=builder /out/migrate /app/migrate
COPY --from=builder /out/seed /app/seed

# Non-root user for runtime safety
RUN adduser -D -H -u 10001 appuser \
 && mkdir -p /tmp/storage \
 && chown -R appuser:appuser /app /tmp/storage

USER appuser

ENV APP_TIMEZONE=Asia/Jakarta
ENV STORAGE_DIR=/tmp/storage
ENV PORT=10000

EXPOSE 10000

# Ensure APP_ADDR binds to Render's $PORT and STORAGE_DIR exists before start.
# Optional: set RUN_MIGRATIONS_ON_START=true to apply goose migrations on boot.
CMD ["sh", "-c", "mkdir -p \"$STORAGE_DIR\" && export APP_ADDR=\"0.0.0.0:${PORT:-10000}\" && if [ \"$RUN_MIGRATIONS_ON_START\" = \"true\" ]; then /app/migrate up; fi && exec /app/server"]
