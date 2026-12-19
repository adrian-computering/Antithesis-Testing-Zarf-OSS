#!/usr/bin/env bash
# Finding 1, deploy impact: drop one component layer from a signed package's OCI manifest.
# verify says OK, and `deploy --verify=always` deploys the first component before failing on the missing one.
# Exit 0 = bug reproduced (verify accepts the stripped package).
set -uo pipefail
ZARF=${ZARF:?}; PORT=${PORT:-5061}; REG=localhost:$PORT
W=$(mktemp -d); trap 'docker rm -f f1reg >/dev/null 2>&1; rm -rf "$W"' EXIT; cd "$W"
docker run -d --rm --name f1reg -p $PORT:5000 registry:3 >/dev/null; until curl -sf http://$REG/v2/ >/dev/null; do sleep .2; done
docker run --rm -u "$(id -u)" -e COSIGN_PASSWORD=pw -v "$PWD:/k" -w /k ghcr.io/sigstore/cosign/cosign:v2.6.1 generate-key-pair >/dev/null 2>&1 || { echo "keygen failed"; exit 2; }
mkdir pkg; echo a >pkg/a; echo b >pkg/b
cat >pkg/zarf.yaml <<Y
kind: ZarfPackageConfig
metadata: {name: demo, version: 0.0.1, architecture: amd64}
components:
  - {name: core,  required: true, files: [{source: a, target: $W/out/core.txt}]}
  - {name: extra, required: true, files: [{source: b, target: $W/out/extra.txt}]}
Y
$ZARF package create pkg -o . --confirm --skip-sbom --signing-key cosign.key --signing-key-pass pw -l error 2>/dev/null >/dev/null
$ZARF package publish zarf-package-demo-amd64-0.0.1.tar.zst oci://$REG/p --plain-http -l error
M=$(curl -sf -H 'Accept: application/vnd.oci.image.index.v1+json' http://$REG/v2/p/demo/manifests/0.0.1 | jq -r '.manifests[0].digest')
curl -sf -H 'Accept: application/vnd.oci.image.manifest.v1+json' http://$REG/v2/p/demo/manifests/$M \
 | jq -c 'del(.layers[]|select(.annotations["org.opencontainers.image.title"]=="components/extra.tar"))' >t.json
curl -sf -X PUT -H 'Content-Type: application/vnd.oci.image.manifest.v1+json' --data-binary @t.json http://$REG/v2/p/demo/manifests/stripped >/dev/null
echo "--- verify stripped package with correct key (should fail):"
$ZARF package verify oci://$REG/p/demo:stripped --key cosign.pub --plain-http -l error; V=$?; echo "verify exit $V"
echo "--- deploy --verify=always (should fail before deploying anything):"
$ZARF package deploy oci://$REG/p/demo:stripped --key cosign.pub --verify=always --plain-http --confirm -l error 2>&1 | tail -2; echo "deploy exit ${PIPESTATUS[0]}"
echo "--- files deployed before failure:"; ls "$W/out" 2>&1
[ $V -eq 0 ]
