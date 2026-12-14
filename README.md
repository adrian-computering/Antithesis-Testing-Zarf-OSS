# Testing Zarf v1.1.0 with Antithesis

We tested [Zarf](https://github.com/zarf-dev/zarf) v1.1.0, its latest release,
in [Antithesis](https://antithesis.com), checking the guarantees Zarf makes
while injecting faults. The test ran for 1 hour of Antithesis time: a 12-hour
shakeout run and a 36-hour main run (48 compute hours).

Antithesis found **three real bugs in Zarf**. Each was reproduced outside
Antithesis with a standalone script, so none of them comes from the test
harness. Most of Zarf's guarantees held.

This is a sample of what Antithesis can find, not a complete audit.

## What was found

| # | Finding | Impact | Failing examples (main run) |
|---|---|---|---|
| 1 | A package with a missing component layer passes `verify`, pull and deploy | High | 151 |
| 2 | A pull during a re-publish can report the wrong package digest | Medium | 153 |
| 3 | A failed registry load leaves the downloaded package on disk | Medium-low | Filled the test disk |

Full technical write-up, root causes and triage notes: [FINDINGS.md](FINDINGS.md).

### In plain terms

Zarf packs everything a piece of software needs into one bundle, so it can be
installed on computers cut off from the internet, such as military or other
high-security networks. Bundles are stored in a registry, then checked and
carried into the secure network. Each bundle has a seal (a cryptographic
signature) and a packing list, so you can confirm nothing was removed or
swapped.

1. **Zarf approves a bundle with a piece missing.** When one item on the
   packing list is missing entirely, Zarf decides you must have asked for only
   part of the shipment, skips that item, and prints "Verified OK". A
   damaged, incomplete or tampered bundle passes the check that exists to
   catch it.
2. **The receipt can name the wrong version.** Zarf records a fingerprint
   (digest) of the version it installs. If a bundle is replaced in the
   registry while Zarf is fetching it, Zarf can install the new version but
   record the old one's fingerprint. The software is fine; the record is
   wrong.
3. **Failed downloads leave junk behind.** When Zarf rejects a downloaded
   bundle, the copy stays on disk. Bundles are often gigabytes, so a machine
   that keeps retrying slowly fills its disk. That happened during this test.

### Why these matter for Zarf

Zarf's main users put software onto air-gapped, high-security networks. Its
core promise is that what you verified is what you deployed, and that you can
prove it.

- **Finding 1 is a security and trust problem.** `zarf package verify` is how
  teams decide a package is safe to carry into the secure network. A package
  corrupted or tampered with in the registry can pass it, and fixing a bad
  package after it crosses the air gap is slow and expensive. Deliberate
  exploitation needs someone able to change what the registry serves;
  corruption or a broken mirror can trigger it with no attacker.
- **Finding 2 is an audit and compliance problem.** Regulated environments
  need an accurate record of what runs where. Upgrades, drift detection and
  security scans that trust Zarf's record are misled. It is most likely with
  reused tags such as `latest`, and hard to spot because the software works.
- **Finding 3 is a reliability problem.** Retrying systems fill the disk with
  multi-gigabyte copies, and the failure surfaces later as unrelated errors.
  Air-gapped machines usually have little disk space and no easy remote
  cleanup.

### Also observed

- **Minor:** if the disk fills during `zarf package create`, it exits with an
  error but leaves a truncated package file under the final name.
- **Open question, not claimed as a bug:** in 10 cases a package Zarf had just
  created was missing its `zarf.yaml` when read back, while the disk was full.
- **Ruled out:** registry exits were Antithesis stopping them on purpose. Other
  late failures in the main run were consequences of the full disk.

## How it was tested

**The system.** Two OCI registries (`registry:3`) and a test driver, run
together with Docker Compose
([`antithesis/zarf-oci/config/docker-compose.yaml`](antithesis/zarf-oci/config/docker-compose.yaml)).
The driver calls Zarf's own Go library (`packager`, `layout`, `zoci`,
`signing`), so Zarf's code runs inside it and Antithesis tracks coverage in
49 Zarf packages.

**The faults.** Antithesis killed, paused and restarted the registries and
broke the network between containers, while exploring different timings.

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

**The checks** include: a pulled package is one that was published to that
tag; its contents match; the reported digest is the returned package's;
signature policy is enforced; partial pulls return exactly the chosen
components; packages with missing or mixed layers are rejected; and published
packages survive faults. The full list is in
[`antithesis/WORKLOAD.md`](antithesis/WORKLOAD.md).

**Triage.** Every failing property was investigated in the Antithesis logs,
classified as a Zarf bug, a test bug or expected behaviour, and each Zarf bug
was then reproduced locally, two of them with the official v1.1.0 release
binary.

**Runs.** Shakeout `0aa4251d55da0a6c3cae81643eb16262-69-2`, main
`780ffe10d8bbc8b781834c76aace4bb7-69-2`. After the main run the driver gained
two fixes (retries in the quiescent check, and cleanup of the directories
finding 3 leaks); those have not been through an Antithesis run.

## Reproducing the findings

Each repro exits 0 when the bug reproduces. They need Docker, curl and jq.

```bash
# Findings 1 and 3: the official zarf v1.1.0 binary
ZARF=/path/to/zarf ./antithesis/zarf-oci/repro/01-missing-component-layer.sh
ZARF=/path/to/zarf ./antithesis/zarf-oci/repro/03-failed-oci-load-leaks-tempdir.sh
```

Finding 2 uses Zarf's Go library, so it runs from the checkout that
`setup.sh` makes:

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

Locally, the missing-layer and digest assertions fail by design until Zarf
fixes those bugs.

## Repository layout

```
README.md                  this file
FINDINGS.md                ranked findings, root causes, triage notes
setup.sh                   builds a Zarf v1.1.0 checkout with the workload
zarf-go-mod.patch          go.mod / go.sum changes the workload needs
antithesis/WORKLOAD.md     workload design and the full property list
antithesis/zarf-oci/
  config/                  docker-compose.yaml for Antithesis
  driver/                  Go test driver and its Dockerfile
  registry/                registry image
  repro/                   standalone repros for each finding
  scripts/                 local-run.sh and launch.sh
```
