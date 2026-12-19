# Testing Zarf v1.1.0 with Antithesis

We tested [Zarf](https://github.com/zarf-dev/zarf) v1.1.0 in
[Antithesis](https://antithesis.com), checking the guarantees Zarf makes while
injecting faults. There were two runs: a 12-compute-hour shakeout (about 20
minutes of wall-clock time) and a 36-compute-hour main run (about 50 minutes).
That's 48 compute hours in total.

Antithesis found **four real bugs in Zarf**, plus one minor issue. Each one
reproduces outside Antithesis with a standalone script, so none of them comes
from the test harness. Most of Zarf's guarantees held.

This is a sample of what Antithesis can find, not a complete audit.

> **Review and status (2026-12-18).** The findings below were independently
> re-checked against both Antithesis runs, the Zarf v1.1.0 source, and the
> official release binaries of v1.1.0 and **v1.2.0 (released 2026-12-18)**.
> The review changed the original write-up in these ways:
>
> - The original "open question" (`zarf.yaml` missing after a successful
>   create) is a real bug, finding 4.
> - Findings 1 and 2 are fixed in v1.2.0, and finding 3 is half-fixed there.
> - Several counts and mechanisms in the triage notes were corrected.
>
> Details are in [FINDINGS.md](FINDINGS.md).

## What was found

Ranked by significance. Scores are out of 10.

| # | Finding | Score | Failing examples (main / shakeout) | Upstream | v1.2.0 |
|---|---|---|---|---|---|
| 1 | `zarf package verify` accepts an OCI package with a missing or replaced component layer | 6, Medium | 151 / 78 | [#5798](https://github.com/zarf-dev/zarf/issues/5798); fixed by [#5830](https://github.com/zarf-dev/zarf/pull/5830) | **Fixed** |
| 4 | `zarf package create` exits 0 but writes an empty or truncated package when the disk fills | 4, Low-Medium | 12 / 1 | Not tracked in Zarf. Root cause in `mholt/archives`: open PRs [#90](https://github.com/mholt/archives/pull/90), [#98](https://github.com/mholt/archives/pull/98) | **Open** |
| 2 | A pull during a re-publish can record the wrong package digest | 4, Low-Medium | 153 / 75 | [#5096](https://github.com/zarf-dev/zarf/issues/5096) (open); fixed by [#5734](https://github.com/zarf-dev/zarf/pull/5734) | **Fixed** |
| 3 | A failed package load leaves its downloaded or decompressed copy on disk | 3, Low | Contributed to filling the disk | Same class as [#3705](https://github.com/zarf-dev/zarf/issues/3705) (closed 2025); OCI path fixed by [#5734](https://github.com/zarf-dev/zarf/pull/5734) | **OCI path fixed; tarball path open** |
| 5 | `zarf package create` on a full disk exits 1 but leaves a truncated file under the final name | 1, Nit | — | Not tracked | **Open** |

Full technical write-up, root causes, run evidence and triage notes:
[FINDINGS.md](FINDINGS.md).

### In plain terms

Zarf packs everything a piece of software needs into one bundle, so it can be
installed on computers cut off from the internet, such as military or other
high-security networks. Bundles are stored in a registry, then checked and
carried into the secure network. Each bundle has a seal (a cryptographic
signature) and a packing list, so you can confirm nothing was removed or
swapped.

1. **Zarf's check approves a bundle with a piece missing or swapped.** When
   checking a bundle in a registry, Zarf v1.1.0 looks only at the packing list
   and the seal, never at the items themselves, and prints "Verified OK". A
   damaged, incomplete or tampered bundle passes the check that exists to
   catch it. Installing that bundle does fail. But when a piece is missing,
   the failure comes only after the earlier pieces have been installed.
2. **Zarf can say it saved a bundle when it saved nothing.** If the disk fills
   at the very end of building a bundle, Zarf reports success but leaves an
   empty or cut-off file. Nobody notices until someone tries to use it, which
   may be after it has been carried into the secure network.
3. **The receipt can name the wrong version.** Zarf records a fingerprint
   (digest) of the version it installs. If a bundle is replaced in the
   registry while Zarf is fetching it, Zarf can install the new version but
   record the old one's fingerprint. The software is fine; the record is
   wrong.
4. **Failed downloads leave junk behind.** When Zarf rejects a bundle, the
   copy it downloaded or unpacked stays on disk. Bundles are often gigabytes,
   so a machine that keeps retrying slowly fills its disk.

### Why these matter for Zarf

Zarf's main users put software onto air-gapped, high-security networks. Its
core promise is that what you verified is what you deployed, and that you can
prove it.

- **Finding 1 is a security and trust problem.** `zarf package verify` is how
  teams decide a package is safe to carry into the secure network. It is
  bounded by two things:
  - An attacker can't get modified content *deployed*. A full pull checks
    every file against the signed checksums, so a replaced layer is rejected
    before anything is deployed.
  - A missing layer causes a **partial deploy**: earlier components are
    applied, then the deploy fails.
- **Finding 4 is an artifact-integrity problem.** Pipelines trust the exit
  code of `zarf package create`. An unusable package can be published or
  carried across the air gap, and it only fails when it is next loaded.
- **Finding 2 is an audit and compliance problem.** The deployed-package
  record (and `zarf package digest` for a deployed package) can name a version
  that wasn't deployed. It needs a mutable tag such as `latest` to be
  re-published within milliseconds of the load. It is hard to spot because the
  software works.
- **Finding 3 is a reliability problem.** Hosts that retry against a flaky
  registry, or that keep rejecting bad packages, fill up with package copies.

### Triage corrections and things ruled out

- **Registry exits with code 2 are expected.** All 255 of them in the main run
  are followed within 1 s by an Antithesis `stop` fault on that container. The
  mechanism: `registry:3` is a Go program running as PID 1. On SIGTERM it
  can't re-raise the signal, so it exits with 2 instead of 143, and the
  default property only exempts 0, 137 and 143.
- **Quiescent pull failures:** there were 27, not 1.
  - 18 are `no space left on device`.
  - 9 are registries the driver couldn't reach just after a restart. Zarf
    caches a failed HTTPS/HTTP scheme probe for 30 s across the whole process
    (`ocischeme.negativeCacheTTL`). So a long-lived process keeps failing even
    after the registry is back.
  - That cache is by design, not a bug. The check now retries for 60 s.
- **The disk filled at about vtime 157 in the main run**, with 25,154 ENOSPC
  events. Everything that failed after that is fallout:
  - the create and load failures
  - the ENOSPC quiescent pulls
  - the 9 "registries serve requests within 90s" failures. The registries
    share the disk, so a killed registry couldn't restart.

  Finding 3's leak contributed, but so did the driver's unbounded layer cache
  and the registries' own storage. The share from each wasn't measured.

## How it was tested

**The system.** Two OCI registries (`registry:3`) and a test driver, run
together with Docker Compose
([`antithesis/zarf-oci/config/docker-compose.yaml`](antithesis/zarf-oci/config/docker-compose.yaml)).
The driver calls Zarf's own Go library (`packager`, `layout`, `zoci`,
`signing`), so Zarf's code runs inside it. The driver is built with the
Antithesis Go instrumentor; the Dockerfile checks that the coverage hook is
linked. The run's default instrumentation properties were not reported on this
tenant, so coverage could not be confirmed from the run itself.

**The faults.** Antithesis killed, stopped, paused, throttled and restarted the
registries and broke the network between containers, while exploring different
timings. The driver container was excluded from faults.

**The driver** ([`antithesis/zarf-oci/driver/`](antithesis/zarf-oci/driver/),
Go, using the [hegel](https://hegel.dev) property-testing library) runs these
operations concurrently:

| Operation | What it does |
|---|---|
| Create | builds a package (1-4 components, 16 B to 1 MiB of data), signed or unsigned, old or new (`zarf.dev/v1beta1`) format |
| Publish | publishes a package to a registry under a shared tag, so publishes race |
| Pull | loads a package from a registry, full or partial, under every verify mode and key combination |
| Copy | copies a package between the two registries |
| Digest | asks Zarf for a remote package's digest |
| Tamper | removes or mixes layers in a registry manifest and checks that Zarf rejects it |
| Quiescent check | once faults stop, every published tag must still pull and match |

A model records every publish and copy to each tag, with when it started and
finished, so every pull is judged against every package it could correctly
have returned.

**The checks** include:

- a pulled package is one that was published to that tag
- its contents match
- the reported digest is the returned package's
- signature policy is enforced
- partial pulls return exactly the chosen components
- packages with missing or mixed layers are rejected
- published packages survive faults

The full list is in [`antithesis/WORKLOAD.md`](antithesis/WORKLOAD.md).

**Triage.** Every failing property was investigated in the Antithesis logs and
classified as a Zarf bug, a test bug or expected behaviour. Each Zarf bug was
then reproduced locally. Findings 1, 3, 4 and 5 were reproduced with the
official release binaries.

**Runs.** Shakeout `0aa4251d55da0a6c3cae81643eb16262-69-2`, main
`780ffe10d8bbc8b781834c76aace4bb7-69-2`. After the main run the driver gained
two fixes:

- retries in the quiescent check
- cleanup of the directories finding 3 leaks

Neither has been through an Antithesis run yet.

## Reproducing the findings

Each repro exits 0 when the bug reproduces. They need Docker, curl and jq, and
`ZARF` pointing at a zarf binary.

| Script | Finding | v1.1.0 | v1.2.0 |
|---|---|---|---|
| `01-missing-component-layer.sh` | 1: missing layer passes `verify` | reproduces | fixed |
| `01a-missing-layer-partial-deploy.sh` | 1: also shows `deploy` writing the first component before failing | reproduces | fixed |
| `01b-modified-component-layer.sh` | 1: a *replaced* component layer passes `verify` | reproduces | fixed |
| `03-failed-oci-load-leaks-tempdir.sh` | 3: failed OCI load leaks its download | reproduces | fixed |
| `03b-failed-tarball-load-leaks-tempdir.sh` | 3: failed tarball load leaks its decompressed copy | reproduces | **reproduces** |
| `04-create-silent-success-on-full-disk.sh` | 4: `create` exits 0 with an empty or truncated package | reproduces | **reproduces** |
| `05-create-full-disk-leaves-truncated-file.sh` | 5: `create` exits 1, truncated file left behind | reproduces | **reproduces** |
| `digest-race/` | 2: digest names the other package | reproduces | fixed (0 of ~12,500 loads) |

```bash
ZARF=/path/to/zarf ./antithesis/zarf-oci/repro/01-missing-component-layer.sh
ZARF=/path/to/zarf ./antithesis/zarf-oci/repro/04-create-silent-success-on-full-disk.sh
# ...and likewise for the other scripts
```

Finding 2 uses Zarf's Go library. Run it from a Zarf checkout, either the one
`setup.sh` makes or an unmodified v1.1.0 checkout, since it needs only Zarf's
own module:

```bash
./setup.sh zarf && cd zarf
docker run -d --rm -p 5055:5000 registry:3
go run ./antithesis/zarf-oci/repro/digest-race     # REG defaults to localhost:5055
```

## Running the workload

The workload lives inside a Zarf checkout, because the driver uses Zarf's
library and two extra Go modules (hegel and the Antithesis Go SDK).
`setup.sh` clones Zarf v1.1.0, applies [`zarf-go-mod.patch`](zarf-go-mod.patch),
copies `antithesis/` in and vendors the modules.

```bash
./setup.sh zarf && cd zarf
antithesis/zarf-oci/scripts/local-run.sh 120          # build and run locally for 120 s
antithesis/zarf-oci/scripts/launch.sh 12 "my run"     # launch in Antithesis (needs snouty)
```

On v1.1.0, the missing-layer and digest assertions fail by design. Known
workload limitations, and suggested fixes for the next run, are listed in
[`antithesis/WORKLOAD.md`](antithesis/WORKLOAD.md).

## Repository layout

```
README.md                  this file
FINDINGS.md                ranked findings, root causes, run evidence, triage notes
setup.sh                   builds a Zarf v1.1.0 checkout with the workload
zarf-go-mod.patch          go.mod / go.sum changes the workload needs
antithesis/WORKLOAD.md     workload design, full property list, known limitations
antithesis/zarf-oci/
  config/                  docker-compose.yaml for Antithesis
  driver/                  Go test driver and its Dockerfile
  registry/                registry image
  repro/                   standalone repros for each finding
  scripts/                 local-run.sh and launch.sh
```
