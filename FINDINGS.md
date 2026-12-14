# Findings: Zarf v1.1.0, zarf-oci workload

Ranked by impact. Every finding here was reproduced outside Antithesis with
a standalone repro. Findings 1 and 3 used the official
`zarf_v1.1.0_Linux_amd64` release binary (sha256
`1d0c3f56cc29cce62610d81830efd7a08e46f57a94839c5feb7ee90edc81a844`).
Finding 2 used Zarf v1.1.0's public Go packages; the only local change to
the module was adding the test dependencies.

## 1. `zarf package verify` / pull / deploy accept an OCI package with a missing component layer (high)

**Guarantee broken.** `zarf package verify`: "Verify the cryptographic
signature (if signed) and checksum integrity of a Zarf package. Returns exit
code 0 if valid, non-zero if verification fails."

**What happens.** If a registry manifest omits a component's layer
(`components/<name>.tar`), Zarf loads the package successfully, even with
`--verify always` and the correct `--key`. `zarf package verify oci://…`
prints `Verified OK` and exits 0. `zarf package pull` writes a tarball
that `zarf package verify` then rejects:
`file components/extra.tar from checksum missing in layout`.

**Root cause.** `src/pkg/zoci/pull.go` `LayersFromComponents` appends
`root.Locate(...)` for every requested component, even when the manifest has
no such layer (an empty descriptor). In `src/pkg/packager/pull.go`
`pullOCI`, `isPartial = len(root.Layers) != len(layersToPull)`. The empty
descriptor makes those lengths differ, so the pull is marked partial even
though no component was filtered out. In
`src/pkg/packager/layout/package.go` `validatePackageIntegrity`, partial
loads skip checksum entries whose files are missing, so the missing
component's files are never checked. The signature covers `zarf.yaml`, and
`zarf.yaml` still lists the component, so the signature verifies too.

**Impact.** A registry that serves an incomplete package (corruption, a
broken mirror, or deliberate tampering) passes Zarf's integrity and
signature checks for OCI sources. This defeats the "verify before
deploying to the air gap" workflow: the package only fails later, or only
once it becomes a tarball. Detection should not depend on the source type.

**Repro.** `antithesis/zarf-oci/repro/01-missing-component-layer.sh`. It needs
docker, curl, jq and `ZARF=/path/to/zarf`. It exits 0 when the bug
reproduces.

**Antithesis.** Property "a package whose manifest lacks one of its
component layers is rejected" failed (shakeout run
`0aa4251d55da0a6c3cae81643eb16262-69-2`: 70 failing examples; main run
`780ffe10d8bbc8b781834c76aace4bb7-69-2`: 151).

## 2. A package loaded from OCI can report another package's digest (medium)

**Guarantee broken.** `PackageLayout.Digest()` is "the OCI manifest digest
for this package layout". `zarf package deploy` stores it in the
deployed-package secret (`deploy.go`: `deployedPkg.Digest =
pkgLayout.Digest()`), and `PackageDigest` returns it for cluster sources.

**What happens.** While a tag is being re-published, a load of that tag can
return the contents of package B but report package A's digest.

**Root cause.** `pullOCI` calls `remote.ResolveRoot(ctx)` (resolving the
tag) and keeps that descriptor. It then calls `FetchZarfYAML` /
`AssembleLayers` / `FetchRoot`, and the first of these resolves the tag again
(`OrasRemote.FetchRoot` → `ResolveRoot`) and caches that root. All
contents come from the second resolution, but
`pkgLayout.SetRegistryDigest(desc.Digest.String())` uses the first. The fix
is to fetch the root by the digest resolved first, so the tag is resolved
only once.

**Impact.** Mutable tags (`:latest`, re-published release tags, CI
pipelines) during a deploy: the cluster's record of which package version is
deployed names a version that wasn't deployed. Anything that audits or
compares digests (drift detection, `zarf package list`, upgrades keyed on
digest) is misled. The contents themselves still pass integrity checks.

**Repro.** `go run ./antithesis/zarf-oci/repro/digest-race` against a
registry at `REG` (default `localhost:5055`). Locally, 3 of 22 loads
reported the other package's digest.

**Antithesis.** Property "the digest Zarf reports for a pulled package is
the digest of the package it returned" failed (shakeout: 65 failing
examples; main run: 153). Every main-run example had at least two candidate
packages for the tag and correct contents: the race, and nothing else.

## 3. A failed OCI package load leaks the downloaded package on disk (medium-low)

**Guarantee broken.** Zarf cleans up the temporary directories it creates.
`LoadPackage` removes its own workspace with
`defer os.RemoveAll(tmpDir)`, and successful loads leave nothing behind.

**What happens.** Every `deploy`, `mirror-resources`, `inspect` or
`verify` of an `oci://` source that fails while downloading, or that fails
the checksum or signature check, leaves a `zarf-*` directory in the temp
directory holding everything downloaded so far. For deploy and
mirror-resources that is the full package, images included. Five
`mirror-resources` runs with the wrong `--key` left 26 MB behind (5 x a
5 MiB package).

**Root cause.** `src/pkg/packager/pull.go` `pullOCI` calls
`utils.MakeTempDir`, then returns early without removing it when
`remote.PullPackage` or `layout.LoadFromDir` fails. The CLI never removes
its temp root.

**Impact.** Air-gapped hosts and CI runners that retry against a flaky
registry, or that repeatedly reject bad packages, fill their disk with
package copies. Packages are often gigabytes because they include images.
In the Antithesis run this filled the driver container's disk: package
creation began to fail with `no space left on device`.

**Repro.** `antithesis/zarf-oci/repro/03-failed-oci-load-leaks-tempdir.sh`
(`ZARF=/path/to/zarf`; exits 0 when the bug reproduces).

**Antithesis.** Seen as property "creating a package from a valid
definition succeeds" failing with `no space left on device` (main run
`780ffe10d8bbc8b781834c76aace4bb7-69-2`, 2 failing examples). The workload
now removes leaked directories older than 90 s, so this no longer masks
other results.

## Not bugs (classified during triage)

- **Registry exits with code 2** (`No unexpected container exits`): each
  exit coincides with an Antithesis `stop` fault on that container (for
  example, `reg1` died at vtime 10.5034 and a `stop` fault on `reg1` was
  logged at 10.5154). These are expected, and the registry is third-party
  software.
- **Quiescent pull failed with `lookup reg1 ... no such host`** (main run, 1
  example at vtime 337.14): Antithesis killed `reg1` at 325.68 and restarted
  it at 336.73, and the quiescent check started 0.4 s later. That is
  transient DNS and network recovery after a restart. My check pulled only
  once, which was a workload bug; it now retries for 60 s.
- **Disk exhaustion in the main run's later timelines**: once the disk was
  full, package creation failed (`no space left on device`, 28 + 11 + 18
  examples across three create/digest properties), quiescent pulls failed
  (`failed to copy content ... no space left on device`), and a killed
  `reg1` crash-looped on restart (`died` events at 333.6-353.99 and no
  successful start). `reg2` logged `filesystem: write /var/lib/registry/...`
  errors, and "registries serve requests within 90s" failed (9 examples).
  These are consequences of the full disk (finding 3's leak plus the
  driver's caches), not separate bugs.
- Earlier local failures were workload bugs, fixed before any run: stale
  registry state between local runs, a model reset per hegel test case,
  copy candidates resolved after pruning, the tamper rule reading an OCI
  index as a manifest, and signature layers counted as tampering under
  `--verify never`.

## Open questions

- **`PackageDigest` of a just-created tarball: `zarf.yaml` missing** (main
  run, 10 examples, e.g. vtime 190.33 on input hash 4695007167238505898):
  `packager.Create` returned success, then `LoadFromTar` on its output found
  no `zarf.yaml`, with no write error in the driver's log for that timeline.
  Not explained within the 1-hour budget. Candidates: a write that failed
  silently on the full disk, or a driver-side temp-directory lifecycle issue.
  Not reported as a Zarf bug.
- **Minor, confirmed locally:** when the output filesystem fills up,
  `zarf package create` exits 1 but leaves a truncated
  `zarf-package-*.tar.zst` under the final name (4 MiB of a larger
  package on a 4 MiB tmpfs), and `inspect` then fails with `unexpected EOF`.
