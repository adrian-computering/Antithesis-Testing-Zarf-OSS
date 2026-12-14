#!/usr/bin/env bash
# Finding 3: every failed load of an OCI package leaves the downloaded
# package behind in Zarf's temp directory.
#
# packager.pullOCI creates a temp dir, downloads the package into it, then
# returns early, without removing it, when the download fails or when
# layout.LoadFromDir rejects the package (checksum or signature failure).
# Each failed `zarf package verify|deploy|pull|inspect oci://...` therefore
# leaks a full copy of the package on disk.
#
# Needs: docker, curl, the official zarf v1.1.0 binary as $ZARF.
set -euo pipefail

ZARF=${ZARF:-zarf}
PORT=${PORT:-5056}
REG=localhost:$PORT
WORK=$(mktemp -d)
trap 'docker rm -f zarf-repro-reg3 >/dev/null 2>&1 || true; rm -rf "$WORK"' EXIT
cd "$WORK"

echo "== zarf $($ZARF version)"
docker run -d --rm --name zarf-repro-reg3 -p "$PORT:5000" registry:3 >/dev/null
until curl -sf "http://$REG/v2/" >/dev/null; do sleep 0.2; done

# Two key pairs: the package is signed with A, verified with B.
for k in a b; do
  mkdir "$k"
  docker run --rm -u "$(id -u)" -e COSIGN_PASSWORD=pw -v "$PWD/$k:/k" -w /k \
    ghcr.io/sigstore/cosign/cosign:v2.6.1 generate-key-pair >/dev/null 2>&1
done

# A package with a 5 MiB file.
mkdir -p pkg
head -c $((5 * 1024 * 1024)) /dev/urandom >pkg/data.bin
cat >pkg/zarf.yaml <<'EOF'
kind: ZarfPackageConfig
metadata:
  name: leak
  version: 0.0.1
  architecture: amd64
components:
  - name: core
    required: true
    files:
      - source: data.bin
        target: /tmp/leak/data.bin
EOF
$ZARF package create pkg -o . --confirm --skip-sbom --signing-key a/cosign.key --signing-key-pass pw -l error
$ZARF package publish zarf-package-leak-amd64-0.0.1.tar.zst "oci://$REG/pkgs" --plain-http -l error

mkdir tmp
echo "== a successful verify leaves the temp dir empty:"
$ZARF package verify "oci://$REG/pkgs/leak:0.0.1" --key a/cosign.pub --plain-http --tmpdir "$PWD/tmp" -l error >/dev/null 2>&1
echo "   tmp: $(du -sh tmp | cut -f1)"

echo "== 5 mirror-resources runs with the wrong key (each fails, as it should):"
mkdir out
for i in 1 2 3 4 5; do
  $ZARF package mirror-resources "oci://$REG/pkgs/leak:0.0.1" --registry-url "$REG" --verify=always --key b/cosign.pub --plain-http --tmpdir "$PWD/tmp" --confirm -l error >/dev/null 2>&1 &&
    echo "   unexpected success" || true
done
LEFT=$(find tmp -mindepth 1 -maxdepth 1 -type d | wc -l)
echo "   tmp: $(du -sh tmp | cut -f1) in $LEFT leftover directories:"
find tmp -type f -size +1M | sed 's/^/     /' | head
if [ "$LEFT" -ge 5 ]; then
  echo "RESULT: each failed load leaked its downloaded package"
  exit 0
fi
echo "RESULT: no leak"
exit 1
