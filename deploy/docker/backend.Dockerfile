# syntax=docker/dockerfile:1.7
# Build from the backend module directory as build context:
#   docker build -f deploy/docker/backend.Dockerfile -t ones-backend:local .
# Base images are pinned to exact multi-arch OCI manifest index digests. The builder matches go.mod.

ARG GO_IMAGE=golang:1.26.12-alpine3.24@sha256:f473c015711368d851c672cbbffac9492ca04923772cac4ca142e41a1c18f183
ARG ALPINE_IMAGE=alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2

FROM ${GO_IMAGE} AS builder

ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
# Build a single role per image. The default keeps the existing ones CLI.
ARG ASTER_COMMAND=server
RUN CGO_ENABLED=0 GOOS=linux go build -mod=readonly -trimpath -ldflags="-s -w" -o /out/ones "./cmd/${ASTER_COMMAND}"

FROM ${ALPINE_IMAGE} AS runtime

RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -g 10001 -S ones \
    && adduser -u 10001 -S -G ones -H -s /sbin/nologin ones

COPY --from=builder /out/ones /usr/local/bin/ones

USER 10001:10001
EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/ones"]
CMD ["serve"]
