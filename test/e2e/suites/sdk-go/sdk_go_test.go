//go:build e2e

// Package sdkgo runs the Go SDK's own smoke test (sdk/go/e2e_test.go) against the target and reports each of its steps as a test here, so an expected failure can name one step rather than the whole SDK.
package sdkgo

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

type step struct {
	status string
	output strings.Builder
}

var (
	once  sync.Once
	steps map[string]*step
	log   string
	infra string
)

// run runs go test -json on the SDK's smoke test once and keeps the outcome of each subtest.
func run(t *testing.T) {
	harness.LoadTarget(t)
	once.Do(func() {
		env, err := filepath.Abs(harness.EnvPath())
		if err != nil {
			infra = err.Error()
			return
		}
		goBin, err := exec.LookPath("go")
		if err != nil {
			infra = "go is not on PATH"
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, goBin, "test", "-json", "-count=1", "-run", "^TestE2ESmoke$", ".")
		cmd.Dir = filepath.Join(harness.Root(), "..", "..", "sdk", "go")
		cmd.Env = append(os.Environ(), "GOWORK=off", "MARMOT_E2E_TARGET="+env)
		var out, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &stderr
		_ = cmd.Run()
		log = stderr.String()
		steps = map[string]*step{}
		sc := bufio.NewScanner(&out)
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		for sc.Scan() {
			var ev struct{ Action, Test, Output string }
			if json.Unmarshal(sc.Bytes(), &ev) != nil {
				log += sc.Text() + "\n"
				continue
			}
			name, ok := strings.CutPrefix(ev.Test, "TestE2ESmoke/")
			if !ok {
				if ev.Output != "" {
					log += ev.Output
				}
				continue
			}
			s := steps[name]
			if s == nil {
				s = &step{}
				steps[name] = s
			}
			s.output.WriteString(ev.Output)
			if ev.Action == "pass" || ev.Action == "fail" || ev.Action == "skip" {
				s.status = ev.Action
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
	s := steps[name]
	switch {
	case s == nil:
		t.Fatalf("the SDK smoke test reported no step %q\n%s", name, tail(log))
	case s.status == "pass":
	case s.status == "skip":
		t.Fatalf("step %q was skipped, which is not a pass\n%s", name, s.output.String())
	default:
		t.Fatalf("step %q ended %q\n%s", name, s.status, s.output.String())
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
