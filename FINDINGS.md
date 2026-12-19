# Findings: Zarf v1.1.0, zarf-oci workload

Ranked by significance (score out of 10). Every finding here reproduces
outside Antithesis with a standalone repro in `antithesis/zarf-oci/repro/`:

- Findings 1, 3, 4 and 5 use the official `zarf_v1.1.0_Linux_amd64` release
  binary (sha256
  `1d0c3f56cc29cce62610d81830efd7a08e46f57a94839c5feb7ee90edc81a844`).
- Finding 2 uses Zarf v1.1.0's public Go packages. It builds against an
  unmodified v1.1.0 checkout.
- Every repro was also run against the official v1.2.0 binary (sha256
  `e1b446ab0c863b85a87e1063b47f841885fc6e42cb377cd5cc7ce8fe6e6e23bf`,
  released 2026-12-18) to record which findings are still open.

Runs: shakeout `0aa4251d55da0a6c3cae81643eb16262-69-2` (12 compute hours) and
main `780ffe10d8bbc8b781834c76aace4bb7-69-2` (36 compute hours). The run
evidence below comes from every counterexample of each failing property, with
their assertion details, and from log slices of representative timelines.

**Reading the counts.** The Go SDK emits an assertion at most once per
pass/fail outcome per process. So a count of N means the property went wrong
in about N timelines. It is not a failure rate.

| # | Finding | Score | v1.2.0 | Upstream |
|---|---|---|---|---|
| 1 | `verify` accepts an OCI package with a missing or replaced component layer | 6 | Fixed | #5798, fixed by #5830 |
| 4 | `create` exits 0 with an empty or truncated package on a full disk | 4 | **Open** | `mholt/archives` PRs #90, #98 (open) |
| 2 | OCI load can record another package's digest | 4 | Fixed | #5096 (open), fixed by #5734 |
| 3 | Failed loads leak their downloaded or decompressed copy | 3 | **Tarball path open** | Same class as #3705; OCI path fixed by #5734 |
| 5 | `create` exits 1 but leaves a truncated file under the final name | 1 | **Open** | Not tracked |

## 1. `zarf package verify` accepts an OCI package with a missing or replaced component layer (6/10, fixed in v1.2.0)

**Guarantee broken.** `zarf package verify`: "Verify the cryptographic
signature (if signed) and checksum integrity of a Zarf package. Returns exit
code 0 if valid, non-zero if verification fails."

**What happens on v1.1.0.**

- `zarf package verify oci://…` prints `Verified OK` and exits 0, even with
  the correct `--key`, when the manifest either:
  - omits a component's layer (`components/<name>.tar`), or
  - points that layer at different content (`01b-…`).
- `zarf package pull` of the missing-layer package exits 0 and writes a
  tarball, which `verify` then rejects with
  `file components/extra.tar from checksum missing in layout`.
- `zarf package deploy --verify=always` of the missing-layer package **deploys
  the earlier components, then fails** on the missing one with
  `component extra does not exist in package`. That's a partial deployment.
- Deploy of the replaced-layer package fails at load, before deploying
  anything, because a full pull checks every downloaded file against
  `checksums.txt`.

**Root cause.** There are two mechanisms, and both end in
`validatePackageIntegrity` (`src/pkg/packager/layout/package.go`). For partial
loads, it skips checksum entries whose files are missing.

- **`verify`.** It loads OCI sources with an empty
  `LayerSelection{}` (`src/cmd/package.go`), so only metadata layers are
  pulled. The load is always partial, so **no component file is checked at
  all**, whether missing or modified. This is upstream
  [#5798](https://github.com/zarf-dev/zarf/issues/5798).
- **Full pulls (pull, deploy, inspect).**
  `zoci.LayersFromComponents` appends `root.Locate(...)` for every requested
  component, even when the manifest has no such layer (an empty
  descriptor). `pullOCI` then sets
  `isPartial = len(root.Layers) != len(layersToPull)`, and the extra empty
  descriptor makes that true. So a missing layer is skipped, while a present
  but modified layer is still caught.

The signature covers `zarf.yaml`, which still lists the component, so the
signature verifies too.

**Impact.** A registry that serves an incomplete or altered package passes
`verify` for OCI sources. That registry could be corrupted, a broken mirror,
or deliberately tampered with. This defeats the "verify before carrying it
across the air gap" workflow.

The score is 6 rather than High because:

- nothing altered can be *deployed*: every consuming path fails closed;
- the worst deploy-time effect is the partial deploy from a missing layer.

**Repros.**

- `01-missing-component-layer.sh` (the original)
- `01a-missing-layer-partial-deploy.sh` (minimal, and shows the partial
  deploy)
- `01b-modified-component-layer.sh` (the #5798 variant)

**Upstream.**

- [#5798](https://github.com/zarf-dev/zarf/issues/5798), "zarf package verify
  does not verify checksums of non-metadata OCI layers", was opened
  2026-12-15 and is closed.
- Its PR [#5810](https://github.com/zarf-dev/zarf/pull/5810) was closed
  without merging.
- The fix that shipped is
  [#5830](https://github.com/zarf-dev/zarf/pull/5830) (merged 2026-12-18, in
  v1.2.0). For partial loads, it checks every manifest layer digest against
  `checksums.txt` (`validateManifestChecksums`).
- v1.2.0 rejects both variants:
  - `package file "components/extra.tar" from checksums.txt is missing from the OCI manifest`
  - `OCI layer digest for "components/extra.tar" does not match checksums.txt`
- v1.1.1 is still affected.

**Antithesis.** Property "a package whose manifest lacks one of its
component layers is rejected" failed in 151 main-run timelines and 78
shakeout timelines. In every main-run counterexample:

- `missing` is non-empty (`docs.tar` 105, `extra.tar` 103, `tools.tar` 69)
- nothing is mixed
- the load succeeded

The tamper rule loads with `--verify never`, so signature-path behaviour comes
from the local repros.

## 4. `zarf package create` exits 0 but writes an empty or truncated package when the disk fills (4/10, open in v1.2.0)

*This was listed as an open question in the original write-up.*

**Guarantee broken.** `create` exiting 0 means the package was written.
Zarf's own `archive.Compress` deliberately passes up the output file's close
error (`errors.Join(err, out.Close())`).

**What happens.** If the output filesystem fills during the final flush of
the archive, `create` exits 0:

- With a little space left, the package is truncated. Loading it fails with
  `unexpected EOF`.
- With no space left, the package is 0 bytes. Loading it fails with
  `open <tmp>/zarf-NNN/zarf.yaml: no such file or directory`, because an
  empty `.tar.zst` "decompresses" to nothing.

**Root cause.** The vendored `github.com/mholt/archives` v0.1.5 drops two
close errors:

- `CompressedArchive.Archive` does `defer wc.Close()` on the zstd writer
  (`formats.go:256`).
- `Tar.Archive` does `defer tw.Close()` on the tar writer (`tar.go:72`).

zstd keeps the last block (up to about 128 KiB) until `Close()`. So for small
packages, and for the tail of any package, an ENOSPC there is lost.

**Impact.** A pipeline can publish an unusable package, or carry one across
the air gap, on a "successful" build. It is caught only at the next load.

**Repro.** `04-create-silent-success-on-full-disk.sh`, with two modes:

- a nearly full filesystem: exit 0 and 64 KiB of a larger package;
- a completely full one: exit 0 and a 0-byte package.

It reproduces on v1.1.0 and v1.2.0 (both vendor archives v0.1.5).

**Upstream.** There's no Zarf issue. The root cause has two open, unmerged
PRs in `mholt/archives`:

- [#90](https://github.com/mholt/archives/pull/90), "Return compression close
  errors during archive creation" (2026-10-10)
- [#98](https://github.com/mholt/archives/pull/98), "Return TAR and ZIP writer
  close errors from archive methods" (2026-11-19)

The latest archives release, v0.1.5 (2025-10-13), predates both. Zarf could
also defend itself by syncing and re-reading or verifying the output before
returning.

**Antithesis.** Property "the digest of a created package can be computed"
failed with exactly this error in 12 main-run timelines (vtime 165-478) and 1
shakeout timeline (vtime 156.5). All of them came after the disk filled. The
other 6 main-run failures of that property were plain ENOSPC during
decompression.

## 2. A package loaded from OCI can record another package's digest (4/10, fixed in v1.2.0)

**Guarantee broken.** `PackageLayout.Digest()` is "the OCI manifest digest
for this package layout". It reaches users in three places:

- `zarf package deploy` stores it in the deployed-package secret
  (`deploy.go:308`).
- `deploy` also stores it in the deploy event history (`deploy.go:347`).
- `zarf package digest <deployed package>` returns the stored value.

**What happens.** While a tag is being re-published, a load of that tag can
return package B's contents but report package A's digest.

**Root cause.** `pullOCI` keeps the descriptor from `remote.ResolveRoot(ctx)`.
The next call, `FetchZarfYAML`, then resolves the tag again
(`OrasRemote.FetchRoot` → `ResolveRoot`) and caches that root. Every piece of
content comes from the second resolution, but
`SetRegistryDigest(desc.Digest.String())` uses the first.

**Impact.** This happens with a mutable tag that is re-published during the
few milliseconds between the two resolutions. The record names a version that
wasn't deployed, while the contents are still self-consistent and verified.
Pinning by digest avoids it.

**Repro.** `go run ./antithesis/zarf-oci/repro/digest-race`. On v1.1.0 it
reproduced 3 of 3 times; each mismatch named exactly the other version's
digest. On v1.2.0 there were 0 mismatches in about 12,500 loads, and both
versions were observed.

**Upstream.**

- [#5096](https://github.com/zarf-dev/zarf/issues/5096) (open since
  2026-07-23) describes this race for `ResolveRoot` plus `FetchZarfYAML`.
- It was fixed by [#5734](https://github.com/zarf-dev/zarf/pull/5734)
  (merged 2026-12-17, in v1.2.0), which introduces `FetchRootSnapshot`. Its
  notes say: "OCI package loads keep using the manifest selected at the start,
  even if the registry tag moves during the operation".
- #5096 can probably be closed.

**Antithesis.** Property "the digest Zarf reports for a pulled package is
the digest of the package it returned" failed in 153 main-run timelines and
75 shakeout timelines. In every counterexample:

- there were at least 2 candidate packages
- the contents matched
- the pull was in the concurrent rule phase

None was in the quiescent check, where nothing is published concurrently, and
the passing evaluations include 136 single-candidate pulls. The driver doesn't
log candidate digests, so the run alone can't show that the reported digest
belongs to another candidate. The local repro shows it.

## 3. A failed package load leaks its downloaded or decompressed copy (3/10, OCI path fixed in v1.2.0, tarball path open)

**Expected behaviour (not a documented guarantee).** Zarf cleans up the
temporary directories it creates. Successful loads leave nothing behind.

**What happens.** Every `deploy`, `mirror-resources`, `inspect` or `verify`
that fails, while downloading or decompressing or on a checksum or signature
check, leaves a `zarf-*` directory in the temp directory holding everything
fetched so far. The repros show the scale:

- Five `mirror-resources` runs of an `oci://` package with the wrong `--key`
  left 26 MB behind.
- Three failed `verify` runs of a local tarball left 16 MB behind.

**Root cause.** Two places return early without removing their temp
directory:

- `pullOCI` (`src/pkg/packager/pull.go`), when `PullPackage` or `LoadFromDir`
  fails.
- `layout.LoadFromTar` (`src/pkg/packager/layout/package.go`), when
  decompression or `LoadFromDir` fails. Tarball, split and http sources all go
  through it.

**Upstream.**

- The general problem was reported in
  [#3705](https://github.com/zarf-dev/zarf/issues/3705) and closed in 2025 by
  #4234 ("fix: cleanup temp directory on pull and differential package
  loads"). The failure paths above were still leaking in v1.1.0.
- The OCI path is fixed in v1.2.0 by
  [#5734](https://github.com/zarf-dev/zarf/pull/5734), which adds a deferred
  `RemoveAll` on error.
- **The `LoadFromTar` path is still open in v1.2.0 and isn't tracked.**

**Repros.** `03-failed-oci-load-leaks-tempdir.sh` (fixed in v1.2.0) and
`03b-failed-tarball-load-leaks-tempdir.sh` (still reproduces on v1.2.0).

**Antithesis.** The main run's disk filled at about vtime 157 (25,154 ENOSPC
events). This leak contributed, but the run also grew:

- the driver's unbounded OCI layer cache (`/work/cache`)
- the registries' own storage, which shares the disk

The share from each wasn't measured. The shakeout run also hit ENOSPC, at
vtime 151.

## 5. `create` on a full disk exits 1 but leaves a truncated file under the final name (1/10, open)

When the output filesystem fills partway through the archive, `create`
correctly exits 1. But it leaves a truncated `zarf-package-*.tar.zst` under
the final name: 4 MiB of an 8 MiB package on a 4 MiB tmpfs. `inspect` then
fails with `unexpected EOF`. The error is reported, and nothing promises
atomic output, so this is a nit. Writing to a temporary name and renaming
would fix it, and would also make finding 4 easier to fix. Repro:
`05-create-full-disk-leaves-truncated-file.sh`. It still reproduces on v1.2.0.

## Not bugs

- **Registry exits with code 2** (`No unexpected container exits`: 126 for
  `reg1` and 129 for `reg2` in the main run, 0 passing).
  - All 255 are followed within 1 s by an Antithesis `stop` fault on the same
    container.
  - `registry:3` is a Go program running as PID 1. On SIGTERM it can't
    re-raise the signal and exits with 2; confirmed locally
    (`docker stop` → 2, `SIGKILL` → 137).
  - Kill faults give 137, which the property exempts.
  - Recommendation: set `init: true` on the registries, so these become 143
    and a real registry crash would show up.
- **Quiescent pull failures** ("after faults stop, every tag with an
  acknowledged publish can be pulled", 27 in the main run):
  - 18 are `no space left on device` (see finding 3).
  - 9 are `could not resolve registry transport … refusing to downgrade to
    plain HTTP`, between vtime 312 and 416, after a registry kill or stop.
  - Mechanism for the 9: even with `PlainHTTP`, Zarf probes the scheme, and it
    caches a failed probe across the whole process for 30 s
    (`src/pkg/ocischeme/ocischeme.go`, `negativeCacheTTL`). In the timeline we
    checked, `reg1` was killed at 306.87 and restarted at 309.83. The driver's
    own health check then saw it up, but Zarf kept returning the stale
    `lookup reg1 … no such host` error at 312.74.
  - This is by design (and mostly invisible in the CLI, where each process is
    short-lived). The check now retries for 60 s, which outlasts the cache.
- **"Registries serve requests within 90s of faults stopping"** (9 main-run
  examples, vtime 400-668). These are disk fallout. In the timeline we
  checked, the registry's own writes were failing with
  `filesystem: write …: no space left on device` (43 times). A `reg1` killed
  at 303.79 never restarted, and the check gave up at 400.43.
- **Creation failures** ("creating a package from a valid definition
  succeeds", 28; "a created package loads from its tarball", 11): all are
  `no space left on device`.
- Earlier local failures were workload bugs, fixed before any run:
  - stale registry state between local runs
  - a model reset per hegel test case
  - copy candidates resolved after pruning
  - the tamper rule reading an OCI index as a manifest
  - signature layers counted as tampering under `--verify never`

## Corrections to the original write-up

- **Run length:** "1 hour of Antithesis time" was wall-clock time. The runs
  took about 20 and 50 minutes and used 12 and 36 compute hours.
- **Shakeout counts:** they are 78 (missing layer) and 75 (digest), not 70
  and 65.
- **Finding 1's deploy claim:** "passes verify, pull and deploy" overstated
  deploy. Deploy fails, but only after a partial deployment.
- **Finding 1's root cause for `verify`:** it's the metadata-only layer
  selection (#5798), not only the empty-descriptor length mismatch.
- **Finding 3 in the main run:** the evidence is 28 ENOSPC create failures,
  not 2. The leak is one contributor to the full disk, not shown to be the
  only cause.
- **Quiescent failures:** there were 9 unreachable-registry failures, not 1,
  and the mechanism is Zarf's negative probe cache, not DNS recovery.
- **The `zarf.yaml`-missing open question:** it is a Zarf bug (finding 4),
  with 12 occurrences, not 10.
