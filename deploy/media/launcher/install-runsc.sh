#!/usr/bin/env bash
# Run as root on Linux amd64 with curl, GNU tar, zstd and coreutils.
# https://gvisor.dev/docs/user_guide/install/#point-release
set -euo pipefail

if [[ $EUID != 0 || $(uname -s) != Linux || $(uname -m) != x86_64 ]]; then
  echo "runsc installation requires root on Linux amd64" >&2
  exit 1
fi

version=20261207.3
sha512=0cc9a088a613570655f801da5c6ca259d3c9581fa58bc2c52d50e058e5f50807e00a3ba3e5bdd9337e988363e569c8fe042256f220160c3d5a6bb81fd50a6f93
stage=$(mktemp -d)
trap 'rm -rf -- "$stage"' EXIT
cd "$stage"

curl --proto '=https' -fsSL --retry 3 --max-time 180 \
  "https://storage.googleapis.com/gvisor/releases/release/$version/x86_64/gvisor.tar.zstd" \
  -o gvisor.tar.zstd
printf '%s  gvisor.tar.zstd\n' "$sha512" | sha512sum --check --strict
tar --zstd -xf gvisor.tar.zstd

# runsc locates its sentry and helpers next to its own executable.
bin=/usr/local/bin
install -d -m 0755 "$bin/gvisor-bin"
install -m 0755 gvisor-bin/* "$bin/gvisor-bin/"
install -m 0755 runsc containerd-shim-runsc-v1 "$bin/"
"$bin/runsc" --version
