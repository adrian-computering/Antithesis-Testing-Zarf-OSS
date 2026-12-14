#!/usr/bin/env bash
# Build, validate and launch the zarf-oci workload.
# Usage: scripts/launch.sh <max-compute-hours> [description]
set -euo pipefail
HOURS=${1:?max compute hours}
DESC=${2:-"zarf v1.1.0 OCI package lifecycle"}
cd "$(dirname "$0")/../config"
docker compose build
snouty validate .
docker compose config --format json |
  jq -r '.name as $p | .services | to_entries[] | .value.container_name // "\($p)-\(.key)-1"' |
  grep -E '^driver$'
snouty launch --launcher basic_test --config . \
  --test-name zarf-oci --description "$DESC" \
  --fault-tolerance high_availability --fault-exclusions '^driver$' \
  --max-compute-hours "$HOURS" \
  --param attrs.sut=zarf --param attrs.sut_version=v1.1.0 \
  --param attrs.workload=zarf-oci --param attrs.plugin_version=0.3.0
