# Antithesis workloads for Zarf

## zarf-oci

Tests Zarf v1.1.0's package lifecycle against OCI registries, under
Antithesis faults (container kills, pauses, network partitions).

**Deployment** (`zarf-oci/config/docker-compose.yaml`): two `registry:3`
registries (`reg1`, `reg2`) and the `driver`. The driver links Zarf's own Go
library (`src/pkg/packager`, `layout`, `zoci`, `signing`), so Zarf's code
runs in-process and is coverage-instrumented along with the driver.

**Driver** (`zarf-oci/driver/`, Go + hegel): concurrent rules that

| Rule | What it does |
| --- | --- |
| `RuleCreate` | creates a package (1-4 components, unique data, 16 B-1 MiB, signed or not with a cosign key) |
| `RulePublish` | publishes a pooled package to a registry under a contended tag (`t1`/`t2`) |
| `RulePull` | `LoadPackage` from OCI, full or partial (component selection), under a drawn verification mode (`always`/`if-possible`/`never` x right key/wrong key/no key) |
| `RuleCopy` | `PublishFromOCI` between the two registries |
| `RuleDigest` | `PackageDigest` of a remote tag |
| `RuleTamper` | pushes a manifest mixing the layers of two packages and checks Zarf's response |
| `InvariantQuiescent` | with faults paused: every tag with an acknowledged publish pulls and matches |

The model keeps every write to each tag (publish or copy) with its send and
acknowledgement times, so a read is judged against every package it could
legitimately see (linearizable-register rules, with unknown outcomes kept
as possible).

**Properties checked** (assertion messages):

- a pulled package is one that was published to that tag
- a pulled package's contents match the package that was published
- the digest Zarf reports for a pulled package is the digest of the package it returned
- a package is returned only when its signature satisfies the verification policy
- a pull returns exactly the selected components
- a tag's remote digest equals the local digest of a package published to it
- a copy succeeds only from a tag that was published
- a package whose manifest lacks one of its component layers is rejected
- a package whose layers mix two packages is rejected
- after faults stop, every tag with an acknowledged publish can be pulled
- creation, signing and local digest invariants

**Build / run / launch**

```bash
zarf-oci/scripts/local-run.sh 120          # build, validate, run locally for 120 s
zarf-oci/scripts/launch.sh 12 "desc"       # build, validate, launch (12 compute hours)
```

**Known findings** (see `../FINDINGS.md`, repros in `zarf-oci/repro/`):
the missing-component-layer and digest-mismatch assertions fail by design
until Zarf fixes them.

The driver needed `hegel.dev/go/hegel` and `antithesis-sdk-go` added to
Zarf's `go.mod`/`vendor` (this also bumped `github.com/ebitengine/purego`
to the version hegel requires).
