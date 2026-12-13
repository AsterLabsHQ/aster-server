#!/usr/bin/env bash
# Install a pinned, single-platform OCI manifest. Never use image commands or hooks.
set -euo pipefail
export PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C

install_rootfs() (
    set -euo pipefail
    umask 077
    local source=$1 digest=$2 images=/var/lib/aster-media/images stage jail
    [[ $EUID == 0 && $digest =~ ^[0-9a-f]{64}$ ]] || exit 2

    python3 -I - "$images" <<'PY'
import os, stat, sys
from pathlib import Path

p = Path("/")
for part in Path(sys.argv[1]).parts[1:]:
    p /= part
    try:
        p.mkdir(mode=0o755)
        p.chmod(0o755)
    except FileExistsError:
        pass
    s = p.lstat()
    if not stat.S_ISDIR(s.st_mode) or s.st_uid or s.st_mode & 0o022:
        sys.exit(f"unsafe installation directory: {p}")
PY
    exec 9<"$images"
    flock -x 9
    stage=$(mktemp -d "$images/.prepare-XXXXXXXX")
    trap 'rm -rf -- "$stage"' EXIT
    jail=$stage/jail
    mkdir "$jail"
    skopeo copy --src-tls-verify=true --preserve-digests "$source" "oci:$jail/layout:media" >&2

    python3 -I - "$jail/layout" "$digest" <<'PY'
import hashlib, json, platform, re, sys
from pathlib import Path

layout = Path(sys.argv[1])
def verify(desc, allowed):
    digest = desc["digest"]
    if not re.fullmatch(r"sha256:[a-f0-9]{64}", digest) or desc["mediaType"] not in allowed:
        sys.exit("unsupported OCI descriptor")
    blob = layout / "blobs" / "sha256" / digest[7:]
    if "urls" in desc or "data" in desc or blob.stat().st_size != desc["size"]:
        sys.exit("expected an exact local OCI blob")
    with blob.open("rb") as f:
        if hashlib.file_digest(f, "sha256").hexdigest() != digest[7:]:
            sys.exit("corrupt OCI blob")
    return blob

descriptor, = json.loads((layout / "index.json").read_bytes())["manifests"]
if descriptor["digest"] != "sha256:" + sys.argv[2]:
    sys.exit("expected the pinned platform manifest, not an image index")
manifest = json.loads(verify(descriptor, {"application/vnd.oci.image.manifest.v1+json"}).read_bytes())
config = json.loads(verify(manifest["config"], {"application/vnd.oci.image.config.v1+json"}).read_bytes())
arch = {"x86_64": "amd64", "aarch64": "arm64"}[platform.machine()]
if config["os"] != "linux" or config["architecture"] != arch or manifest["schemaVersion"] != 2:
    sys.exit("wrong platform or manifest schema")
for layer in manifest["layers"]:
    verify(layer, {"application/vnd.oci.image.layer.v1.tar", "application/vnd.oci.image.layer.v1.tar+gzip"})
PY

    # Give the extractor only its trusted executable, runtime libraries and OCI blobs.
    # The private staging parent is inaccessible even to other processes of uid 65534.
    cp --parents /usr/bin/umoci "$jail"
    local libraries
    libraries=$(ldd /usr/bin/umoci 2>&1) || [[ $libraries == *"not a dynamic executable"* ]]
    awk '{for (i=1; i<=NF; i++) if ($i ~ /^\//) print $i}' <<<"$libraries" |
        while read -r lib; do cp -L --parents "$lib" "$jail"; done
    chmod -R a+rX "$jail"
    install -d -m 0700 -o 65534 -g 65534 "$jail/scratch"
    env -i PATH="$PATH" TMPDIR=/scratch chroot --userspec=65534:65534 --groups=65534 "$jail" \
        /usr/bin/umoci raw unpack --rootless --image /layout:media /scratch/rootfs 9<&- >&2

    python3 -I - "$jail/scratch" "$images/$digest" <<'PY'
import os, stat, sys
from pathlib import Path

stage, destination = map(Path, sys.argv[1:])
root = stage / "rootfs"
def real_dir(p):
    if not stat.S_ISDIR(p.lstat().st_mode):
        sys.exit(f"expected real directory: {p}")

real_dir(stage)
real_dir(root)
for name in ("input", "output", "tmp", "dev", "proc", "sys"):
    p = root / name
    try:
        p.mkdir()
    except FileExistsError:
        pass
    real_dir(p)
for name in ("usr", "usr/local", "usr/local/bin"):
    real_dir(root / name)
entry = root / "usr/local/bin/aster-media"
mode = entry.lstat().st_mode
if not stat.S_ISREG(mode) or not mode & 0o001:
    sys.exit("missing executable /usr/local/bin/aster-media")

def harden(p):
    st = p.lstat()
    if stat.S_ISLNK(st.st_mode):
        os.lchown(p, 0, 0)
        return
    if stat.S_ISDIR(st.st_mode):
        for child in p.iterdir():
            harden(child)
        mode = 0o555
    elif stat.S_ISREG(st.st_mode) and st.st_nlink == 1:
        mode = st.st_mode & 0o555
    else:
        sys.exit(f"unexpected special file or hard link: {p}")
    os.chown(p, 0, 0)
    for attr in os.listxattr(p):
        if attr in ("security.capability", "system.posix_acl_access", "system.posix_acl_default"):
            os.removexattr(p, attr)
    os.chmod(p, mode)

harden(root)
if list(stage.iterdir()) != [root]:
    sys.exit("unexpected files beside rootfs")
os.chown(stage, 0, 0)
os.chmod(stage, 0o555)
if os.path.lexists(destination):
    sys.exit(f"digest already installed: {destination}")
os.rename(stage, destination)
PY
)

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
    host='(localhost|[a-z0-9][a-z0-9.-]*[.][a-z0-9-]+)(:[0-9]{1,5})?'
    path='(/[a-z0-9]+([._-]+[a-z0-9]+)*)+'
    if [[ $# != 1 || ! $1 =~ ^$host$path@sha256:[0-9a-f]{64}$ ]]; then
        echo "usage: sudo bash $0 REGISTRY/IMAGE@sha256:<64 lowercase hex digits>" >&2
        exit 2
    fi
    install_rootfs "docker://$1" "${1##*:}"
fi
