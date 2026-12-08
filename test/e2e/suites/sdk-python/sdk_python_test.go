//go:build e2e

// Package sdkpython runs the Python SDK's own smoke test (sdk/python/tests/test_e2e_smoke.py) with uv against the target and reports each of its steps as a test here, so an expected failure can name one step rather than the whole SDK. A missing uv, or a uv sync that cannot fetch packages, is SKIP-INFRA.
package sdkpython

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

type testcase struct {
	Name    string    `xml:"name,attr"`
	Failure *xmlFault `xml:"failure"`
	Error   *xmlFault `xml:"error"`
	Skipped *xmlFault `xml:"skipped"`
}

type xmlFault struct {
	Message string `xml:"message,attr"`
	Text    string `xml:",chardata"`
}

var (
	once  sync.Once
	cases map[string]testcase
	log   string
	infra string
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

// run syncs the SDK's environment and runs its smoke test once with a JUnit report, keeping the outcome of each test function.
func run(t *testing.T) {
	harness.LoadTarget(t)
	report := filepath.Join(os.TempDir(), fmt.Sprintf("marmot-e2e-sdk-python-%d.xml", os.Getpid()))
	once.Do(func() {
		env, err := filepath.Abs(harness.EnvPath())
		if err != nil {
			infra = err.Error()
			return
		}
		uv, err := exec.LookPath("uv")
		if err != nil {
			infra = "uv is not on PATH"
			return
		}
		dir := filepath.Join(harness.Root(), "..", "..", "sdk", "python")
		if out, err := command(dir, nil, 10*time.Minute, uv, "sync", "--all-extras", "--frozen"); err != nil {
			infra = fmt.Sprintf("uv sync in sdk/python: %v\n%s", err, out)
			return
		}
		defer os.Remove(report)
		out, _ := command(dir, []string{"MARMOT_E2E_TARGET=" + env}, 10*time.Minute, uv, "run", "--frozen", "pytest", "-p", "no:cacheprovider", "--junitxml="+report, "tests/test_e2e_smoke.py")
		log = out
		raw, err := os.ReadFile(report)
		if err != nil {
			return
		}
		var doc struct {
			Cases []testcase `xml:"testsuite>testcase"`
		}
		if err := xml.Unmarshal(raw, &doc); err != nil {
			log += "\ndecoding the JUnit report: " + err.Error()
			return
		}
		cases = map[string]testcase{}
		for _, c := range doc.Cases {
			cases[c.Name] = c
		}
	})
}

func check(t *testing.T, name string) {
	t.Helper()
	run(t)
	if infra != "" {
		t.Skipf("%s %s", harness.InfraPrefix, infra)
	}
	c, ok := cases[name]
	switch {
	case !ok:
		t.Fatalf("the SDK smoke test reported no %s\n%s", name, tail(log))
	case c.Skipped != nil:
		t.Fatalf("%s was skipped, which is not a pass: %s", name, c.Skipped.Message)
	case c.Failure != nil:
		t.Fatalf("%s failed: %s\n%s", name, c.Failure.Message, tail(c.Failure.Text))
	case c.Error != nil:
		t.Fatalf("%s errored: %s\n%s", name, c.Error.Message, tail(c.Error.Text))
	}
}

func tail(s string) string {
	if len(s) > 4000 {
		return "…" + s[len(s)-4000:]
	}
	return s
}

func TestAuthenticate(t *testing.T) { check(t, "test_authenticate") }
func TestCreate(t *testing.T)       { check(t, "test_create") }
func TestRead(t *testing.T)         { check(t, "test_read") }
func TestSearch(t *testing.T)       { check(t, "test_search") }
func TestLineage(t *testing.T)      { check(t, "test_lineage") }
func TestBatch(t *testing.T)        { check(t, "test_batch") }
func TestDelete(t *testing.T)       { check(t, "test_delete") }
