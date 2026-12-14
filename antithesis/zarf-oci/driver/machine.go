package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/antithesishq/antithesis-sdk-go/assert"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"hegel.dev/go/hegel"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/registry"

	"github.com/zarf-dev/zarf/src/pkg/oci"
	"github.com/zarf-dev/zarf/src/pkg/packager"
	"github.com/zarf-dev/zarf/src/pkg/packager/filters"
	"github.com/zarf-dev/zarf/src/pkg/packager/layout"
	"github.com/zarf-dev/zarf/src/pkg/signing"
	"github.com/zarf-dev/zarf/src/pkg/zoci"
	"github.com/zarf-dev/zarf/src/types"
)

const (
	namespace = "pkgs"
	opTimeout = 30 * time.Second
	poolSize  = 6
)

var (
	pkgNames  = []string{"alpha", "beta"}
	tags      = []string{"t1", "t2"}
	compNames = []string{"core", "extra", "docs", "tools"}
	remoteOpt = types.RemoteOptions{PlainHTTP: true}
)

type machine struct {
	ctx        context.Context
	work       string
	registries []string
	keys       keySet

	mu      sync.Mutex
	nextUID int
	pkgs    map[int]*pkgRec // every package created, by uid
	pool    []int           // uids whose layout is still on disk
	hist    map[string]*history
	tamperN int
	pruned  time.Time
}

func newMachine(ctx context.Context, work string, registries []string, keys keySet) *machine {
	slog.Info("starting a new state machine")
	return &machine{
		ctx: ctx, work: work, registries: registries, keys: keys,
		pkgs: map[int]*pkgRec{}, hist: map[string]*history{},
	}
}

func refKey(reg, name, tag string) string { return fmt.Sprintf("%s/%s/%s:%s", reg, namespace, name, tag) }

// allowedLocked returns the uids a read of key during [rs, re] may observe.
// A copy's candidates are whatever its source could hold while it ran.
// m.mu must be held.
func (m *machine) allowedLocked(key string, rs, re time.Time, depth int) map[int]bool {
	out := map[int]bool{}
	if depth > 4 {
		return out
	}
	for _, w := range m.histFor(key).visible(rs, re) {
		for _, c := range w.Cands {
			out[c] = true
		}
		if w.Src != "" {
			end := w.End
			if end.IsZero() || end.After(re) {
				end = re
			}
			for c := range m.allowedLocked(w.Src, w.Sent, end, depth+1) {
				out[c] = true
			}
		}
	}
	return out
}

func (m *machine) histFor(key string) *history {
	h := m.hist[key]
	if h == nil {
		h = &history{}
		m.hist[key] = h
	}
	return h
}

// --- create -----------------------------------------------------------------

// RuleCreate creates a new package with unique component data, signed or not.
func (m *machine) RuleCreate(tc hegel.TestCase) {
	m.maybePrune()
	m.mu.Lock()
	m.nextUID++
	uid := m.nextUID
	m.mu.Unlock()

	name := hegel.Draw(tc, hegel.SampledFrom(pkgNames))
	signed := hegel.Draw(tc, hegel.Booleans())
	beta := hegel.Draw(tc, hegel.Booleans())
	n := hegel.Draw(tc, hegel.Integers(1, len(compNames)))
	var comps []compSpec
	for i := 0; i < n; i++ {
		size := hegel.Draw(tc, hegel.SampledFrom([]int{16, 1024, 64 * 1024, 1024 * 1024}))
		unit := []byte(fmt.Sprintf("uid-%d-%s-", uid, compNames[i]))
		data := bytes.Repeat(unit, size/len(unit)+1)[:size]
		comps = append(comps, compSpec{Name: compNames[i], Required: i == 0 || hegel.Draw(tc, hegel.Booleans()), Data: data, SHA: sha(data)})
	}

	src := filepath.Join(m.work, "src", fmt.Sprint(uid))
	out := filepath.Join(m.work, "out", fmt.Sprint(uid))
	defer os.RemoveAll(src)
	if err := writeDefinition(src, name, uid, comps, beta); err != nil {
		tc.Note(fmt.Sprintf("write definition: %v", err))
		return
	}
	must(os.MkdirAll(out, 0o755))
	opts := packager.CreateOptions{SkipSBOM: true, Architecture: "amd64", SkipVersionCheck: true, CachePath: filepath.Join(m.work, "cache")}
	if signed {
		so := signing.DefaultSignBlobOptions()
		so.Key = m.keys.PrivA
		so.Password = keyPassword
		opts.SignBlobOptions = &so
	}
	tarPath, err := packager.Create(m.ctx, src, out, opts)
	assert.Always(err == nil, "creating a package from a valid definition succeeds", map[string]any{"uid": uid, "v1beta1": beta, "error": errStr(err)})
	assert.Sometimes(err == nil && beta, "a zarf.dev/v1beta1 package is created", nil)
	if err != nil {
		return
	}
	digest, err := packager.PackageDigest(m.ctx, tarPath, packager.PackageDigestOptions{Architecture: "amd64"})
	assert.Always(err == nil, "the digest of a created package can be computed", map[string]any{"uid": uid, "error": errStr(err)})
	if err != nil {
		return
	}
	pl, err := layout.LoadFromTar(m.ctx, tarPath, layout.PackageLayoutOptions{VerificationStrategy: layout.VerifyNever})
	assert.Always(err == nil, "a created package loads from its tarball", map[string]any{"uid": uid, "error": errStr(err)})
	if err != nil {
		return
	}
	assert.Always(pl.IsSigned() == signed, "a package is signed exactly when created with a signing key", map[string]any{"uid": uid, "signed": signed})

	rec := &pkgRec{UID: uid, Name: name, Signed: signed, Comps: map[string]compSpec{}, Digest: digest, Tar: tarPath, Layout: pl}
	for _, c := range comps {
		rec.Comps[c.Name] = compSpec{Name: c.Name, Required: c.Required, SHA: c.SHA}
	}

	m.mu.Lock()
	m.pkgs[uid] = rec
	m.pool = append(m.pool, uid)
	var evict []*pkgRec
	for len(m.pool) > poolSize {
		evict = append(evict, m.pkgs[m.pool[0]])
		m.pool = m.pool[1:]
	}
	m.mu.Unlock()
	// Evicted packages may still be in use by a publish in flight; give
	// them time before deleting their files.
	for _, e := range evict {
		e := e
		time.AfterFunc(2*opTimeout, func() {
			_ = e.Layout.Cleanup()
			_ = os.RemoveAll(filepath.Dir(e.Tar))
		})
	}
}

func (m *machine) poolPkg(tc hegel.TestCase) *pkgRec {
	m.mu.Lock()
	pool := append([]int(nil), m.pool...)
	m.mu.Unlock()
	if len(pool) == 0 {
		return nil
	}
	uid := hegel.Draw(tc, hegel.SampledFrom(pool))
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pkgs[uid]
}

// --- publish ----------------------------------------------------------------

// RulePublish publishes a pooled package to a registry under a contended tag.
func (m *machine) RulePublish(tc hegel.TestCase) {
	rec := m.poolPkg(tc)
	if rec == nil {
		return
	}
	reg := hegel.Draw(tc, hegel.SampledFrom(m.registries))
	tag := hegel.Draw(tc, hegel.SampledFrom(tags))
	retries := hegel.Draw(tc, hegel.Integers(1, 3))
	conc := hegel.Draw(tc, hegel.Integers(1, 3))
	key := refKey(reg, rec.Name, tag)

	w := &write{Cands: []int{rec.UID}, Sent: time.Now()}
	m.mu.Lock()
	h := m.histFor(key)
	h.Writes = append(h.Writes, w)
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(m.ctx, opTimeout)
	defer cancel()
	dst := registry.Reference{Registry: reg, Repository: namespace}
	ref, err := packager.PublishPackage(ctx, rec.Layout, dst, packager.PublishPackageOptions{
		OCIConcurrency: conc, Retries: retries, RemoteOptions: remoteOpt, Tag: tag,
	})

	m.mu.Lock()
	w.End = time.Now()
	w.OK = err == nil
	m.mu.Unlock()
	if err != nil {
		tc.Note(fmt.Sprintf("publish uid-%d to %s failed: %v", rec.UID, key, err))
		return
	}
	assert.Always(ref.String() == key, "a publish returns the reference it wrote", map[string]any{"got": ref.String(), "want": key})
	m.maybePrune()
}

// --- pull -------------------------------------------------------------------

type verifyMode struct {
	Strategy layout.VerificationStrategy
	Key      string // "", "A" or "B"
}

func strategyName(s layout.VerificationStrategy) string {
	switch s {
	case layout.VerifyAlways:
		return "always"
	case layout.VerifyNever:
		return "never"
	default:
		return "if-possible"
	}
}

// sigAllows reports whether Zarf may return a package with this signed state
// under this verification mode, per layout.LoadFromDir's documented policy.
func sigAllows(v verifyMode, signed bool) bool {
	switch {
	case v.Strategy == layout.VerifyNever:
		return true
	case v.Key == "B":
		return false // wrong key: a signed package fails, an unsigned one has material but no signature
	case v.Key == "A":
		return signed
	case v.Strategy == layout.VerifyAlways:
		return false // no material
	default:
		return true // if-possible with no material
	}
}

func (m *machine) verifyOpts(v verifyMode) *signing.VerifyBlobOptions {
	o := signing.DefaultVerifyBlobOptions()
	switch v.Key {
	case "A":
		o.Key = m.keys.PubA
	case "B":
		o.Key = m.keys.PubB
	}
	return &o
}

type pullResult struct {
	pl  *layout.PackageLayout
	err error
	rs  time.Time
	re  time.Time
}

func (m *machine) pull(ref string, filter filters.ComponentFilterStrategy, v verifyMode, timeout time.Duration) pullResult {
	ctx, cancel := context.WithTimeout(m.ctx, timeout)
	defer cancel()
	r := pullResult{rs: time.Now()}
	r.pl, r.err = packager.LoadPackage(ctx, ref, packager.LoadOptions{
		Architecture:         "amd64",
		VerifyBlobOptions:    m.verifyOpts(v),
		VerificationStrategy: v.Strategy,
		Filter:               filter,
		OCIConcurrency:       3,
		CachePath:            filepath.Join(m.work, "cache"),
		RemoteOptions:        remoteOpt,
	})
	r.re = time.Now()
	return r
}

// checkPulled judges a successful pull of key against the model. requested is
// the component selection, nil for all.
func (m *machine) checkPulled(key string, r pullResult, requested []string, v verifyMode, phase string) {
	pl := r.pl
	uid := uidOf(pl)
	m.mu.Lock()
	h := m.histFor(key)
	allowed := m.allowedLocked(key, r.rs, r.re, 0)
	overlap := h.overlapping(r.rs, r.re)
	rec := m.pkgs[uid]
	m.mu.Unlock()

	details := map[string]any{"ref": key, "uid": uid, "allowed": keysOf(allowed), "phase": phase, "pull_start": r.rs.Format(time.RFC3339Nano), "pull_end": r.re.Format(time.RFC3339Nano)}
	assert.Always(rec != nil && allowed[uid], "a pulled package is one that was published to that tag", details)
	if rec == nil {
		return
	}
	mm := contentMismatch(m.ctx, pl, rec)
	details["mismatch"] = mm
	assert.Always(mm == "", "a pulled package's contents match the package that was published", details)

	details["reported_digest"] = pl.Digest()
	details["content_digest"] = rec.Digest
	assert.Always(pl.Digest() == rec.Digest, "the digest Zarf reports for a pulled package is the digest of the package it returned", details)

	details["signed"] = rec.Signed
	details["strategy"] = strategyName(v.Strategy)
	details["key"] = v.Key
	assert.Always(sigAllows(v, rec.Signed), "a package is returned only when its signature satisfies the verification policy", details)

	// Component selection.
	got := map[string]bool{}
	for _, c := range pl.Definition().Components {
		got[c.Name] = true
	}
	var missing, extra []string
	for name, c := range rec.Comps {
		want := requested == nil || matches(requested, name)
		if want && !got[name] {
			missing = append(missing, name)
		}
		if !want && got[name] && !c.Required {
			extra = append(extra, name)
		}
	}
	details["missing"] = missing
	details["extra"] = extra
	details["requested"] = requested
	assert.Always(len(missing) == 0 && len(extra) == 0, "a pull returns exactly the selected components", details)

	if phase == "rule" {
		assert.Sometimes(overlap, "a pull succeeds while a publish to the same tag is in flight", details)
		assert.Sometimes(requested != nil, "a partial pull succeeds", details)
		assert.Sometimes(rec.Signed && v.Key == "A" && v.Strategy == layout.VerifyAlways, "a signed package is pulled with strict verification", details)
	}
}

func matches(requested []string, name string) bool {
	for _, r := range requested {
		if r == name {
			return true
		}
	}
	return false
}

func keysOf(s map[int]bool) []int {
	var out []int
	for k := range s {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}

func errStr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (m *machine) drawVerify(tc hegel.TestCase) verifyMode {
	return verifyMode{
		Strategy: hegel.Draw(tc, hegel.SampledFrom([]layout.VerificationStrategy{layout.VerifyIfPossible, layout.VerifyAlways, layout.VerifyNever})),
		Key:      hegel.Draw(tc, hegel.SampledFrom([]string{"", "A", "B"})),
	}
}

// RulePull pulls a tag, fully or partially, under a drawn verification mode.
func (m *machine) RulePull(tc hegel.TestCase) {
	reg := hegel.Draw(tc, hegel.SampledFrom(m.registries))
	name := hegel.Draw(tc, hegel.SampledFrom(pkgNames))
	tag := hegel.Draw(tc, hegel.SampledFrom(tags))
	key := refKey(reg, name, tag)

	var requested []string
	filter := filters.Empty()
	if hegel.Draw(tc, hegel.WeightedBooleans(0.4)) {
		for _, c := range compNames {
			if hegel.Draw(tc, hegel.Booleans()) {
				requested = append(requested, c)
			}
		}
		if len(requested) == 0 {
			requested = []string{compNames[0]}
		}
		filter = filters.BySelectState(strings.Join(requested, ","))
	}
	v := m.drawVerify(tc)
	r := m.pull(key, filter, v, opTimeout)
	if r.err != nil {
		tc.Note(fmt.Sprintf("pull %s failed: %v", key, r.err))
		return
	}
	defer r.pl.Cleanup()
	m.checkPulled(key, r, requested, v, "rule")
}

// --- copy -------------------------------------------------------------------

// RuleCopy copies a tag from one registry to the other with PublishFromOCI.
func (m *machine) RuleCopy(tc hegel.TestCase) {
	i := hegel.Draw(tc, hegel.Integers(0, len(m.registries)-1))
	src, dst := m.registries[i], m.registries[1-i]
	name := hegel.Draw(tc, hegel.SampledFrom(pkgNames))
	tag := hegel.Draw(tc, hegel.SampledFrom(tags))
	srcKey, dstKey := refKey(src, name, tag), refKey(dst, name, tag)

	w := &write{Src: srcKey, Sent: time.Now()}
	m.mu.Lock()
	h := m.histFor(dstKey)
	h.Writes = append(h.Writes, w)
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(m.ctx, opTimeout)
	defer cancel()
	srcRef, _ := registry.ParseReference(srcKey)
	dstRef, _ := registry.ParseReference(dstKey)
	err := packager.PublishFromOCI(ctx, srcRef, dstRef, packager.PublishFromOCIOptions{
		OCIConcurrency: 2, Architecture: "amd64", Retries: hegel.Draw(tc, hegel.Integers(1, 3)), RemoteOptions: remoteOpt,
	})
	end := time.Now()

	m.mu.Lock()
	cands := keysOf(m.allowedLocked(srcKey, w.Sent, end, 0))
	// Freeze the candidates: the source's history will be pruned later.
	w.Cands = cands
	w.Src = ""
	w.End = end
	w.OK = err == nil
	m.mu.Unlock()
	if err != nil {
		tc.Note(fmt.Sprintf("copy %s -> %s failed: %v", srcKey, dstKey, err))
		return
	}
	assert.Always(len(cands) > 0, "a copy succeeds only from a tag that was published", map[string]any{"src": srcKey, "dst": dstKey})
	assert.Sometimes(true, "a package is copied between registries", nil)
}

// --- digest -----------------------------------------------------------------

// RuleDigest asks Zarf for a tag's digest without pulling it.
func (m *machine) RuleDigest(tc hegel.TestCase) {
	reg := hegel.Draw(tc, hegel.SampledFrom(m.registries))
	name := hegel.Draw(tc, hegel.SampledFrom(pkgNames))
	tag := hegel.Draw(tc, hegel.SampledFrom(tags))
	key := refKey(reg, name, tag)
	ctx, cancel := context.WithTimeout(m.ctx, opTimeout)
	defer cancel()
	rs := time.Now()
	d, err := packager.PackageDigest(ctx, key, packager.PackageDigestOptions{Architecture: "amd64", RemoteOptions: remoteOpt})
	re := time.Now()
	if err != nil {
		tc.Note(fmt.Sprintf("digest %s failed: %v", key, err))
		return
	}
	m.mu.Lock()
	allowed := m.allowedLocked(key, rs, re, 0)
	var digests []string
	ok := false
	for uid := range allowed {
		if rec := m.pkgs[uid]; rec != nil {
			digests = append(digests, rec.Digest)
			ok = ok || rec.Digest == d
		}
	}
	m.mu.Unlock()
	assert.Always(ok, "a tag's remote digest equals the local digest of a package published to it", map[string]any{"ref": key, "digest": d, "allowed_digests": digests, "allowed": keysOf(allowed)})
}

// --- tamper -----------------------------------------------------------------

const titleAnnotation = "org.opencontainers.image.title"

// RuleTamper builds a manifest that mixes the layers of two packages
// published to the same repository, pushes it under a fresh tag, and checks
// that Zarf refuses to load it unless the mix is in fact one whole package.
func (m *machine) RuleTamper(tc hegel.TestCase) {
	if !hegel.Draw(tc, hegel.WeightedBooleans(0.3)) {
		return
	}
	reg := hegel.Draw(tc, hegel.SampledFrom(m.registries))
	name := hegel.Draw(tc, hegel.SampledFrom(pkgNames))
	ctx, cancel := context.WithTimeout(m.ctx, opTimeout)
	defer cancel()

	r, err := zoci.NewRemote(ctx, refKey(reg, name, tags[0]), oci.PlatformForArch("amd64"), zoci.RemoteClientOptions{RemoteOptions: remoteOpt})
	if err != nil {
		tc.Note(fmt.Sprintf("tamper remote: %v", err))
		return
	}
	repo := r.Repo()
	// Zarf publishes an index with one manifest per platform.
	fetch := func(tag string) (*ocispec.Index, *ocispec.Manifest, error) {
		desc, err := repo.Resolve(ctx, tag)
		if err != nil {
			return nil, nil, err
		}
		b, err := content.FetchAll(ctx, repo, desc)
		if err != nil {
			return nil, nil, err
		}
		var idx ocispec.Index
		if err := json.Unmarshal(b, &idx); err != nil {
			return nil, nil, err
		}
		if len(idx.Manifests) != 1 {
			return nil, nil, fmt.Errorf("index of %s has %d manifests", tag, len(idx.Manifests))
		}
		mb, err := content.FetchAll(ctx, repo, idx.Manifests[0])
		if err != nil {
			return nil, nil, err
		}
		var man ocispec.Manifest
		return &idx, &man, json.Unmarshal(mb, &man)
	}
	idxA, a, errA := fetch(tags[0])
	_, b, errB := fetch(tags[1])
	if errA != nil || errB != nil {
		tc.Note(fmt.Sprintf("tamper fetch: %v %v", errA, errB))
		return
	}
	bLayers := map[string]ocispec.Descriptor{}
	for _, l := range b.Layers {
		bLayers[l.Annotations[titleAnnotation]] = l
	}
	aLayers := map[string]ocispec.Descriptor{}
	for _, l := range a.Layers {
		aLayers[l.Annotations[titleAnnotation]] = l
	}
	swapped, changed := 0, 0
	out := *a
	out.Layers = append([]ocispec.Descriptor(nil), a.Layers...)
	for i, l := range out.Layers {
		bl, ok := bLayers[l.Annotations[titleAnnotation]]
		if !ok || !hegel.Draw(tc, hegel.Booleans()) {
			continue
		}
		swapped++
		if bl.Digest != l.Digest {
			changed++
		}
		out.Layers[i] = bl
	}
	if changed == 0 {
		return
	}

	// The package Zarf will load is the one whose zarf.yaml layer ended up
	// in the manifest. Zarf pulls the metadata layers and that package's
	// component layers; other layers are never read.
	final := map[string]ocispec.Descriptor{}
	for _, l := range out.Layers {
		final[l.Annotations[titleAnnotation]] = l
	}
	owner := aLayers
	if final["zarf.yaml"].Digest == bLayers["zarf.yaml"].Digest {
		owner = bLayers
	}
	var missing, mixed []string
	for t, l := range owner {
		// Signature files are not covered by checksums, and this pull uses
		// --verify never, so a swapped signature is expected to load.
		if !strings.HasPrefix(t, "components/") && t != "zarf.yaml" && t != "checksums.txt" {
			continue
		}
		fl, ok := final[t]
		switch {
		case !ok:
			missing = append(missing, t)
		case fl.Digest != l.Digest:
			mixed = append(mixed, t)
		}
	}

	mb, err := json.Marshal(out)
	must(err)
	m.mu.Lock()
	m.tamperN++
	tag := fmt.Sprintf("tamper-%d", m.tamperN)
	m.mu.Unlock()
	desc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageManifest, mb)
	if err := repo.Push(ctx, desc, bytes.NewReader(mb)); err != nil {
		tc.Note(fmt.Sprintf("tamper push manifest: %v", err))
		return
	}
	idx := *idxA
	idx.Manifests = []ocispec.Descriptor{idxA.Manifests[0]}
	idx.Manifests[0].Digest = desc.Digest
	idx.Manifests[0].Size = desc.Size
	ib, err := json.Marshal(idx)
	must(err)
	idesc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, ib)
	if err := repo.PushReference(ctx, idesc, bytes.NewReader(ib), tag); err != nil {
		tc.Note(fmt.Sprintf("tamper push index: %v", err))
		return
	}
	key := refKey(reg, name, tag)
	res := m.pull(key, filters.Empty(), verifyMode{Strategy: layout.VerifyNever}, opTimeout)
	details := map[string]any{"ref": key, "swapped": swapped, "changed": changed, "missing": missing, "mixed": mixed, "error": errStr(res.err)}
	if res.err == nil {
		defer res.pl.Cleanup()
		details["uid"] = uidOf(res.pl)
	}
	switch {
	case len(missing) > 0:
		// Known finding 1 (repro/01-missing-component-layer.sh).
		assert.Always(res.err != nil, "a package whose manifest lacks one of its component layers is rejected", details)
	case len(mixed) > 0:
		assert.Always(res.err != nil, "a package whose layers mix two packages is rejected", details)
		assert.Sometimes(res.err != nil, "a package with mixed layers is rejected", details)
	case res.err == nil:
		m.mu.Lock()
		rec := m.pkgs[uidOf(res.pl)]
		m.mu.Unlock()
		mm := "unknown uid"
		if rec != nil {
			mm = contentMismatch(m.ctx, res.pl, rec)
		}
		details["mismatch"] = mm
		assert.Always(mm == "", "a package rebuilt from another package's layers loads as that package", details)
	}
}

// --- quiescent --------------------------------------------------------------

// InvariantQuiescent runs with faults paused: once the registries serve
// again, every tag with an acknowledged publish must pull, and match.
func (m *machine) InvariantQuiescent(tc hegel.TestCase) {
	deadline := time.Now().Add(90 * time.Second)
	for _, reg := range m.registries {
		for registryUp(reg, 2*time.Second) != nil {
			if time.Now().After(deadline) {
				assert.Unreachable("registries serve requests within 90s of faults stopping", map[string]any{"registry": reg})
				return
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	slog.Info("quiescent check: assertions start")
	m.mu.Lock()
	var keys []string
	for k, h := range m.hist {
		if h.hasAcked() {
			keys = append(keys, k)
		}
	}
	m.mu.Unlock()
	sort.Strings(keys)
	for _, key := range keys {
		// Containers restarted just before faults paused may take a moment
		// to resolve and serve again: retry for up to 60s.
		var r pullResult
		for attempt, until := 0, time.Now().Add(60*time.Second); ; attempt++ {
			r = m.pull(key, filters.Empty(), verifyMode{Strategy: layout.VerifyIfPossible}, 30*time.Second)
			if r.err == nil || time.Now().After(until) {
				break
			}
			time.Sleep(time.Duration(attempt+1) * 500 * time.Millisecond)
		}
		assert.Always(r.err == nil, "after faults stop, every tag with an acknowledged publish can be pulled", map[string]any{"ref": key, "error": errStr(r.err)})
		if r.err != nil {
			continue
		}
		m.checkPulled(key, r, nil, verifyMode{Strategy: layout.VerifyIfPossible}, "quiescent")
		r.pl.Cleanup()
	}
	assert.Sometimes(len(keys) > 0, "a quiescent check pulls published tags", map[string]any{"tags": len(keys)})
}

func (m *machine) maybePrune() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if time.Since(m.pruned) < 10*time.Second {
		return
	}
	m.pruned = time.Now()
	// Zarf leaks a temp dir on every failed OCI load (FINDINGS.md #3); remove
	// old ones so they can't fill the disk. Nothing in flight is this old.
	// Pooled packages' layouts also live there, and must be kept.
	keep := map[string]bool{}
	for _, rec := range m.pkgs {
		if rec.Layout != nil {
			keep[filepath.Base(rec.Layout.DirPath())] = true
		}
	}
	if entries, err := os.ReadDir(filepath.Join(m.work, "tmp")); err == nil {
		for _, e := range entries {
			if keep[e.Name()] {
				continue
			}
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > 3*opTimeout {
				_ = os.RemoveAll(filepath.Join(m.work, "tmp", e.Name()))
			}
		}
	}
	horizon := time.Now().Add(-2 * 90 * time.Second)
	for _, h := range m.hist {
		h.prune(horizon)
	}
}
