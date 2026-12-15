#!/bin/sh
# Install only the pinned, publicly available module into a disposable directory.
# The server authorization digest also has to match before any gateway code runs.
set -eu
cd "$(dirname "$0")/../.."
dest=${1:?expected empty destination}
mkdir -p "$dest"
dest=$(cd "$dest" && pwd)
test -z "$(ls -A "$dest")" || { echo "expected empty destination" >&2; exit 1; }
read -r revision digest < deploy/docker/gateway.lock
printf '%s\n' "$revision" | grep -Eq '^[0-9a-f]{40}$'
printf '%s\n' "$digest" | grep -Eq '^[0-9a-f]{64}$'
url="https://codeload.github.com/AsterLabsHQ/aster-gateway/tar.gz/$revision"
archive="$dest/source.tar.gz"
if command -v curl >/dev/null; then
    curl -fsSL --retry 3 "$url" -o "$archive"
else
    wget -q -O "$archive" "$url"
fi
printf '%s  %s\n' "$digest" "$archive" | sha256sum -c -
tar -xzf "$archive" -C "$dest" --strip-components=1 "aster-gateway-$revision/kratos"
rm "$archive"
routes=$(cat api/gateway.sha256)
contract=$(sed -n 's/^  "commit": "\([0-9a-f]*\)",$/\1/p' tools/protogen/snapshot.json)
cd "$dest/kratos"
printf '%s\n' "$contract" | grep -Eq '^[0-9a-f]{40}$'
grep -Fxq "# Approved contract revision $contract" contracts.version
printf '%s  internal/server/gateway/routes_gen.go\n' "$routes" | sha256sum -c -
sha256sum -c contracts.sha256
