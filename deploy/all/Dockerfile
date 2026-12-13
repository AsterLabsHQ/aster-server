# Local bootstrap tools. Use the same S3 client release as the object server.
FROM docker.io/pgsty/minio:RELEASE.2026-08-04T00-00-00Z@sha256:b6bfe7239bfc83fb90d31612d9704d86039dd714f7904b3f1ad68f211e602372 AS storage
FROM postgres:17-alpine
RUN apk add --no-cache bash openssl curl jq
COPY --from=storage /usr/bin/mc /usr/local/bin/mc
COPY all/prepare.sh postgres/provision-runtime.sql all/credentials.sh all/provision.sh /opt/aster/
WORKDIR /opt/aster
ENTRYPOINT ["bash"]
