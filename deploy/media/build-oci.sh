#!/usr/bin/env bash
# Ubuntu 24.04 build host. The same single-platform OCI layout feeds CI and delivery.
set -euo pipefail
export PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C
[[ $# == 1 && ! -e $1 ]] || { echo "usage: bash $0 NEW_LAYOUT" >&2; exit 2; }
layout=$(realpath -m -- "$1")
here=$(cd -- "$(dirname -- "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
cd "$work"
{
    # SHA-256 of the release verified with key FCF986EA15E6E293A5644F10B4322F04D67658D8.
    curl --fail --location --retry 3 --proto '=https' \
        https://ffmpeg.org/releases/ffmpeg-8.1.4.tar.xz -o ffmpeg.tar.xz
    echo '8155bdaf6640bfcec206d543a152832d1737a225eb64edf7d9e4f912f0f04bac  ffmpeg.tar.xz' | sha256sum -c -
    tar -xf ffmpeg.tar.xz
    cd ffmpeg-8.1.4
    ./configure --disable-everything --disable-autodetect --disable-network --disable-doc \
        --disable-debug --disable-ffplay --disable-avdevice --enable-gpl --enable-libx264 --enable-zlib \
        --enable-protocol=fd,file --enable-demuxer=mov,matroska,aac,mp3,wav \
        --enable-muxer=mp4,image2pipe --enable-encoder=libx264,aac,png \
        --enable-decoder=h264,hevc,mpeg4,vp8,vp9,aac,mp3float,opus,vorbis,pcm_s16le,pcm_s24le,pcm_s32le,pcm_f32le,pcm_u8 \
        --enable-parser=h264,hevc,mpeg4video,vp8,vp9,aac,mpegaudio,opus,vorbis \
        --enable-filter=scale,setsar,setpts,transpose,hflip,vflip,format,aformat,aresample
    make -s -j"$(nproc)" ffmpeg ffprobe

    # Inspect only trusted build products and distribution packages.
    python3 -I - "$work/tree" <<'PY'
import re, shutil, subprocess, sys, sysconfig
from pathlib import Path
from PIL import Image

tree = Path(sys.argv[1])
def copy(src, dest=None):
    target = tree / str(dest or src).lstrip("/")
    if target.exists():
        return
    target.parent.mkdir(parents=True, exist_ok=True)
    shutil.copyfile(src, target)
    target.chmod(0o755 if Path(src).stat().st_mode & 0o111 else 0o644)
    if dest or str(src).endswith(".so"):
        output = subprocess.check_output(["ldd", str(src)], text=True)
        if "not found" in output:
            sys.exit(f"missing library for {src}")
        for lib in re.findall(r"\s(/[^\s]+)\s+\(", output):
            copy(lib)

for binary in ("ffmpeg", "ffprobe", "/usr/bin/python3", "/usr/bin/pdfinfo", "/usr/bin/pdftoppm", "/usr/bin/qpdf"):
    copy(Path(binary).absolute(), "/usr/bin/" + Path(binary).name)
for root in (Path(sysconfig.get_path("stdlib")), Path(Image.__file__).parent):
    for path in root.rglob("*"):
        if path.is_file() and not path.is_symlink() and path.suffix in {".py", ".so"}:
            copy(path)
for path in Path("/usr/share/fonts/truetype/dejavu").glob("*.ttf"):
    copy(path)
PY
    cd "$work"
    mkdir -p tree/etc/fonts
    echo '<fontconfig><dir>/usr/share/fonts</dir><cachedir>/tmp</cachedir></fontconfig>' >tree/etc/fonts/fonts.conf
    install -D -m 0755 "$here/aster-media" tree/usr/local/bin/aster-media
    umoci init --layout "$layout"
    umoci new --image "$layout:media"
    tar --owner=0 --group=0 -C tree -cf layer.tar .
    umoci raw add-layer --image "$layout:media" layer.tar
} >&2
skopeo inspect --raw "oci:$layout:media" | sha256sum | cut -d' ' -f1
