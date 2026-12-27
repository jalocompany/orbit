# ---- Builder ----
FROM golang:1.26-alpine AS builder
WORKDIR /app
RUN apk add --no-cache ca-certificates

COPY go.mod go.sum ./
RUN go mod download

ARG VERSION=dev
ARG COMMIT=none

COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=linux go build \
    -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}" \
    -o /app/orbit ./cmd/orbit

# ---- Runtime ----
FROM alpine:3.22
WORKDIR /app
RUN apk add --no-cache ca-certificates && adduser -D -H -u 10001 app
COPY --from=builder /app/orbit ./orbit
USER app
EXPOSE 8080 8081
CMD ["./orbit"]
