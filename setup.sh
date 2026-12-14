#!/usr/bin/env bash
# Builds a Zarf v1.1.0 checkout with this workload in place, ready to run.
# Usage: ./setup.sh [dir]   (default: ./zarf)
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
dir=${1:-zarf}
git clone --depth 1 --branch v1.1.0 https://github.com/zarf-dev/zarf "$dir"
cd "$dir"
git apply "$here/zarf-go-mod.patch"     # adds hegel + antithesis-sdk-go
cp -r "$here/antithesis" .
go mod vendor
echo "Ready: $(pwd). Next: antithesis/zarf-oci/scripts/local-run.sh 120"
