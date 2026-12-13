#!/usr/bin/env bash
# 仅在 CI 的 Linux runner 上运行，本地开发不需要此脚本。
set -euo pipefail

repo=ghcr.io/asterlabshq/aster-server-contract
work="$RUNNER_TEMP/contract"
mkdir "$work"
pack="$work/contractpack"
oasdiff="$work/oasdiff"
revision=$(git rev-parse HEAD)
created=$(date -u -d "@$(git show -s --format=%ct HEAD)" +%FT%TZ)
[[ "$revision" == "$GITHUB_SHA" ]]

curl -fsSL --retry 3 -o "$work/oasdiff.tar.gz" \
  https://github.com/oasdiff/oasdiff/releases/download/v1.43.0/oasdiff_1.43.0_linux_amd64.tar.gz
echo "bbea2c3c731e5f68fca65d459a239cc8cd55b2e9a0b67322c001c0c2d1ffb4c5  $work/oasdiff.tar.gz" | sha256sum -c -
tar -xzf "$work/oasdiff.tar.gz" -C "$work" oasdiff
go build -mod=readonly -o "$pack" ./cmd/contractpack

pull_verified() {
  [[ "$1" =~ ^sha256:[a-f0-9]{64}$ ]]
  oras pull "$repo@$1" --output "$2"
  "$pack" -verify "$2"
}

args=(-root . -commit "$revision" -committed-at "$created" -oras-version 1.4.0 -oasdiff-version 1.43.0)
previous=
replay=
# Keep the GET bytes intact. Only the explicitly confirmed 404 can skip pull.
token=$(curl -fsS -u "$GITHUB_ACTOR:$GH_TOKEN" \
  'https://ghcr.io/token?service=ghcr.io&scope=repository:asterlabshq/aster-server-contract:pull' |
  jq -s -e -r 'select(length == 1) | .[0] | select(type == "object") |
    .token | select(type == "string" and length > 0)')
[[ -n "$token" ]]
status=$(curl -sS -o "$work/response" -w '%{http_code}' \
  -H "Authorization: Bearer $token" \
  -H 'Accept: application/vnd.oci.image.manifest.v1+json' \
  'https://ghcr.io/v2/asterlabshq/aster-server-contract/manifests/master')
unset token
if [[ "$status" == 404 ]]; then
  jq -s -e 'length == 1 and (.[0] | type == "object" and
    (.errors | type == "array" and length > 0 and
      all(.[]; .code == "MANIFEST_UNKNOWN" or .code == "NAME_UNKNOWN")))' "$work/response" >/dev/null
fi
digest=$("$pack" resolve-master "$status" <"$work/response")
if [[ "$digest" == missing ]]; then
  echo "GHCR confirmed that master does not exist."
  digest=
else
  pull_verified "$digest" "$work/master"
  previous="$work/master"
  if [[ "$GITHUB_EVENT_NAME" == push ]]; then
    last=$(jq -er .commit "$previous/manifest.json")
    git merge-base --is-ancestor "$last" "$revision"
    # A retry after a successful push must reproduce the original parent.
    if [[ "$last" == "$revision" ]]; then
      replay=$digest
      digest=$(jq -r '.previousDigest // empty' "$previous/manifest.json")
      previous=
      if [[ -n "$digest" ]]; then
        previous="$work/parent"
        pull_verified "$digest" "$previous"
      fi
    fi
  fi
fi

changelog() {
  "$oasdiff" changelog "$1" "$2" --format json --level INFO >"$3"
}

# Bare filenames become the layer titles. No tar headers or filesystem times.
write_layout() (
  cd "$1"
  oras push --image-spec v1.1 --artifact-type application/vnd.asterlabs.contract.v1 \
    --annotation "org.opencontainers.image.source=https://github.com/AsterLabsHQ/aster-server" \
    --annotation "org.opencontainers.image.revision=$revision" \
    --annotation "org.opencontainers.image.created=$created" \
    --export-manifest "$PWD.oci.json" --oci-layout "$PWD.layout:contract" \
    manifest.json:application/json openapi.yaml:application/yaml \
    permissions.json:application/json events.json:application/json diff.json:application/json
)

# Check the actual OCI manifest, including the order and titles ORAS emitted.
check_manifest() {
  jq -e --arg revision "$revision" --arg created "$created" '
    .artifactType == "application/vnd.asterlabs.contract.v1" and
    .config.mediaType == "application/vnd.oci.empty.v1+json" and
    .config.size == 2 and
    .annotations["org.opencontainers.image.source"] == "https://github.com/AsterLabsHQ/aster-server" and
    .annotations["org.opencontainers.image.revision"] == $revision and
    .annotations["org.opencontainers.image.created"] == $created and
    [.layers[].annotations["org.opencontainers.image.title"]] ==
      ["manifest.json","openapi.yaml","permissions.json","events.json","diff.json"] and
    [.layers[].mediaType] == ["application/json","application/yaml","application/json","application/json","application/json"]
  ' "$1.oci.json" >/dev/null
  manifest_digest="sha256:$(sha256sum "$1.oci.json" | cut -d' ' -f1)"
  [[ "$manifest_digest" =~ ^sha256:[0-9a-f]{64}$ ]]
}

build_layout() {
  local dir=$1
  local inputs=("${args[@]}")
  if [[ -n "$previous" ]]; then
    changelog "$previous/openapi.yaml" api/openapi.yaml "$dir.http.json"
    inputs+=(-previous "$previous" -previous-digest "$digest" -oasdiff "$dir.http.json")
  fi
  "$pack" "${inputs[@]}" -out "$dir"
  "$pack" -verify "$dir"
  write_layout "$dir"
  check_manifest "$dir"
  [[ "$(oras resolve --oci-layout "$dir.layout:contract")" == "$manifest_digest" ]]
}

case "$GITHUB_EVENT_NAME" in
  pull_request)
    build_layout "$work/first"
    first=$manifest_digest
    build_layout "$work/second"
    [[ "$first" == "$manifest_digest" ]]
    echo "Reproduced $first"

    report="$work/first/diff.json"
    base=$digest
    if [[ -z "$previous" ]]; then
      base=$(git merge-base "$BASE_SHA" "$HEAD_SHA")
      git show "$base:api/openapi.yaml" >"$work/base.yaml"
      changelog "$work/base.yaml" api/openapi.yaml "$work/http.json"
      "$pack" -report-http "$work/http.json" >"$work/summary.json"
      report="$work/summary.json"
    fi
    {
      printf '## 契约变更\n\n对比基线 "%s"\n\n' "$base"
      jq -r 'def section($name; $items):
        "### \($name)（\($items | length)）\n",
        ($items[] | "    " + tojson), "";
        section("破坏性变更"; .breaking), section("全部变更"; .changes)' "$report"
    } >>"$GITHUB_STEP_SUMMARY"

    # Exercise a known breaking response change even on a no-op PR.
    cat >"$work/before.yaml" <<'YAML'
openapi: 3.1.0
info: {title: Probe, version: "1"}
paths:
  /probe:
    get:
      operationId: probe
      responses:
        "200":
          description: ok
          content:
            application/json:
              schema:
                type: object
                properties:
                  id: {type: string}
YAML
    sed 's/id: {type: string}/id: {type: integer}/' "$work/before.yaml" >"$work/after.yaml"
    changelog "$work/before.yaml" "$work/after.yaml" "$work/probe.json"
    "$pack" -report-http "$work/probe.json" | jq -e '
      .changes as $changes | any(.breaking[];
        .category == "http" and .path == "GET /probe" and .operationId == "probe" and
        .kind == "response-property-type-changed" and
        (. as $item | any($changes[]; . == $item)))'
    ;;
  push)
    [[ "$GITHUB_REF" == refs/heads/master ]]
    build_layout "$work/release"
    if [[ -n "$replay" ]]; then
      [[ "$manifest_digest" == "$replay" ]]
    fi
    echo "digest=$manifest_digest" >>"$GITHUB_OUTPUT"
    ;;
  *) exit 1 ;;
esac
