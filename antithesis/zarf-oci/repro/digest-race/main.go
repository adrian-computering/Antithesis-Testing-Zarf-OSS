// Finding 2: a package loaded from OCI can report the digest of a different
// package than the one whose contents it returns.
//
// packager.LoadPackage (used by `zarf package deploy/pull/inspect` for oci://
// sources) resolves the tag once to get the manifest descriptor, then
// resolves it again when it fetches the root manifest. If the tag moves in
// between, the layout holds the contents of the new package, but
// PackageLayout.Digest() returns the old package's digest. `zarf package
// deploy` stores that digest in the deployed-package secret.
//
// Run with a registry at $REG (default localhost:5055, plain HTTP):
//
//	go run ./antithesis/zarf-oci/repro/digest-race
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"oras.land/oras-go/v2/registry"

	"github.com/zarf-dev/zarf/src/config"
	"github.com/zarf-dev/zarf/src/pkg/logger"
	"github.com/zarf-dev/zarf/src/pkg/packager"
	"github.com/zarf-dev/zarf/src/pkg/packager/layout"
	"github.com/zarf-dev/zarf/src/types"
)

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	reg := os.Getenv("REG")
	if reg == "" {
		reg = "localhost:5055"
	}
	work, err := os.MkdirTemp("", "digest-race")
	must(err)
	defer os.RemoveAll(work)
	config.CommonOptions.TempDirectory = work
	l, _ := logger.New(logger.Config{Level: logger.Error, Format: logger.FormatConsole, Destination: os.Stderr})
	ctx := logger.WithContext(context.Background(), l)
	remote := types.RemoteOptions{PlainHTTP: true}

	// Two versions of the same package, differing only in one file.
	type version struct {
		layout *layout.PackageLayout
		digest string
		marker string
	}
	var versions []version
	for _, marker := range []string{"v-one", "v-two"} {
		src := filepath.Join(work, marker)
		must(os.MkdirAll(src, 0o755))
		must(os.WriteFile(filepath.Join(src, "data.txt"), []byte(marker), 0o644))
		must(os.WriteFile(filepath.Join(src, "zarf.yaml"), []byte(fmt.Sprintf(`kind: ZarfPackageConfig
metadata:
  name: race
  version: 0.0.1
  description: %s
  architecture: amd64
components:
  - name: core
    required: true
    files:
      - source: data.txt
        target: /tmp/race/data.txt
`, marker)), 0o644))
		out := filepath.Join(work, marker+"-out")
		must(os.MkdirAll(out, 0o755))
		tar, err := packager.Create(ctx, src, out, packager.CreateOptions{SkipSBOM: true, Architecture: "amd64", SkipVersionCheck: true})
		must(err)
		d, err := packager.PackageDigest(ctx, tar, packager.PackageDigestOptions{})
		must(err)
		pl, err := layout.LoadFromTar(ctx, tar, layout.PackageLayoutOptions{VerificationStrategy: layout.VerifyNever})
		must(err)
		versions = append(versions, version{pl, d, marker})
		fmt.Printf("created %s with digest %s\n", marker, d)
	}
	dst := registry.Reference{Registry: reg, Repository: "repro"}
	publish := func(v version) {
		_, err := packager.PublishPackage(ctx, v.layout, dst, packager.PublishPackageOptions{Tag: "latest", RemoteOptions: remote, Retries: 1})
		must(err)
	}
	publish(versions[0])

	// Keep moving the tag between the two versions while loading it.
	var stop atomic.Bool
	go func() {
		for i := 1; !stop.Load(); i++ {
			publish(versions[i%2])
		}
	}()

	ref := fmt.Sprintf("oci://%s/repro/race:latest", reg)
	loads, bad := 0, 0
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) && bad < 3 {
		pl, err := packager.LoadPackage(ctx, ref, packager.LoadOptions{Architecture: "amd64", RemoteOptions: remote, VerificationStrategy: layout.VerifyNever})
		if err != nil {
			continue
		}
		loads++
		marker := pl.Definition().Metadata.Description
		var contentDigest string
		for _, v := range versions {
			if v.marker == marker {
				contentDigest = v.digest
			}
		}
		if pl.Digest() != contentDigest {
			bad++
			fmt.Printf("MISMATCH: contents are %s (digest %s) but Digest() reports %s\n", marker, contentDigest, pl.Digest())
		}
		_ = pl.Cleanup()
	}
	stop.Store(true)
	fmt.Printf("%d loads, %d with a digest that names the other package\n", loads, bad)
	if bad == 0 {
		os.Exit(1)
	}
}
