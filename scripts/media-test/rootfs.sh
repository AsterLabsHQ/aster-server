#!/usr/bin/env bash
# Disposable Ubuntu CI runner. Use the production OCI layout and the local launcher installer.
set -euo pipefail
[[ $# == 0 && $EUID == 0 ]] || { echo "usage: sudo bash $0" >&2; exit 2; }
here=$(cd -- "$(dirname -- "$0")" && pwd)
# shellcheck source=/dev/null
source "$here/../../deploy/media/launcher/prepare-rootfs.sh"
work=$(mktemp -d /tmp/aster-media-ci.XXXXXXXX)
trap 'rm -rf -- "$work"' EXIT
digest=$(bash "$here/../../deploy/media/build-oci.sh" "$work/layout")
install_rootfs "oci:$work/layout:media" "$digest"
printf '%s\n' "$digest"
