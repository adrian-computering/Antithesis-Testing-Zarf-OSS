package main

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/sigstore/cosign/v3/pkg/cosign"

	"github.com/zarf-dev/zarf/src/pkg/packager/layout"
)

const keyPassword = "antithesis"

type keySet struct {
	PrivA string // signing key
	PubA  string // matching public key
	PubB  string // an unrelated public key
}

func generateKeys(dir string) (keySet, error) {
	pf := func(bool) ([]byte, error) { return []byte(keyPassword), nil }
	ks := keySet{
		PrivA: filepath.Join(dir, "a.key"),
		PubA:  filepath.Join(dir, "a.pub"),
		PubB:  filepath.Join(dir, "b.pub"),
	}
	a, err := cosign.GenerateKeyPair(pf)
	if err != nil {
		return ks, err
	}
	b, err := cosign.GenerateKeyPair(pf)
	if err != nil {
		return ks, err
	}
	for path, data := range map[string][]byte{ks.PrivA: a.PrivateBytes, ks.PubA: a.PublicBytes, ks.PubB: b.PublicBytes} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			return ks, err
		}
	}
	return ks, nil
}

// compSpec is one component of a generated package.
type compSpec struct {
	Name     string
	Required bool
	Data     []byte
	SHA      string
}

// pkgRec records everything the checks need about a created package.
// Layout and Tar are released when the package leaves the pool; the rest
// is kept for the whole timeline.
type pkgRec struct {
	UID    int
	Name   string
	Signed bool
	Comps  map[string]compSpec
	Digest string // PackageDigest of the created tarball

	Tar    string
	Layout *layout.PackageLayout
}

func (p *pkgRec) uidString() string { return fmt.Sprintf("uid-%d", p.UID) }

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// writeDefinition writes a zarf.yaml and its component files into dir, in
// the deprecated v1alpha1 schema or the current zarf.dev/v1beta1 schema.
func writeDefinition(dir string, name string, uid int, comps []compSpec, beta bool) error {
	var b strings.Builder
	if beta {
		b.WriteString("apiVersion: zarf.dev/v1beta1\n")
	}
	fmt.Fprintf(&b, "kind: ZarfPackageConfig\nmetadata:\n  name: %s\n  version: 0.0.1\n  description: uid-%d\n  architecture: amd64\ncomponents:\n", name, uid)
	for _, c := range comps {
		if err := os.MkdirAll(filepath.Join(dir, c.Name), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, c.Name, "data.bin"), c.Data, 0o644); err != nil {
			return err
		}
		if beta {
			fmt.Fprintf(&b, "  - name: %s\n    optional: %t\n    files:\n      - source: %s/data.bin\n        destination: /tmp/zarf-antithesis/%s/data.bin\n", c.Name, !c.Required, c.Name, c.Name)
		} else {
			fmt.Fprintf(&b, "  - name: %s\n    required: %t\n    files:\n      - source: %s/data.bin\n        target: /tmp/zarf-antithesis/%s/data.bin\n", c.Name, c.Required, c.Name, c.Name)
		}
	}
	return os.WriteFile(filepath.Join(dir, "zarf.yaml"), []byte(b.String()), 0o644)
}

// componentData reads data.bin out of a loaded package's component tarball.
func componentData(pl *layout.PackageLayout, comp string) ([]byte, error) {
	f, err := os.Open(filepath.Join(pl.DirPath(), "components", comp+".tar"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	tr := tar.NewReader(f)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil, fmt.Errorf("data.bin not found in component %s", comp)
		}
		if err != nil {
			return nil, err
		}
		if strings.HasSuffix(h.Name, "/data.bin") {
			return io.ReadAll(tr)
		}
	}
}

// uidOf returns the uid a loaded package was created with, or -1.
func uidOf(pl *layout.PackageLayout) int {
	var uid int
	if _, err := fmt.Sscanf(pl.Definition().Metadata.Description, "uid-%d", &uid); err != nil {
		return -1
	}
	return uid
}

// contentMismatch compares a loaded package with the package its uid names,
// and returns a description of the first difference, or "".
func contentMismatch(ctx context.Context, pl *layout.PackageLayout, rec *pkgRec) string {
	_ = ctx
	def := pl.Definition()
	if def.Metadata.Name != rec.Name {
		return fmt.Sprintf("name %q, want %q", def.Metadata.Name, rec.Name)
	}
	for _, c := range def.Components {
		want, ok := rec.Comps[c.Name]
		if !ok {
			return fmt.Sprintf("component %q is not in the published package", c.Name)
		}
		data, err := componentData(pl, c.Name)
		if err != nil {
			return fmt.Sprintf("component %q unreadable: %v", c.Name, err)
		}
		if got := sha(data); got != want.SHA {
			return fmt.Sprintf("component %q data sha %s, want %s", c.Name, got, want.SHA)
		}
	}
	return ""
}
