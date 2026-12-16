//go:build e2e

// Package sdkts runs the TypeScript SDK's own smoke test (sdk/ts/tests/e2e-smoke.test.ts) with vitest against the target and reports each of its steps as a test here, so an expected failure can name one step rather than the whole SDK. A missing node or pnpm, or a pnpm install that cannot fetch packages, is SKIP-INFRA.
package sdkts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
	netfail "github.com/marmotdata/marmot/test/e2e/harness/infra"
)

type assertion struct {
	Title           string   `json:"title"`
	Status          string   `json:"status"`
	FailureMessages []string `json:"failureMessages"`
}

var (
	once  sync.Once
	cases map[string]assertion
	log   string
	infra string
	// setup is a failure to prepare the SDK that is not infrastructure, which fails every step.
	setup string
)

func command(dir string, env []string, timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	err := cmd.Run()
	return b.String(), err
}

// run installs the SDK's packages when they are missing and runs its smoke test once with vitest's JSON reporter, keeping the outcome of each test.
func run(t *testing.T) {
	harness.LoadTarget(t)
	once.Do(func() {
		env, err := filepath.Abs(harness.EnvPath())
		if err != nil {
			infra = err.Error()
			return
		}
		for _, tool := range []string{"node", "pnpm"} {
			if _, err := exec.LookPath(tool); err != nil {
				infra = tool + " is not on PATH"
				return
			}
		}
		dir := filepath.Join(harness.Root(), "..", "..", "sdk", "ts")
		if _, err := os.Stat(filepath.Join(dir, "node_modules", "vitest")); err != nil {
			if out, err := command(dir, nil, 10*time.Minute, "pnpm", "install", "--frozen-lockfile"); err != nil {
				// A download that could not reach the network is infrastructure; a lockfile that no longer installs is the repository's fault.
				msg := fmt.Sprintf("pnpm install in sdk/ts: %v\n%s", err, out)
				if netfail.Is(out) {
					infra = msg
				} else {
					setup = msg
				}
				return
			}
		}
		report := filepath.Join(os.TempDir(), fmt.Sprintf("marmot-e2e-sdk-ts-%d.json", os.Getpid()))
		defer os.Remove(report)
		out, _ := command(dir, []string{"MARMOT_E2E_TARGET=" + env, "CI=1"}, 10*time.Minute, "pnpm", "exec", "vitest", "run", "tests/e2e-smoke.test.ts", "--reporter=json", "--outputFile="+report)
		log = out
		raw, err := os.ReadFile(report)
		if err != nil {
			return
		}
		var doc struct {
			TestResults []struct {
				AssertionResults []assertion `json:"assertionResults"`
			} `json:"testResults"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			log += "\ndecoding the vitest report: " + err.Error()
			return
		}
		cases = map[string]assertion{}
		for _, f := range doc.TestResults {
			for _, a := range f.AssertionResults {
				cases[a.Title] = a
			}
		}
	})
}

func check(t *testing.T, name string) {
	t.Helper()
	run(t)
	if infra != "" {
		t.Skipf("%s %s", harness.InfraPrefix, infra)
	}
	if setup != "" {
		t.Fatal(setup)
	}
	a, ok := cases[name]
	switch {
	case !ok:
		t.Fatalf("the SDK smoke test reported no step %q\n%s", name, tail(log))
	case a.Status == "passed":
	case a.Status == "skipped" || a.Status == "pending" || a.Status == "todo":
		t.Fatalf("step %q was %s, which is not a pass", name, a.Status)
	default:
		t.Fatalf("step %q ended %s:\n%s", name, a.Status, tail(strings.Join(a.FailureMessages, "\n")))
	}
}

func tail(s string) string {
	if len(s) > 4000 {
		return "…" + s[len(s)-4000:]
	}
	return s
}

func TestAuthenticate(t *testing.T) { check(t, "authenticate") }
func TestCreate(t *testing.T)       { check(t, "create") }
func TestRead(t *testing.T)         { check(t, "read") }
func TestSearch(t *testing.T)       { check(t, "search") }
func TestLineage(t *testing.T)      { check(t, "lineage") }
func TestBatch(t *testing.T)        { check(t, "batch") }
func TestDelete(t *testing.T)       { check(t, "delete") }
