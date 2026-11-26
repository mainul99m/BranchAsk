# Stage 1: Build static Go binary (no CGO)
FROM golang:1.23-alpine AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/branchask ./cmd/server

# Stage 2: Minimal runtime image
FROM alpine:3.20

RUN apk add --no-cache ca-certificates \
    && addgroup -S appuser && adduser -S -G appuser appuser \
    && mkdir -p /data \
    && chown appuser:appuser /data

COPY --from=builder /out/branchask /usr/local/bin/branchask

USER appuser
EXPOSE 8080
VOLUME ["/data"]

ENTRYPOINT ["/usr/local/bin/branchask"]
