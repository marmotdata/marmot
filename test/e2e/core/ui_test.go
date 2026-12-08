//go:build e2e

package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// TestUIJourneys runs the Playwright journeys in test/e2e/ui against the target: sign in, search, the asset page, lineage, run history, the glossary and settings. A missing pnpm, package install or browser, or a target that serves no UI, is SKIP-INFRA; a failing journey fails this test with its name and error.
func TestUIJourneys(t *testing.T) {
	c := harness.NewClient(t)
	if c.T.AdminPassword == "" || c.T.APIKey == "" {
		t.Skipf("%s the UI journeys need MARMOT_ADMIN_PASSWORD and MARMOT_API_KEY in the target env file", harness.InfraPrefix)
	}
	dir := filepath.Join(harness.Root(), "ui")
	pnpm, err := exec.LookPath("pnpm")
	if err != nil {
		t.Skipf("%s pnpm is not on PATH", harness.InfraPrefix)
	}
	if _, err := os.Stat(filepath.Join(dir, "node_modules", "@playwright", "test")); err != nil {
		if out, err := command(t, dir, nil, 5*time.Minute, pnpm, "install", "--frozen-lockfile"); err != nil {
			t.Skipf("%s installing the UI test packages: %v\n%s", harness.InfraPrefix, err, out)
		}
	}
	out, err := command(t, dir, nil, time.Minute, "node", "-e", "import('@playwright/test').then(m => console.log(m.chromium.executablePath()))")
	browser := strings.TrimSpace(out)
	if err != nil || browser == "" {
		t.Skipf("%s finding Playwright's Chromium: %v\n%s", harness.InfraPrefix, err, out)
	}
	if _, err := os.Stat(browser); err != nil {
		t.Skipf("%s Playwright's Chromium is not installed (run pnpm run install-browser in test/e2e/ui): %v", harness.InfraPrefix, err)
	}
	if !servesUI(t, c.T.URL) {
		t.Skipf("%s %s serves no UI; build the frontend into internal/staticfiles/build and Marmot with -tags production", harness.InfraPrefix, c.T.URL)
	}

	report := filepath.Join(t.TempDir(), "report.json")
	env := []string{
		"MARMOT_URL=" + c.T.URL, "MARMOT_API_KEY=" + c.T.APIKey,
		"MARMOT_ADMIN_USER=" + c.T.AdminUser, "MARMOT_ADMIN_PASSWORD=" + c.T.AdminPassword,
		"E2E_UI_REPORT=" + report, "CI=1",
	}
	out, runErr := command(t, dir, env, 15*time.Minute, pnpm, "exec", "playwright", "test")
	raw, err := os.ReadFile(report)
	if err != nil {
		t.Fatalf("playwright wrote no report (%v): %v\n%s", runErr, err, tail(out, 4000))
	}
	var r pwReport
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatalf("decoding the playwright report: %v", err)
	}
	if len(r.Errors) > 0 {
		t.Errorf("playwright reported errors outside any test: %s", r.Errors[0].Message)
	}
	ran := 0
	var walk func(s pwSuite, prefix string)
	walk = func(s pwSuite, prefix string) {
		name := prefix
		if s.Title != "" && !strings.HasSuffix(s.Title, ".ts") {
			name = strings.TrimPrefix(prefix+" › "+s.Title, " › ")
		}
		for _, spec := range s.Specs {
			for _, tc := range spec.Tests {
				ran++
				title := strings.TrimPrefix(name+" › "+spec.Title, " › ")
				status, msg := "", ""
				for _, res := range tc.Results {
					status = res.Status
					if res.Error != nil {
						msg = res.Error.Message
					}
				}
				t.Run(title, func(t *testing.T) {
					switch {
					case status == "passed":
					case tc.Status == "skipped" || status == "skipped":
						t.Errorf("journey was skipped, which is not a pass")
					default:
						t.Errorf("journey ended %s: %s", status, tail(msg, 3000))
					}
				})
			}
		}
		for _, child := range s.Suites {
			walk(child, name)
		}
	}
	for _, s := range r.Suites {
		walk(s, "")
	}
	if ran == 0 {
		t.Fatalf("playwright ran no journeys (%v)\n%s", runErr, tail(out, 4000))
	}
	if runErr != nil && !t.Failed() {
		t.Errorf("playwright exited with %v although every journey passed\n%s", runErr, tail(out, 2000))
	}
}

type pwReport struct {
	Suites []pwSuite `json:"suites"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

type pwSuite struct {
	Title  string    `json:"title"`
	Suites []pwSuite `json:"suites"`
	Specs  []struct {
		Title string `json:"title"`
		Tests []struct {
			Status  string `json:"status"`
			Results []struct {
				Status string `json:"status"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			} `json:"results"`
		} `json:"tests"`
	} `json:"specs"`
}

func command(t *testing.T, dir string, env []string, timeout time.Duration, name string, args ...string) (string, error) {
	t.Helper()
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

// servesUI reports whether the target answers its root with the console's HTML, which a binary built without the production tag does not.
func servesUI(t *testing.T, url string) bool {
	t.Helper()
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Get(url + "/")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode == http.StatusOK && strings.Contains(strings.ToLower(string(body)), "<html")
}

func tail(s string, n int) string {
	if len(s) > n {
		return "…" + s[len(s)-n:]
	}
	return s
}
