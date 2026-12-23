# Build stage
FROM golang:1.26-alpine AS builder
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOFLAGS=-mod=readonly go build -ldflags="-w -s" -o whereis ./cmd/whereis

# Runtime stage
FROM alpine:3.22
RUN apk add --no-cache ca-certificates
WORKDIR /app
COPY --from=builder /app/whereis /app/whereis
RUN adduser -D -u 1000 whereis && mkdir -p /data && chown -R whereis /data
USER whereis
ENV WHEREIS_DB=/data/whereis.db
ENV WHEREIS_ADDR=:8080
EXPOSE 8080
VOLUME ["/data"]
ENTRYPOINT ["/app/whereis"]
