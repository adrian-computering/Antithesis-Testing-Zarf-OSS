// Command driver is the Antithesis workload driver for Zarf's package
// lifecycle against OCI registries: create, sign, publish, pull (full and
// partial), copy between registries, digest, and tamper detection.
//
// It calls Zarf's own Go library in-process, so Zarf's code is part of the
// instrumented binary.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/antithesishq/antithesis-sdk-go/assert"
	"github.com/antithesishq/antithesis-sdk-go/lifecycle"
	"hegel.dev/go/hegel"

	"github.com/zarf-dev/zarf/src/config"
	"github.com/zarf-dev/zarf/src/pkg/logger"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	work := env("WORK_DIR", "/work")
	registries := []string{env("REG1", "reg1:5000"), env("REG2", "reg2:5000")}

	for _, d := range []string{"tmp", "src", "out", "cache", "keys"} {
		must(os.MkdirAll(filepath.Join(work, d), 0o755))
	}
	config.CommonOptions.TempDirectory = filepath.Join(work, "tmp")

	// Zarf logs at warn and above only, so the run's log stays small.
	l, err := logger.New(logger.Config{Level: logger.Warn, Format: logger.FormatConsole, Destination: os.Stderr})
	must(err)
	logger.SetDefault(l)
	ctx := logger.WithContext(context.Background(), l)

	keys, err := generateKeys(filepath.Join(work, "keys"))
	must(err)

	// Wait for every registry to serve its API.
	for _, r := range registries {
		waitRegistry(r)
	}

	lifecycle.SetupComplete(map[string]any{"registries": registries})

	last := ""
	for {
		if _, err := os.Stat("/workload-active"); err == nil {
			break
		} else if msg := err.Error(); msg != last {
			slog.Info("waiting for /workload-active", "err", msg)
			last = msg
		}
		time.Sleep(100 * time.Millisecond)
	}
	assert.Reachable("the workload starts", nil)

	// One model for the driver's whole life: the registries keep their
	// contents across hegel test cases, so the model must too.
	m := newMachine(ctx, work, registries, keys)
	hegel.Workload(func(tc hegel.TestCase) {
		hegel.RunStateful(tc, m,
			hegel.WithBoundedConcurrency(4),
			hegel.WithStatefulStepCount(math.MaxInt),
			hegel.WithPauseFaultsInvariants("InvariantQuiescent"),
		)
	}, hegel.WithPhases(hegel.PhaseGenerate), hegel.SuppressHealthCheck(hegel.AllHealthChecks()...))
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

// registryUp reports whether the registry answers its API base endpoint.
func registryUp(reg string, timeout time.Duration) error {
	c := http.Client{Timeout: timeout}
	resp, err := c.Get(fmt.Sprintf("http://%s/v2/", reg))
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

func waitRegistry(reg string) {
	last := ""
	for {
		err := registryUp(reg, 2*time.Second)
		if err == nil {
			slog.Info("registry is up", "registry", reg)
			return
		}
		if err.Error() != last {
			slog.Info("waiting for registry", "registry", reg, "err", err.Error())
			last = err.Error()
		}
		time.Sleep(200 * time.Millisecond)
	}
}
