#!/usr/bin/env bash
# Finding 3, tarball path (still open in v1.2.0): a failed load of a local tarball leaks its decompressed copy. No registry needed.
set -uo pipefail
ZARF=${ZARF:?}; W=$(mktemp -d); trap 'rm -rf "$W"' EXIT; cd "$W"
for k in a b; do mkdir $k; docker run --rm -u "$(id -u)" -e COSIGN_PASSWORD=pw -v "$PWD/$k:/k" -w /k ghcr.io/sigstore/cosign/cosign:v2.6.1 generate-key-pair >/dev/null 2>&1; done
mkdir pkg tmp; head -c 5M /dev/urandom >pkg/data.bin
cat >pkg/zarf.yaml <<Y
kind: ZarfPackageConfig
metadata: {name: leak, version: 0.0.1, architecture: amd64}
components: [{name: core, required: true, files: [{source: data.bin, target: /tmp/x}]}]
Y
$ZARF package create pkg -o . --confirm --skip-sbom --signing-key a/cosign.key --signing-key-pass pw -l error >/dev/null 2>&1
for i in 1 2 3; do $ZARF package verify zarf-package-leak-amd64-0.0.1.tar.zst --key b/cosign.pub --tmpdir "$PWD/tmp" -l error >/dev/null 2>&1 && echo "unexpected success"; done
N=$(find tmp -mindepth 1 -maxdepth 1 | wc -l); echo "after 3 failed tarball verifies: $N leftover dirs, $(du -sh tmp | cut -f1)"
[ "$N" -ge 3 ]
