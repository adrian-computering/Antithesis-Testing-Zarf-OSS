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
on Zarf v1.1.0, these assertions fail by design:

- "a package whose manifest lacks one of its component layers is rejected"
  (finding 1)
- "the digest Zarf reports for a pulled package is the digest of the package
  it returned" (finding 2)

Both are fixed in Zarf v1.2.0. Once the disk fills, "the digest of a created
package can be computed" also fails, through finding 4 (`create` exits 0 with
an empty package).

**Known limitations, to fix before the next run**

- **The shared disk fills up.** In the main run it filled at about vtime 157,
  and from then on the timelines explored a degenerate state. Growth came from
  three places:
  - finding 3's leaked temp directories (the driver now sweeps them)
  - the unbounded OCI layer cache in `/work/cache`
  - the registries' storage, which shares the disk

  Fixes: put a size limit on the cache or clear it, give the registries their
  own volume, and add an assertion that fails early when disk usage gets high.
- **Registry exits are noise.** `registry:3` runs as PID 1 and exits with
  code 2 on the SIGTERM of a `stop` fault, so "No unexpected container exits"
  fails every time and would hide a real crash. Fix: add `init: true` to
  `reg1` and `reg2` in `docker-compose.yaml`.
- **Zarf caches failed scheme probes.** It keeps a failed HTTPS/HTTP probe for
  30 s across the whole process, so in this long-lived driver a registry looks
  unreachable for up to 30 s after it is back. The quiescent check's 60 s
  retry covers this; keep any retry window longer than 30 s.
- **The digest assertion's details aren't enough.** They hold only the
  returned package's digest. Add the candidates' digests (`allowed_digests`),
  so a run alone can show that a wrong digest belongs to another candidate.
- **`failSlack = 5s`** assumes a failed publish can't land more than 5 s
  after the client gives up. A registry that is paused and then resumed could
  break that and cause false positives. None have been seen so far.
- **Instrumentation unconfirmed.** The run's default instrumentation
  properties ("Software was instrumented", "Thread pausing was enabled") were
  not reported on the tenant used. Confirm coverage on the next run.

The driver needed `hegel.dev/go/hegel` and `antithesis-sdk-go` added to
Zarf's `go.mod`/`vendor` (this also bumped `github.com/ebitengine/purego`
to the version hegel requires).
