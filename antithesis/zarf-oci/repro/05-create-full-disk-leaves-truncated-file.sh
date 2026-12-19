#!/usr/bin/env bash
# Finding 5: `zarf package create` onto a full filesystem exits non-zero but leaves a truncated
# package under the final name. Exit 0 = reproduced.
set -uo pipefail
ZARF=${ZARF:?}; W=$(mktemp -d); trap 'rm -rf "$W"' EXIT
mkdir -p "$W/pkg"; head -c 8M /dev/urandom >"$W/pkg/data.bin"
cat >"$W/pkg/zarf.yaml" <<Y
kind: ZarfPackageConfig
metadata: {name: big, version: 0.0.1, architecture: amd64}
components: [{name: core, required: true, files: [{source: data.bin, target: /tmp/x}]}]
Y
docker run --rm -v "$ZARF:/zarf:ro" -v "$W/pkg:/pkg:ro" --tmpfs /out:size=4m debian:stable-slim sh -c '
  /zarf package create /pkg -o /out --confirm --skip-sbom -l error >/dev/null 2>&1; echo "create exit $?"
  ls -l /out
  f=$(ls /out/*.tar.zst 2>/dev/null) || { echo "no output file"; exit 1; }
  /zarf package inspect definition "$f" -l error >/dev/null 2>&1 && { echo "inspect ok"; exit 1; } || echo "inspect of leftover file fails"
'
