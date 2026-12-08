# syntax=docker/dockerfile:1.7
# Build from the backend module directory as build context:
#   docker build -f deploy/docker/backend.Dockerfile -t ones-backend:local backend
# Base images are pinned to exact multi-arch OCI manifest index digests matching go.mod (go 1.26.11).

ARG GO_IMAGE=golang:1.26.11-alpine3.23@sha256:23f198931d4bd83b4f5a613bd75656257ae8bf832dcbc2db80e1050b5219ca2a
ARG ALPINE_IMAGE=alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2

FROM ${GO_IMAGE} AS builder

ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -mod=readonly -trimpath -ldflags="-s -w" -o /out/ones ./cmd/ones

FROM ${ALPINE_IMAGE} AS runtime

RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -g 10001 -S ones \
    && adduser -u 10001 -S -G ones -H -s /sbin/nologin ones

COPY --from=builder /out/ones /usr/local/bin/ones

USER 10001:10001
EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/ones"]
CMD ["serve"]
