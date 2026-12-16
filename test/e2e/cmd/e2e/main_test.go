package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// scratch writes one throwaway package per entry into a temporary module and points the runner's root at it, so each rule is checked against what go test -json really prints.
func scratch(t *testing.T, pkgs map[string]string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module scratch\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, src := range pkgs {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name, "x_test.go"), []byte("//go:build e2e\n\npackage x\n\n"+src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	old := root
	root = dir
	t.Cleanup(func() { root = old })
	t.Setenv("MARMOT_E2E_TARGET", "/nonexistent")
}

func statuses(rs []result) map[string]string {
	out := map[string]string{}
	for _, r := range rs {
		out[r.Test] = r.Status
	}
	return out
}

func run(t *testing.T, label string) pkgRun {
	t.Helper()
	return runPackage(label, "./"+label+"/", t.TempDir())
}

func gate(t *testing.T, label string, pr pkgRun, efs []expectedFailure, quar []quarantined) ([]result, int) {
	t.Helper()
	if err := validateExpected(efs); err != nil {
		t.Fatal(err)
	}
	return classify(pr.results, pr.seen, map[string]bool{label: true}, map[string]bool{label: pr.broken}, efs, quar)
}

const passing = "import \"testing\"\n\nfunc TestA(t *testing.T) {}\n"

// P2-01: a package that dies after a test reported must still fail the gate.
func TestPackageFailureAfterPasses(t *testing.T) {
	scratch(t, map[string]string{
		"plugins/panic":    "import (\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestA(t *testing.T) {}\n\nfunc TestB(t *testing.T) {\n\tgo func() { panic(\"boom\") }()\n\ttime.Sleep(time.Second)\n}\n",
		"plugins/testmain": "import (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) { m.Run(); os.Exit(1) }\n\nfunc TestA(t *testing.T) {}\n",
	})
	for _, label := range []string{"plugins/panic", "plugins/testmain"} {
		pr := run(t, label)
		rs, code := gate(t, label, pr, nil, nil)
		if code != 1 {
			t.Errorf("%s: exit %d, want 1; results %v", label, code, statuses(rs))
		}
		if statuses(rs)[label+"/TestA"] != "pass" {
			t.Errorf("%s: TestA should still pass: %v", label, statuses(rs))
		}
	}
	pr := run(t, "plugins/panic")
	if s := statuses(pr.results)["plugins/panic/TestB"]; s != "fail" {
		t.Errorf("the test that was running when the package panicked is %q, want fail: %v", s, statuses(pr.results))
	}
	pr = run(t, "plugins/testmain")
	if s := statuses(pr.results)["plugins/testmain/(package)"]; s != "fail" {
		t.Errorf("a TestMain exit after passing tests is not attributed to the package: %v", statuses(pr.results))
	}
}

// P2-01: a test still running at the -timeout fails, as does the package.
func TestTimeoutFails(t *testing.T) {
	scratch(t, map[string]string{"plugins/slow": "import (\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestA(t *testing.T) {}\n\nfunc TestC(t *testing.T) { time.Sleep(time.Minute) }\n"})
	t.Setenv("E2E_GO_TEST_TIMEOUT", "3s")
	pr := run(t, "plugins/slow")
	rs, code := gate(t, "plugins/slow", pr, nil, nil)
	if code != 1 || statuses(rs)["plugins/slow/TestC"] != "fail" {
		t.Errorf("timeout: exit %d, results %v", code, statuses(rs))
	}
}

// P2-02: a plain skip inside a subtest fails, a SKIP-INFRA one is reported as such, and an expected failure can name one subtest.
func TestSubtests(t *testing.T) {
	scratch(t, map[string]string{"core": `import "testing"

func TestX(t *testing.T) { t.Run("sub", func(t *testing.T) { t.Skip("plain skip") }) }

func TestY(t *testing.T) { t.Run("sub", func(t *testing.T) { t.Skip("SKIP-INFRA: no docker") }) }

func TestZ(t *testing.T) {
	t.Run("known", func(t *testing.T) { t.Error("lineage marks computed columns as plain") })
	t.Run("other", func(t *testing.T) {})
}
`})
	pr := run(t, "core")
	st := statuses(pr.results)
	if st["core/TestX/sub"] != "fail" || st["core/TestY/sub"] != "skip-infra" || st["core/TestZ/known"] != "fail" {
		t.Fatalf("subtests not classified: %v", st)
	}
	if _, ok := st["core/TestZ"]; ok {
		t.Errorf("a parent that failed only through its subtest is reported on its own too: %v", st)
	}
	ef := []expectedFailure{{ID: "Q-1", Test: "core/TestZ/known", Summary: "s", Evidence: "e", Match: "computed columns as plain"}}
	rs, _ := gate(t, "core", pr, ef, nil)
	if statuses(rs)["core/TestZ/known"] != "expected-failure" {
		t.Errorf("a subtest entry did not apply: %v", statuses(rs))
	}
}

// P2-04: an expected failure parks only the failure its match describes.
func TestExpectedFailureMatch(t *testing.T) {
	scratch(t, map[string]string{"plugins/x": "import \"testing\"\n\nfunc TestX(t *testing.T) { t.Error(\"second run updated 12 assets\") }\n"})
	pr := run(t, "plugins/x")
	wrong := []expectedFailure{{ID: "Q-1", Test: "plugins/x/TestX", Summary: "s", Evidence: "e", Match: "computed columns"}}
	if rs, code := gate(t, "plugins/x", pr, wrong, nil); code != 1 || statuses(rs)["plugins/x/TestX"] != "fail" {
		t.Errorf("an entry with a different match parked the failure: exit %d %v", code, statuses(rs))
	}
	right := []expectedFailure{{ID: "Q-1", Test: "plugins/x/TestX", Summary: "s", Evidence: "e", Match: `updated \d+ assets`}}
	if rs, code := gate(t, "plugins/x", pr, right, nil); code != 0 || statuses(rs)["plugins/x/TestX"] != "expected-failure" {
		t.Errorf("a matching entry did not apply: exit %d %v", code, statuses(rs))
	}
	if err := validateExpected([]expectedFailure{{ID: "Q-1", Test: "plugins/x/TestX", Summary: "s", Evidence: "e"}}); err == nil {
		t.Error("an entry without match was accepted")
	}
}

// P2-04: an entry that matches one of a test's failures does not park the others.
func TestExpectedFailureMatchesEveryMessage(t *testing.T) {
	scratch(t, map[string]string{"plugins/x": "import \"testing\"\n\nfunc TestX(t *testing.T) {\n\tt.Error(\"column lineage differs\\n got: a\\nwant: b\")\n\tt.Error(\"second run updated 12 assets\")\n}\n"})
	pr := run(t, "plugins/x")
	ef := []expectedFailure{{ID: "Q-1", Test: "plugins/x/TestX", Summary: "s", Evidence: "e", Match: `column lineage differs`}}
	if rs, code := gate(t, "plugins/x", pr, ef, nil); code != 1 || statuses(rs)["plugins/x/TestX"] != "fail" {
		t.Errorf("an entry for one failure parked a second one: exit %d %v", code, statuses(rs))
	}
	ef[0].Match = `(?s)column lineage differs.*got: a|updated \d+ assets`
	if rs, code := gate(t, "plugins/x", pr, ef, nil); code != 0 {
		t.Errorf("an entry covering both failures did not apply: exit %d %v", code, statuses(rs))
	}
}

// P2-05: an entry for a test that no longer exists fails the run that ran its package, and P2-04: one whose test passes is an unexpected pass.
func TestStaleAndPassingEntries(t *testing.T) {
	scratch(t, map[string]string{"plugins/x": passing})
	pr := run(t, "plugins/x")
	gone := []expectedFailure{{ID: "Q-1", Test: "plugins/x/TestGone", Summary: "s", Evidence: "e", Match: "x"}}
	if rs, code := gate(t, "plugins/x", pr, gone, nil); code != 1 {
		t.Errorf("a stale entry passed: %v", statuses(rs))
	}
	passes := []expectedFailure{{ID: "Q-1", Test: "plugins/x/TestA", Summary: "s", Evidence: "e", Match: "x"}}
	if rs, code := gate(t, "plugins/x", pr, passes, nil); code != 1 || statuses(rs)["plugins/x/TestA"] != "unexpected-pass" {
		t.Errorf("a passing listed test: exit %d %v", code, statuses(rs))
	}
}

// P2-03: quarantine entries need an added date and expire within 14 days of it.
func TestQuarantineDates(t *testing.T) {
	today := time.Now().Format("2006-01-02")
	in := func(d int) string { return time.Now().AddDate(0, 0, d).Format("2006-01-02") }
	bad := map[string]quarantined{
		"no added":     {Test: "plugins/x/TestA", Reason: "r", Expires: in(3)},
		"far expiry":   {Test: "plugins/x/TestA", Reason: "r", Added: today, Expires: "2099-01-01"},
		"15 days":      {Test: "plugins/x/TestA", Reason: "r", Added: today, Expires: in(15)},
		"not a date":   {Test: "plugins/x/TestA", Reason: "r", Added: today, Expires: "9999"},
		"before added": {Test: "plugins/x/TestA", Reason: "r", Added: today, Expires: in(-1)},
	}
	for name, q := range bad {
		if err := validateQuarantine([]quarantined{q}); err == nil {
			t.Errorf("%s: accepted %+v", name, q)
		}
	}
	if err := validateQuarantine([]quarantined{{Test: "plugins/x/TestA", Reason: "r", Added: today, Expires: in(14)}}); err != nil {
		t.Errorf("a 14-day entry was refused: %v", err)
	}
}

// P2-30: the cap counts only entries for packages this run ran.
func TestQuarantineCapInScope(t *testing.T) {
	scratch(t, map[string]string{"plugins/x": passing})
	pr := run(t, "plugins/x")
	today := time.Now().Format("2006-01-02")
	other := []quarantined{{Test: "plugins/y/TestB", Reason: "r", Added: today, Expires: today}}
	if rs, code := gate(t, "plugins/x", pr, nil, other); code != 0 {
		t.Errorf("an entry for a package that did not run counted against the cap: exit %d %v", code, statuses(rs))
	}
	mine := []quarantined{{Test: "plugins/x/TestA", Reason: "r", Added: today, Expires: today}}
	if _, code := gate(t, "plugins/x", pr, nil, mine); code != 1 {
		t.Errorf("one quarantined test of one is over the cap but exit was %d", code)
	}
}

func TestPackageOf(t *testing.T) {
	for in, want := range map[string]string{"core/TestA": "core", "plugins/x/TestA/sub/x": "plugins/x", "suites/sdk-go/TestA": "suites/sdk-go", "TestA": ""} {
		if got := packageOf(in); got != want {
			t.Errorf("packageOf(%q) = %q, want %q", in, got, want)
		}
	}
	if got := topOf("plugins/x/TestA/sub/y"); got != "plugins/x/TestA" || !strings.HasPrefix(got, "plugins/") {
		t.Errorf("topOf = %q", got)
	}
}
