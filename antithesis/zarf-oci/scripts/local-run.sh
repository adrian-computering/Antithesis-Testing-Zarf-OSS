#!/usr/bin/env bash
# Run the workload locally for N seconds (default 120) and print the driver's log tail.
set -euo pipefail
SECS=${1:-120}
cd "$(dirname "$0")/../config"
docker compose build
snouty validate . --keep-running
docker exec driver /opt/antithesis/test/v1/main/first_start_workload
sleep "$SECS"
docker logs driver 2>&1 | grep -v "Signing artifact\|Verified OK\|Wrote bundle\|Using payload" | tail -40
docker compose down -v
