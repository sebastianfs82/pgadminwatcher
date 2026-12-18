# ── build stage ──────────────────────────────────────────────────────────────
FROM golang:1.25-alpine AS builder

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" \
    -o pgadminwatcher ./cmd/pgadminwatcher

# ── runtime stage ─────────────────────────────────────────────────────────────
FROM alpine:3.20

# ca-certificates is required for HTTPS calls to the pgAdmin API.
RUN apk --no-cache add ca-certificates

WORKDIR /app
COPY --from=builder /app/pgadminwatcher .

ENTRYPOINT ["/app/pgadminwatcher"]
