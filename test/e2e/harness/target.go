//go:build e2e

// Package harness is what every end-to-end test uses to reach Marmot, run plugins through it and compare what lands with a checked-in expectation. Tests read the target only from the env file named by MARMOT_E2E_TARGET (or the local stack's env file), so the same tests run against a local stack or a remote instance.
package harness

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// InfraPrefix starts the skip message of a test that could not run because its infrastructure failed, so the runner reports it as SKIP-INFRA rather than as a pass or an assertion failure.
const InfraPrefix = "SKIP-INFRA:"

// Target is the Marmot instance under test.
type Target struct {
	URL           string
	Auth          string
	APIKey        string
	AdminUser     string
	AdminPassword string
	MetricsURL    string
	Bin           string
	// Local is true when Marmot runs on this machine, so plugins reach fixtures on 127.0.0.1.
	Local bool
	vars  map[string]string
}

// Var returns any other value from the env file.
func (t *Target) Var(key string) string { return t.vars[key] }

var (
	targetOnce sync.Once
	target     *Target
	targetErr  error
)

// Root is the test/e2e directory.
func Root() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Dir(filepath.Dir(file))
}

// EnvPath is the env file the tests read.
func EnvPath() string {
	if p := os.Getenv("MARMOT_E2E_TARGET"); p != "" {
		return p
	}
	return filepath.Join(Root(), "stack", ".stack", "env")
}

// LoadTarget reads the env file once. A missing file means no stack is up, which is an infrastructure failure.
func LoadTarget(t testing.TB) *Target {
	t.Helper()
	targetOnce.Do(func() { target, targetErr = readTarget(EnvPath()) })
	if targetErr != nil {
		t.Skipf("%s %v", InfraPrefix, targetErr)
	}
	return target
}

func readTarget(path string) (*Target, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("no target env file at %s (run test/e2e/stack/stack.sh up or set MARMOT_E2E_TARGET): %w", path, err)
	}
	defer f.Close()
	vars := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if ok {
			vars[k] = v
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	t := &Target{
		URL:           strings.TrimRight(vars["MARMOT_URL"], "/"),
		Auth:          vars["MARMOT_AUTH"],
		APIKey:        vars["MARMOT_API_KEY"],
		AdminUser:     vars["MARMOT_ADMIN_USER"],
		AdminPassword: vars["MARMOT_ADMIN_PASSWORD"],
		MetricsURL:    vars["MARMOT_METRICS_URL"],
		Bin:           vars["MARMOT_BIN"],
		Local:         vars["MARMOT_E2E_LOCAL"] == "1",
		vars:          vars,
	}
	if t.URL == "" {
		return nil, fmt.Errorf("%s has no MARMOT_URL", path)
	}
	if t.Auth == "" {
		t.Auth = "apikey"
	}
	return t, nil
}
