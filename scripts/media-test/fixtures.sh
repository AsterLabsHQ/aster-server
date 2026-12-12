#!/usr/bin/env bash
# Produce only synthetic inputs. Decoding tests always go through the media launcher.
set -euo pipefail
export PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C
[[ $# == 1 ]] || { echo "usage: bash $0 DIRECTORY" >&2; exit 2; }
mkdir -p -- "$1"
cd -- "$1"

encode() {
    ffmpeg -hide_banner -nostdin -v error -n -filter_threads 1 -f lavfi -i "$@"
}
pattern=testsrc2=size=320x180:rate=24:duration=3
encode "$pattern" -frames:v 1 -threads 1 image.png
encode 'sine=frequency=440:duration=1:sample_rate=48000' -c:a pcm_s16le audio.wav
encode "$pattern" -f lavfi -i 'sine=duration=3' -c:a aac -c:v libx264 -threads 2 \
    -g 24 -timecode 00:00:00:00 cfr.mp4
# 72 frames at 24 Hz with a gap of 3 ticks after frame 12, B frames retained.
encode "$pattern" -vf 'setpts=N+3*gte(N\,12)' -fps_mode passthrough -c:v libx264 \
    -threads 2 -g 24 vfr.mp4
# Keep every encoded packet, but present frames 13 and 14 at exactly the same instant.
ffmpeg -v error -nostdin -n -i cfr.mp4 -map 0:v:0 -c copy \
    -bsf:v 'setts=pts=if(eq(PTS\,12*DURATION)\,PTS+DURATION\,PTS)' bad-pts.mp4
encode "$pattern" -c:v libvpx-vp9 -threads 2 -deadline realtime webm.webm
encode 'sine=duration=1' -c:a libmp3lame audio.mp3
encode 'sine=duration=1' -c:a aac -f adts audio.aac

python3 -I - <<'PY'
import struct, zlib
from pathlib import Path
from PIL import Image

with Image.open("image.png") as image:
    tags = Image.Exif()
    tags[274] = 6
    image.save("rotated.jpg", exif=tags.tobytes())
    image.save("image.webp")
Path("playlist").write_bytes(b"#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=80000\nhttps://example.invalid/chunk\n")
Path("concat").write_bytes(b"ffconcat version 1.0\nfile /input/source\n")
Path("broken.mp4").write_bytes(Path("cfr.mp4").read_bytes()[:48])
Path("external.mp4").write_bytes(Path("cfr.mp4").read_bytes().replace(b"url \0\0\0\1", b"url \0\0\0\0"))

def chunk(tag, data):
    return struct.pack(">I", len(data)) + tag + data + struct.pack(">I", zlib.crc32(tag + data))

def png(name, width, height, data):
    header = struct.pack(">IIBBBBB", width, height, 8, 0, 0, 0, 0)
    Path(name).write_bytes(b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", header) +
                           chunk(b"IDAT", data) + chunk(b"IEND", b""))

png("huge.png", 2147483647, 2147483647, b"")
# 45 MB of actual scanlines encoded in less than 50 KB.
png("bomb.png", 9000, 5000, zlib.compress(bytes(9001 * 5000)))

def pdf(name, action):
    doc = b"%PDF-1.4\n"
    xref = b"0000000000 65535 f \n"
    page = b"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 320 180] /Resources <<>> /Contents 5 0 R >>"
    draw = b"0.2 0.5 0.9 rg 50 50 180 80 re f\n"
    objects = [b"<< /Type /Catalog /Pages 2 0 R " + action + b">>",
               b"<< /Type /Pages /Count 2 /Kids [3 0 R 4 0 R] >>", page, page,
               b"<< /Length %d >>\nstream\n" % len(draw) + draw + b"endstream"]
    for i, obj in enumerate(objects, 1):
        xref += b"%010d 00000 n \n" % len(doc)
        doc += b"%d 0 obj\n" % i + obj + b"\nendobj\n"
    Path(name).write_bytes(doc + b"xref\n0 6\n" + xref +
                           b"trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n" % len(doc))

pdf("document.pdf", b"")
pdf("external.pdf", b"/OpenAction << /S /URI /URI (https://example.invalid/a) >>")
PY
