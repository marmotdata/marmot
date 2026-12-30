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
	"github.com/marmotdata/marmot/test/e2e/harness/infra"
)

// TestUIJourneys runs the Playwright journeys in test/e2e/ui/tests/journeys.spec.ts against the target as an admin: sign in, search, the asset page, lineage, run history, the glossary and settings, each page checked for new serious or critical accessibility violations against ui/a11y-baseline.json. A missing pnpm, package install or browser is SKIP-INFRA; a target that serves no UI or a failing journey fails this test.
func TestUIJourneys(t *testing.T) { playwright(t, "tests/journeys.spec.ts") }

// TestUIViewer signs in as a user holding only the lowest built-in role and checks RULES.md R-UI-3: the same navigation as an admin, a plain no-access state on the pages the role does not grant and no raw permission id anywhere on them.
func TestUIViewer(t *testing.T) { playwright(t, "tests/viewer.spec.ts") }

// TestUIViewerInsights opens Insights as the same lowest-role user, whose role grants metrics:view; it is its own test so it can be listed in expected_failures.json without hiding the other viewer checks.
func TestUIViewerInsights(t *testing.T) { playwright(t, "tests/viewer-insights.spec.ts") }

// TestUIAccess gives a signed-in person a role and takes it away again, and checks that the console follows once their tab is back in sight, without a reload or a new sign-in.
func TestUIAccess(t *testing.T) { playwright(t, "tests/access.spec.ts") }

// TestUICommunity runs the community plugin journeys in the console (browse, review and approve, an update that asks for more, the pipeline form allowing a local host, the turned-off state and a viewer who can't approve) against the community API answered with a fixture plugin, since a real one needs a published, signed image and a sandboxed runtime.
func TestUICommunity(t *testing.T) { playwright(t, "tests/community.spec.ts") }

// TestUILiveReading switches live reading on while a made-up source is connected, and allows the model what its tools return.
func TestUILiveReading(t *testing.T) { playwright(t, "tests/live-reading.spec.ts") }

// TestUIHome runs what Home shows: the map, what waits for a person, the setup steps and what Marmot learned. The answers are made up in the browser, but Home greets a server that holds nothing with its setup, so it is given a table first.
func TestUIHome(t *testing.T) {
	c := harness.NewClient(t)
	var table struct {
		ID string `json:"id"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/assets", map[string]any{"name": "ui_home_orders", "type": "Table", "providers": []string{"PostgreSQL"}, "mrn": "mrn://table/postgresql/ui_home_orders"}, http.StatusCreated, &table)
	t.Cleanup(func() { c.JSON(t, http.MethodDelete, "/api/v1/assets/"+table.ID, nil, http.StatusNoContent, nil) })
	playwright(t, "tests/home.spec.ts", "tests/home-setup.spec.ts", "tests/learning.spec.ts")
}

// TestUIModels runs the dialog that connects a model.
func TestUIModels(t *testing.T) { playwright(t, "tests/model-dialog.spec.ts") }

// TestUIConnect runs the ways to a new pipeline: what was found, a pasted connection, a link to the form and the form itself.
func TestUIConnect(t *testing.T) {
	playwright(t, "tests/found.spec.ts", "tests/pasted-connection.spec.ts", "tests/pipeline-link.spec.ts", "tests/create-stops.spec.ts", "tests/create-tester.spec.ts")
}

// TestUIPeople runs the invitation of a person and the certificate settings.
func TestUIPeople(t *testing.T) { playwright(t, "tests/invite.spec.ts", "tests/certificate.spec.ts") }

// TestUISpecsAreAllRun fails for a journey that no test here runs.
func TestUISpecsAreAllRun(t *testing.T) {
	src, err := os.ReadFile(filepath.Join(harness.Root(), "core", "ui_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	specs, err := filepath.Glob(filepath.Join(harness.Root(), "ui", "tests", "*.spec.ts"))
	if err != nil || len(specs) == 0 {
		t.Fatalf("finding the journeys: %d found, %v", len(specs), err)
	}
	for _, s := range specs {
		if name := `"tests/` + filepath.Base(s) + `"`; !strings.Contains(string(src), name) {
			t.Errorf("no test runs %s", name)
		}
	}
}

// playwright runs one spec file of test/e2e/ui (the login setup runs first as its dependency) and reports each Playwright test as a subtest.
func playwright(t *testing.T, specs ...string) {
	c := harness.NewClient(t)
	if c.T.AdminPassword == "" || c.T.APIKey == "" {
		t.Skipf("%s the UI journeys need MARMOT_ADMIN_PASSWORD and MARMOT_API_KEY in the target env file", harness.InfraPrefix)
	}
	dir := filepath.Join(harness.Root(), "ui")
	pnpm, err := exec.LookPath("pnpm")
	if err != nil {
		t.Skipf("%s pnpm is not on PATH", harness.InfraPrefix)
	}
	if !installed(dir, "@playwright/test", "@axe-core/playwright") {
		if out, err := command(t, dir, nil, 5*time.Minute, pnpm, "install", "--frozen-lockfile"); err != nil {
			// A registry that cannot be reached is infrastructure; a lockfile that no longer installs is the repository's fault.
			if !infra.Is(out) {
				t.Fatalf("installing the UI test packages: %v\n%s", err, out)
			}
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
	// The stack builds the UI into Marmot, so a target that does not serve the console is a Marmot or build regression, not infrastructure.
	if !servesUI(t, c.T.URL) {
		t.Fatalf("%s serves no UI at /: it must answer 200 with the console's HTML (the stack builds the frontend into internal/staticfiles/build and Marmot with -tags production)", c.T.URL)
	}

	report := filepath.Join(t.TempDir(), "report.json")
	env := []string{
		"MARMOT_URL=" + c.T.URL, "MARMOT_API_KEY=" + c.T.APIKey,
		"MARMOT_ADMIN_USER=" + c.T.AdminUser, "MARMOT_ADMIN_PASSWORD=" + c.T.AdminPassword,
		"E2E_UI_REPORT=" + report, "CI=1",
		// Always set, even empty, so the shell's own value never reaches the journeys; empty means the default home heading.
		"MARMOT_E2E_HOME_HEADING=" + c.T.Var("MARMOT_E2E_HOME_HEADING"),
	}
	out, runErr := command(t, dir, env, 15*time.Minute, pnpm, append([]string{"exec", "playwright", "test"}, specs...)...)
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
					for _, a := range tc.Annotations {
						t.Logf("%s: %s", a.Type, a.Description)
					}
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

// installed reports whether every named package is in node_modules, so a lockfile that gained a package installs again.
func installed(dir string, pkgs ...string) bool {
	for _, p := range pkgs {
		if _, err := os.Stat(filepath.Join(dir, "node_modules", p)); err != nil {
			return false
		}
	}
	return true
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
			Status      string `json:"status"`
			Annotations []struct {
				Type        string `json:"type"`
				Description string `json:"description"`
			} `json:"annotations"`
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
