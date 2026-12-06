# Build stage
FROM golang:1.23-alpine AS builder

# Install build dependencies
RUN apk add --no-cache git ca-certificates tzdata

WORKDIR /app

# Copy go mod files
COPY go.mod go.sum ./
RUN go mod download

# Copy source code
COPY . .

# Build identity, reported by /health (deploy.sh passes these; .git is not in the build context).
ARG GIT_SHA=""
ARG BUILD_TIME=""

# Build the binary
RUN CGO_ENABLED=0 GOOS=linux go build -a -installsuffix cgo \
    -ldflags "-X github.com/qa-automation/ai-backend/internal/buildinfo.commit=${GIT_SHA} -X github.com/qa-automation/ai-backend/internal/buildinfo.builtAt=${BUILD_TIME}" \
    -o server ./cmd/server

# Runtime stage
FROM alpine:3.19

# Install runtime dependencies
# git + gh clone and switch product repos in the repo pool (GH_TOKEN comes from env).
RUN apk add --no-cache ca-certificates tzdata git github-cli

WORKDIR /app

# Copy binary from builder
COPY --from=builder /app/server .

# Expose port
EXPOSE 8080

# Health check
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget --no-verbose --tries=1 --spider http://localhost:8080/health || exit 1

# Run the server - env vars will be passed by Cloud Run
CMD ["./server"]