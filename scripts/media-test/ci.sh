#!/usr/bin/env bash
# Use the production launcher on a disposable Ubuntu VM.
set -euo pipefail
tmp=$(mktemp -d)
export MEDIA_TEST_DIR="$tmp"
trap 'sudo journalctl -u aster-media --no-pager -n 80; sudo systemctl stop aster-media || true; rm -rf -- "$tmp"' EXIT
sudo bash deploy/media/launcher/install-runsc.sh
go -C deploy/media/launcher build -mod=readonly -trimpath -o "$tmp/launcher" .
sudo apt-get update -qq
sudo apt-get install -y --no-install-recommends ca-certificates skopeo umoci python3 python3-pil ffmpeg \
 poppler-utils fonts-dejavu-core util-linux gcc make nasm pkg-config libx264-dev zlib1g-dev xz-utils curl libc6-dev qpdf
bash scripts/media-test/fixtures.sh "$tmp/samples"
digest=$(sudo bash scripts/media-test/rootfs.sh)
[[ "$digest" =~ ^[a-f0-9]{64}$ ]]
cd "$tmp"
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 \
  -subj /CN=ci -out coordinator-ca.crt -keyout ca.key
for name in server coordinator; do
  openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj /CN="$name" \
    -keyout "$name.key" -out "$name.csr"
  if [[ $name == server ]]; then
    printf 'subjectAltName=IP:127.0.0.1\nextendedKeyUsage=serverAuth\n' >ext
  else
    printf 'subjectAltName=DNS:%s.media.internal\nextendedKeyUsage=clientAuth\n' "$name" >ext
  fi
  openssl x509 -req -in "$name.csr" -CA coordinator-ca.crt -CAkey ca.key \
    -CAcreateserial -out "$name.crt" -days 1 -extfile ext
done
cd - >/dev/null
jq --arg d "$digest" '.Recipes={"preview-v1":$d}' deploy/media/launcher/launcher.example.json >"$tmp/launcher.json"
sudo install -d -m 0700 /etc/aster-media
sudo install -m 0600 "$tmp"/{server.key,server.crt,coordinator-ca.crt,launcher.json} /etc/aster-media/
sudo install -m 0755 "$tmp/launcher" /usr/local/sbin/aster-media-launcher
sudo install -m 0644 deploy/media/launcher/aster-media.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl start aster-media
curl --retry 6 --retry-delay 1 --retry-connrefused --silent --show-error \
 --cacert "$tmp/coordinator-ca.crt" --cert "$tmp/coordinator.crt" --key "$tmp/coordinator.key" https://127.0.0.1:9443/
go test -mod=readonly -tags media_sandbox -count=1 -v ./internal/data/media
