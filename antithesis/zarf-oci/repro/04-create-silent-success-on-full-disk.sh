#!/usr/bin/env bash
# Finding 4: `zarf package create` exits 0 but writes an empty or truncated package when the
# output filesystem fills during the final archive flush.
#
# zarf's archive.Compress uses github.com/mholt/archives v0.1.5, whose CompressedArchive.Archive
# and Tar.Archive `defer` the zstd writer's and tar writer's Close() and drop their errors
# (formats.go:256, tar.go:72). zstd buffers the last block (up to ~128 KiB) until Close(), so an
# ENOSPC there is lost and create reports success.
#
# Mode "nearly-full": a 64 KiB filesystem; create exits 0 and leaves 64 KiB of a larger package
#                     (loading it fails with "unexpected EOF").
# Mode "full":        a filesystem with 0 bytes free; create exits 0 and leaves a 0-byte package
#                     (loading it fails with "open .../zarf.yaml: no such file or directory",
#                     the error seen in the Antithesis runs).
#
# Needs: docker, the zarf binary as $ZARF. Exit 0 when the bug reproduces in both modes.
set -uo pipefail
ZARF=${ZARF:?}
W=$(mktemp -d); trap 'rm -rf "$W"' EXIT
mkdir -p "$W/pkg"
head -c 100000 /dev/urandom >"$W/pkg/data.bin"   # < one zstd block, so all output is written in Close()
cat >"$W/pkg/zarf.yaml" <<'EOF'
kind: ZarfPackageConfig
metadata: {name: small, version: 0.0.1, architecture: amd64}
components: [{name: core, required: true, files: [{source: data.bin, target: /tmp/x}]}]
EOF

run() { # $1 = mode
  docker run --rm -e MODE="$1" -v "$ZARF:/zarf:ro" -v "$W/pkg:/pkg:ro" --tmpfs /out:size=64k \
    debian:stable-slim sh -c '
    [ "$MODE" = full ] && cat /dev/zero >/out/fill 2>/dev/null
    /zarf package create /pkg -o /out --confirm --skip-sbom -l error >/dev/null 2>&1; rc=$?
    f=/out/zarf-package-small-amd64-0.0.1.tar.zst
    echo "[$MODE] create exit $rc, output $(stat -c %s $f 2>/dev/null || echo missing) bytes"
    mkdir -p /tmp/t
    /zarf package inspect definition $f --tmpdir /tmp/t -l error 2>&1 | sed "s/\x1b\[[0-9;]*m//g" | tail -1 | sed "s/^/[$MODE] load: /"
    [ $rc -eq 0 ] && ! /zarf package inspect definition $f --tmpdir /tmp/t >/dev/null 2>&1'
}
run nearly-full; a=$?
run full; b=$?
if [ $a -eq 0 ] && [ $b -eq 0 ]; then
  echo "RESULT: create reported success while writing an unusable package"
  exit 0
fi
echo "RESULT: not reproduced"
exit 1
