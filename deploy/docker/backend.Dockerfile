# syntax=docker/dockerfile:1.7
# Build from the backend module directory as build context:
#   docker build -f deploy/docker/backend.Dockerfile -t ones-backend:local backend
# Base images are pinned to exact multi-arch OCI manifest index digests matching go.mod (go 1.25.0).

ARG GO_IMAGE=golang:1.25.0-alpine3.21@sha256:c8e1680f8002c64ddfba276a3c1f763097cb182402673143a89dcca4c107cf17
ARG ALPINE_IMAGE=alpine:3.21@sha256:bc21487101ae47172509130ee1092cc273a831968d64b617776d1f69c81e42ab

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
