// Command e2e runs the end-to-end suite: it brings up the stack, runs the core journeys and the selected plugin tests and suites in waves that fit a memory budget, classifies every test as pass, fail, expected failure, flaky, quarantined or SKIP-INFRA and prints the summary the release gate reads.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness/infra"
)

const infraPrefix = "SKIP-INFRA:"

type pluginEntry struct {
	Group  string   `json:"group"`
	Tier   string   `json:"tier"`
	Family string   `json:"family,omitempty"`
	Gate   bool     `json:"gate"`
	MemMB  int      `json:"mem_mb"`
	Images []string `json:"images,omitempty"`
	Fake   string   `json:"fake,omitempty"`
	// Proxy marks a plugin whose fake is reached through the shared HTTPS proxy in fakes/proxy.
	Proxy bool `json:"proxy,omitempty"`
	// NeedsPlugins are other plugins built into the stack with this one, for tests whose expected lineage reaches assets those plugins name.
	NeedsPlugins []string `json:"needs_plugins,omitempty"`
	Notes        string   `json:"notes,omitempty"`
	Reason       string   `json:"reason,omitempty"`
}

// suiteEntry is a test package under suites/<name>/ that is not about one plugin, such as the OpenLineage producers; NeedsPlugins are built into the stack when it is selected.
type suiteEntry struct {
	Group        string   `json:"group"`
	Gate         bool     `json:"gate"`
	MemMB        int      `json:"mem_mb"`
	Images       []string `json:"images,omitempty"`
	NeedsPlugins []string `json:"needs_plugins,omitempty"`
	Notes        string   `json:"notes,omitempty"`
}

type manifest struct {
	MemoryBudgetMB int                     `json:"memory_budget_mb"`
	MaxParallel    int                     `json:"max_parallel"`
	Suites         map[string]*suiteEntry  `json:"suites"`
	Plugins        map[string]*pluginEntry `json:"plugins"`
}

// expectedFailure is one entry of expected_failures.json. Test names a top-level test or a subtest (a path with "/"), and Match is a regular expression that must find every message the failing test printed, so the entry parks the failure it was written for and nothing else.
type expectedFailure struct {
	ID       string `json:"id"`
	Test     string `json:"test"`
	Summary  string `json:"summary"`
	Evidence string `json:"evidence"`
	Match    string `json:"match"`

	re *regexp.Regexp
}

// quarantined is one entry of quarantine.json; Expires is at most maxQuarantineDays after Added.
type quarantined struct {
	Test    string `json:"test"`
	Reason  string `json:"reason"`
	Added   string `json:"added"`
	Expires string `json:"expires"`
}

const maxQuarantineDays = 14

// result is one outcome the gate counts: a top-level test that passed, or each place inside a test that failed or skipped (the test itself or one of its subtests), or a package that failed outside any test.
type result struct {
	Test     string        `json:"test"`
	Status   string        `json:"status"`
	Duration time.Duration `json:"duration_ns"`
	Detail   string        `json:"detail,omitempty"`
	Log      string        `json:"log,omitempty"`

	// output is everything the failing test or subtest printed, which an expected failure's match is checked against.
	output string
	// unfinished marks a test that started but never ended because its package died, which is not retried.
	unfinished bool
}

// pkgRun is what one go test invocation produced: the results, every test and subtest it saw with its raw outcome, and whether the package itself failed.
type pkgRun struct {
	results []result
	seen    map[string]string
	broken  bool
}

type event struct {
	Action  string  `json:"Action"`
	Package string  `json:"Package"`
	Test    string  `json:"Test"`
	Elapsed float64 `json:"Elapsed"`
	Output  string  `json:"Output"`
}

var root string

func main() {
	_, file, _, _ := runtime.Caller(0)
	root = filepath.Dir(filepath.Dir(filepath.Dir(file)))

	mode := flag.String("mode", "gate", "gate (gate plugins and suites), periodic (every plugin and suite) or none (core only)")
	group := flag.String("group", "", "only plugins and suites in this group")
	only := flag.String("plugin", "", "comma-separated plugin ids; selects no suites unless -suite is given and implies -core=false unless -core is given")
	onlySuites := flag.String("suite", "", "comma-separated suite names (suites in manifest.json); selects no plugins unless -plugin is given and implies -core=false unless -core is given")
	core := flag.Bool("core", true, "run the core journeys")
	manageStack := flag.Bool("stack", os.Getenv("E2E_REUSE_STACK") != "1", "bring the stack up before and down after")
	seed := flag.Bool("seed", true, "seed the catalog with research_notes/mcp_eval/seed_data.py before the core journeys")
	memBudget := flag.Int("mem-budget", 0, "container memory budget in MiB for concurrent plugin fixtures; 0 uses manifest.json")
	out := flag.String("results", filepath.Join(root, ".results", time.Now().Format("20060102-150405")), "directory for logs and summary.json")
	flag.Parse()
	coreSet := false
	flag.Visit(func(f *flag.Flag) { coreSet = coreSet || f.Name == "core" })
	// Naming plugins or suites picks exactly those, so -plugin alone runs no suites and -suite alone runs no plugins.
	explicit := *only != "" || *onlySuites != ""
	if explicit && !coreSet {
		*core = false
	}

	start := time.Now()
	m := must(readManifest())
	if *memBudget > 0 {
		m.MemoryBudgetMB = *memBudget
	}
	efs := must(readJSON[[]expectedFailure](filepath.Join(root, "expected_failures.json")))
	quar := must(readJSON[[]quarantined](filepath.Join(root, "quarantine.json")))
	must(0, validateExpected(efs))
	must(0, validateQuarantine(quar))
	must(0, os.MkdirAll(*out, 0o755))

	selected, todo := selectPlugins(m, *mode, *group, *only, explicit)
	suites, suitesTodo := selectSuites(m, *mode, *group, *onlySuites, explicit)
	fmt.Printf("e2e: mode=%s group=%q plugins=%d suites=%d todo=%d core=%v results=%s\n", *mode, *group, len(selected), len(suites), len(todo)+len(suitesTodo), *core, *out)

	proxyUp := false
	if *manageStack {
		var extra []string
		for _, name := range selected {
			if needsProxy(m, name) && !proxyUp {
				if out, err := proxy("up"); err != nil {
					fmt.Fprintf(os.Stderr, "e2e: proxy up failed: %v\n", err)
					os.Exit(startFailureCode(out))
				}
				proxyUp = true
				extra = append(extra, proxyEnvPath())
			}
			if env := filepath.Join(root, "plugins", name, "stack.env"); fileExists(env) {
				extra = append(extra, env)
			}
		}
		for _, name := range suites {
			if env := filepath.Join(root, "suites", name, "stack.env"); fileExists(env) {
				extra = append(extra, env)
			}
		}
		if prev := os.Getenv("E2E_EXTRA_ENV"); prev != "" {
			extra = append(extra, prev)
		}
		os.Setenv("E2E_EXTRA_ENV", strings.Join(extra, ":"))
		if out, err := stack("up", stackPlugins(m, selected, suites)); err != nil {
			code := startFailureCode(out)
			fmt.Fprintf(os.Stderr, "e2e: stack up failed (exit %d: %s): %v\n", code, map[bool]string{true: "infrastructure", false: "Marmot did not build or start"}[code == 3], err)
			_, _ = stack("down", nil)
			if proxyUp {
				_, _ = proxy("down")
			}
			os.Exit(code)
		}
	}

	var results []result
	seen := map[string]string{}
	ran := map[string]bool{}
	broken := map[string]bool{}
	collect := func(label string, pr pkgRun) {
		results = append(results, pr.results...)
		for k, v := range pr.seen {
			seen[k] = v
		}
		ran[label] = true
		broken[label] = broken[label] || pr.broken
	}
	if *core {
		if *seed {
			if err := runSeed(*out); err != nil {
				// The seed only calls Marmot's API, so its failure is Marmot's.
				fmt.Fprintf(os.Stderr, "e2e: seeding failed: %v\n", err)
				results = append(results, result{Test: "core/(seed)", Status: "fail", Detail: err.Error(), Log: filepath.Join(*out, "seed.log")})
			}
		}
		collect("core", runPackage("core", "./core/...", *out))
	}
	for label, pr := range runWaves(m, jobs(m, selected, suites), *out) {
		collect(label, pr)
	}
	for _, name := range suitesTodo {
		results = append(results, result{Test: "suites/" + name, Status: "todo", Detail: "no test directory yet"})
	}
	for _, name := range todo {
		e := m.Plugins[name]
		status, detail := "todo", "no test directory yet"
		if e.Tier == "D" {
			status, detail = "untestable", e.Reason
		}
		results = append(results, result{Test: "plugins/" + name, Status: status, Detail: detail})
	}

	results, code := classify(results, seen, ran, broken, efs, quar)
	summary := summarise(results, quar, time.Since(start), code)
	_ = os.WriteFile(filepath.Join(*out, "summary.json"), mustJSON(summary), 0o644)
	printSummary(summary)
	// os.Exit skips deferred calls, so the stack comes down here explicitly.
	if *manageStack && os.Getenv("E2E_KEEP_STACK") != "1" {
		_, _ = stack("down", nil)
		if proxyUp {
			_, _ = proxy("down")
		}
	}
	os.Exit(code)
}

func must[T any](v T, err error) T {
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2e: %v\n", err)
		os.Exit(2)
	}
	return v
}

func readJSON[T any](path string) (T, error) {
	var v T
	raw, err := os.ReadFile(path)
	if err != nil {
		return v, err
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("%s: %w", path, err)
	}
	return v, nil
}

func readManifest() (*manifest, error) {
	m, err := readJSON[manifest](filepath.Join(root, "manifest.json"))
	if err != nil {
		return nil, err
	}
	if m.MemoryBudgetMB == 0 {
		m.MemoryBudgetMB = 12288
	}
	if m.MaxParallel == 0 {
		m.MaxParallel = 4
	}
	return &m, nil
}

// validateExpected rejects an expected-failure entry that could park more than the failure it was written for: every field is required and match must compile.
func validateExpected(efs []expectedFailure) error {
	byTest := map[string]bool{}
	for i := range efs {
		e := &efs[i]
		if e.ID == "" || e.Test == "" || e.Summary == "" || e.Evidence == "" || e.Match == "" {
			return fmt.Errorf("expected_failures.json entry %d (%s %s) needs id, test, summary, evidence and match", i, e.ID, e.Test)
		}
		if packageOf(e.Test) == "" {
			return fmt.Errorf("expected_failures.json entry %s: test %q is not <package>/<Test>[/<subtest>]", e.ID, e.Test)
		}
		if byTest[e.Test] {
			return fmt.Errorf("expected_failures.json lists %s twice", e.Test)
		}
		byTest[e.Test] = true
		re, err := regexp.Compile(e.Match)
		if err != nil {
			return fmt.Errorf("expected_failures.json entry %s: match: %w", e.ID, err)
		}
		e.re = re
	}
	return nil
}

// validateQuarantine rejects an entry without a reason or dates, or one that runs for longer than maxQuarantineDays from the day it was added.
func validateQuarantine(quar []quarantined) error {
	for _, q := range quar {
		if q.Test == "" || q.Reason == "" {
			return fmt.Errorf("quarantine.json entry %q needs test and reason", q.Test)
		}
		if packageOf(q.Test) == "" {
			return fmt.Errorf("quarantine.json entry: test %q is not <package>/<Test>[/<subtest>]", q.Test)
		}
		added, err := time.Parse("2006-01-02", q.Added)
		if err != nil {
			return fmt.Errorf("quarantine.json entry %s: added %q is not a YYYY-MM-DD date", q.Test, q.Added)
		}
		expires, err := time.Parse("2006-01-02", q.Expires)
		if err != nil {
			return fmt.Errorf("quarantine.json entry %s: expires %q is not a YYYY-MM-DD date", q.Test, q.Expires)
		}
		if expires.Before(added) || expires.Sub(added) > maxQuarantineDays*24*time.Hour {
			return fmt.Errorf("quarantine.json entry %s: expires %s must be within %d days after added %s", q.Test, q.Expires, maxQuarantineDays, q.Added)
		}
	}
	return nil
}

// packageOf returns the package label of a test path (core, plugins/<name> or suites/<name>), the part before the first segment that starts with Test, or "" when there is none.
func packageOf(test string) string {
	parts := strings.Split(test, "/")
	for i, p := range parts {
		if strings.HasPrefix(p, "Test") || p == "(package)" || p == "(seed)" {
			if i == 0 {
				return ""
			}
			return strings.Join(parts[:i], "/")
		}
	}
	return ""
}

// topOf returns the top-level test of a test path: the package label and the first Test segment.
func topOf(test string) string {
	pkg := packageOf(test)
	if pkg == "" {
		return test
	}
	rest := strings.TrimPrefix(test, pkg+"/")
	first, _, _ := strings.Cut(rest, "/")
	return pkg + "/" + first
}

// needsProxy reports whether a plugin's test reaches its fake through the shared proxy, by its manifest entry or by its test calling harness.NewProxy, so the runner never leaves a proxy plugin without one.
func needsProxy(m *manifest, name string) bool {
	if m.Plugins[name].Proxy {
		return true
	}
	files, _ := filepath.Glob(filepath.Join(root, "plugins", name, "*_test.go"))
	for _, f := range files {
		if raw, err := os.ReadFile(f); err == nil && bytes.Contains(raw, []byte("harness.NewProxy(")) {
			return true
		}
	}
	return false
}

// startFailureCode is the exit code for a stack or proxy that would not come up: 3 when Docker, a registry or the network failed, 1 when Marmot did not build or start.
func startFailureCode(output string) int {
	if infra.Is(output) {
		return 3
	}
	return 1
}

func hasTests(kind, name string) bool {
	matches, _ := filepath.Glob(filepath.Join(root, kind, name, "*_test.go"))
	return len(matches) > 0
}

// wanted parses a comma-separated list of names and exits when one is not in the manifest section it names.
func wanted[E any](list, kind string, known map[string]E) map[string]bool {
	want := map[string]bool{}
	for _, p := range strings.Split(list, ",") {
		if p = strings.TrimSpace(p); p != "" {
			want[p] = true
		}
	}
	for p := range want {
		if _, ok := known[p]; !ok {
			fmt.Fprintf(os.Stderr, "e2e: %s %q is not in manifest.json\n", kind, p)
			os.Exit(2)
		}
	}
	return want
}

// picked applies the selection rules shared by plugins and suites: named ones when any were named (explicit), otherwise by mode and group.
func picked(name string, gate bool, entryGroup string, want map[string]bool, explicit bool, mode, group string) bool {
	switch {
	case explicit && !want[name]:
		return false
	case !explicit && mode == "none":
		return false
	case !explicit && mode == "gate" && !gate:
		return false
	case group != "" && entryGroup != group:
		return false
	}
	return true
}

func selectPlugins(m *manifest, mode, group, only string, explicit bool) (run, todo []string) {
	want := wanted(only, "plugin", m.Plugins)
	for name, e := range m.Plugins {
		if !picked(name, e.Gate, e.Group, want, explicit, mode, group) {
			continue
		}
		if hasTests("plugins", name) {
			run = append(run, name)
		} else {
			todo = append(todo, name)
		}
	}
	sort.Strings(run)
	sort.Strings(todo)
	return run, todo
}

func selectSuites(m *manifest, mode, group, only string, explicit bool) (run, todo []string) {
	want := wanted(only, "suite", m.Suites)
	for name, e := range m.Suites {
		if !picked(name, e.Gate, e.Group, want, explicit, mode, group) {
			continue
		}
		if hasTests("suites", name) {
			run = append(run, name)
		} else {
			todo = append(todo, name)
		}
	}
	sort.Strings(run)
	sort.Strings(todo)
	return run, todo
}

// stackPlugins is every plugin the stack must build: the selected plugins plus what the selected suites need.
func stackPlugins(m *manifest, plugins, suites []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, p := range plugins {
		add(p)
		if e := m.Plugins[p]; e != nil {
			for _, dep := range e.NeedsPlugins {
				add(dep)
			}
		}
	}
	for _, s := range suites {
		for _, p := range m.Suites[s].NeedsPlugins {
			add(p)
		}
	}
	return out
}

// stack runs stack.sh, echoing its output and returning it so a failure can be classified.
func stack(action string, plugins []string) (string, error) {
	cmd := exec.Command(filepath.Join(root, "stack", "stack.sh"), action)
	cmd.Env = append(os.Environ(), "E2E_PLUGINS="+strings.Join(plugins, ","))
	return tee(cmd)
}

func tee(cmd *exec.Cmd) (string, error) {
	var buf bytes.Buffer
	w := io.MultiWriter(os.Stderr, &buf)
	cmd.Stdout, cmd.Stderr = w, w
	err := cmd.Run()
	return buf.String(), err
}

// stackEnvPath is the env file of the stack this run uses, named by E2E_STACK_NAME.
func stackEnvPath() string {
	dir := ".stack"
	if n := os.Getenv("E2E_STACK_NAME"); n != "" {
		dir += "-" + n
	}
	return filepath.Join(root, "stack", dir, "env")
}

func proxy(action string) (string, error) {
	return tee(exec.Command(filepath.Join(root, "fakes", "proxy", "proxy.sh"), action))
}

// proxyEnvPath is the env file proxy.sh writes beside the stack's own env file.
func proxyEnvPath() string { return filepath.Join(filepath.Dir(stackEnvPath()), "proxy.env") }

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func runSeed(out string) error {
	env, err := readEnvFile(stackEnvPath())
	if err != nil {
		return err
	}
	script := os.Getenv("E2E_SEED_SCRIPT")
	if script == "" {
		script = filepath.Join(root, "..", "..", "research_notes", "mcp_eval", "seed_data.py")
	}
	// The seed is a local research fixture outside the public tree; tests create their own data, so without it the run only loses background catalog content.
	if _, err := os.Stat(script); err != nil {
		fmt.Printf("e2e: no seed script at %s; skipping the seed\n", script)
		return nil
	}
	cmd := exec.Command("python3", script)
	cmd.Env = append(os.Environ(), "MARMOT_URL="+env["MARMOT_URL"], "MARMOT_ADMIN_PASSWORD="+env["MARMOT_ADMIN_PASSWORD"])
	logf, _ := os.Create(filepath.Join(out, "seed.log"))
	defer logf.Close()
	cmd.Stdout, cmd.Stderr = logf, logf
	return cmd.Run()
}

func readEnvFile(path string) (map[string]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	env := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			env[k] = v
		}
	}
	return env, nil
}

// job is one plugin or suite package the runner schedules.
type job struct {
	label, pkg string
	memMB      int
}

func jobs(m *manifest, plugins, suites []string) []job {
	var out []job
	for _, name := range plugins {
		out = append(out, job{label: "plugins/" + name, pkg: "./plugins/" + name + "/", memMB: m.Plugins[name].MemMB})
	}
	for _, name := range suites {
		out = append(out, job{label: "suites/" + name, pkg: "./suites/" + name + "/", memMB: m.Suites[name].MemMB})
	}
	return out
}

// runWaves starts plugin and suite packages while their summed memory fits the budget and fewer than MaxParallel run, so the laptop is never asked for more than the budget at once.
func runWaves(m *manifest, js []job, out string) map[string]pkgRun {
	var (
		mu      sync.Mutex
		cond    = sync.NewCond(&mu)
		usedMB  int
		running int
		runs    = map[string]pkgRun{}
		wg      sync.WaitGroup
	)
	// Biggest first, so one heavy fixture does not end up alone at the tail.
	sort.SliceStable(js, func(i, j int) bool { return js[i].memMB > js[j].memMB })
	for _, j := range js {
		need := j.memMB
		if need > m.MemoryBudgetMB {
			need = m.MemoryBudgetMB
		}
		mu.Lock()
		for running >= m.MaxParallel || (running > 0 && usedMB+need > m.MemoryBudgetMB) {
			cond.Wait()
		}
		usedMB += need
		running++
		mu.Unlock()
		wg.Add(1)
		go func(j job, need int) {
			defer wg.Done()
			r := runPackage(j.label, j.pkg, out)
			mu.Lock()
			runs[j.label] = r
			usedMB -= need
			running--
			cond.Broadcast()
			mu.Unlock()
		}(j, need)
	}
	wg.Wait()
	return runs
}

// runPackage runs one package and, for each top-level test with a failure inside it, runs that test once more alone: a clean pass the second time marks its failures flaky. Assertions themselves are never retried, and neither is a test that never finished because the package died.
func runPackage(label, pkg, out string) pkgRun {
	fmt.Printf("e2e: running %s\n", label)
	first := goTest(label, pkg, "", out, 1)
	retried := map[string]bool{}
	for i := range first.results {
		r := &first.results[i]
		if r.Status != "fail" || r.unfinished || strings.HasSuffix(r.Test, "/(package)") {
			continue
		}
		top := topOf(r.Test)
		ok, done := retried[top]
		if !done {
			name := strings.TrimPrefix(top, label+"/")
			retry := goTest(label, pkg, "^"+regexp.QuoteMeta(name)+"$", out, 2)
			ok = !retry.broken && len(retry.results) == 1 && retry.results[0].Test == top && retry.results[0].Status == "pass"
			retried[top] = ok
		}
		if ok {
			r.Status, r.Detail = "flaky", "failed then passed on one retry; first failure: "+r.Detail
		}
	}
	return first
}

// testNode is one test or subtest as go test -json reported it.
type testNode struct {
	name     string
	status   string // pass, fail, skip, or "" when it never ended
	elapsed  float64
	own      strings.Builder // lines it printed itself, without go test's === and --- framing
	all      strings.Builder
	children []string
}

func isFraming(line string) bool {
	l := strings.TrimLeft(line, " ")
	for _, p := range []string{"=== RUN", "=== PAUSE", "=== CONT", "=== NAME", "--- PASS", "--- FAIL", "--- SKIP"} {
		if strings.HasPrefix(l, p) {
			return true
		}
	}
	return false
}

func goTest(label, pkg, run, out string, attempt int) pkgRun {
	timeout := "30m"
	if v := os.Getenv("E2E_GO_TEST_TIMEOUT"); v != "" {
		timeout = v
	}
	args := []string{"test", "-tags", "e2e", "-count=1", "-json", "-timeout", timeout}
	if run != "" {
		args = append(args, "-run", run)
	}
	args = append(args, pkg)
	cmd := exec.Command("go", args...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if os.Getenv("MARMOT_E2E_TARGET") == "" {
		cmd.Env = append(cmd.Env, "MARMOT_E2E_TARGET="+stackEnvPath())
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, _ := cmd.StdoutPipe()
	logPath := filepath.Join(out, strings.ReplaceAll(label, "/", "_")+fmt.Sprintf(".attempt%d.log", attempt))
	logf, _ := os.Create(logPath)
	defer logf.Close()
	if err := cmd.Start(); err != nil {
		return pkgRun{results: []result{{Test: label + "/(package)", Status: "fail", Detail: err.Error()}}, seen: map[string]string{}, broken: true}
	}
	nodes := map[string]*testNode{}
	var order []string
	var pkgOut strings.Builder
	get := func(name string) *testNode {
		n := nodes[name]
		if n == nil {
			n = &testNode{name: name}
			nodes[name] = n
			order = append(order, name)
			if i := strings.LastIndex(name, "/"); i >= 0 {
				parent := name[:i]
				if p := nodes[parent]; p != nil {
					p.children = append(p.children, name)
				}
			}
		}
		return n
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	pkgFailed := false
	for sc.Scan() {
		var ev event
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			fmt.Fprintln(logf, sc.Text())
			pkgOut.WriteString(sc.Text() + "\n")
			continue
		}
		if ev.Output != "" {
			_, _ = logf.WriteString(ev.Output)
		}
		if ev.Test == "" {
			pkgOut.WriteString(ev.Output)
			if ev.Action == "fail" {
				pkgFailed = true
			}
			continue
		}
		n := get(ev.Test)
		if ev.Output != "" {
			n.all.WriteString(ev.Output)
			if !isFraming(ev.Output) {
				n.own.WriteString(ev.Output)
			}
		}
		switch ev.Action {
		case "pass", "fail", "skip":
			n.status = ev.Action
			n.elapsed = ev.Elapsed
		}
	}
	waitErr := cmd.Wait()
	if stderr.Len() > 0 {
		_, _ = logf.Write(stderr.Bytes())
	}
	pr := pkgRun{seen: map[string]string{}, broken: pkgFailed || waitErr != nil}
	tail := lastLines(pkgOut.String()+stderr.String(), 8)
	for _, name := range order {
		n := nodes[name]
		st := n.status
		if st == "" {
			st = "unfinished"
		}
		pr.seen[label+"/"+name] = st
		if strings.Contains(name, "/") {
			continue
		}
		sites := failureSites(nodes, n, label, logPath, tail)
		if len(sites) == 0 {
			pr.results = append(pr.results, result{Test: label + "/" + name, Status: n.status, Duration: secs(n.elapsed), Log: logPath})
			continue
		}
		pr.results = append(pr.results, sites...)
	}
	if pr.broken {
		anyFail := false
		for _, r := range pr.results {
			anyFail = anyFail || r.Status == "fail"
		}
		// A package that failed with every test it reported passing died outside them: a panic in a goroutine, the -timeout, a TestMain exit or a build error. That failure is the package's.
		if !anyFail {
			msg := "package failed outside any test (build error, panic, timeout or TestMain exit)"
			if waitErr != nil {
				msg += " [" + waitErr.Error() + "]"
			}
			pr.results = append(pr.results, result{Test: label + "/(package)", Status: "fail", Detail: msg + ": " + tail, Log: logPath, output: pkgOut.String() + stderr.String()})
		}
	}
	return pr
}

func secs(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }

// failureSites lists the places under a test that the gate must count: a test or subtest that failed with output of its own or with no failing subtest to explain it, one that skipped (SKIP-INFRA or, for a plain skip, a failure) and one that never ended. A parent that failed only because a subtest failed is represented by that subtest, so an expected failure can name the subtest alone.
func failureSites(nodes map[string]*testNode, n *testNode, label, logPath, pkgTail string) []result {
	var out []result
	childFailed, childUnfinished := false, false
	for _, c := range n.children {
		cn := nodes[c]
		out = append(out, failureSites(nodes, cn, label, logPath, pkgTail)...)
		childFailed = childFailed || cn.status == "fail" || cn.status == ""
		childUnfinished = childUnfinished || cn.status == ""
	}
	own := strings.TrimSpace(n.own.String())
	r := result{Test: label + "/" + n.name, Duration: secs(n.elapsed), Log: logPath, output: n.all.String()}
	switch n.status {
	case "skip":
		if i := strings.Index(own, infraPrefix); i >= 0 {
			r.Status, r.Detail = "skip-infra", firstLine(own[i:])
		} else {
			r.Status, r.Detail = "fail", "skipped without "+infraPrefix+" (plain skips are not allowed): "+lastLines(own, 3)
		}
		out = append(out, r)
	case "fail":
		if own != "" || !childFailed {
			r.Status, r.Detail = "fail", lastLines(own, 6)
			out = append(out, r)
		}
	case "":
		if !childUnfinished {
			r.Status, r.Detail, r.unfinished = "fail", "started but never finished, so the package died while it ran: "+pkgTail, true
			r.output += "\n" + pkgTail
			out = append(out, r)
		}
	}
	return out
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// messageStart is how go test starts each line a test printed with t.Log, t.Error or t.Fatal: four spaces, the file and the line.
var messageStart = regexp.MustCompile(`^\s+[\w./-]+\.go:\d+: `)

// matchesAll reports whether re finds every message in a failure's output, so an expected failure parks a test only when the failure it was written for is all that went wrong; output with no such message (a panic, a timeout) is matched as a whole.
func matchesAll(re *regexp.Regexp, output string) bool {
	var msgs []string
	var cur strings.Builder
	for _, line := range strings.Split(output, "\n") {
		if isFraming(line) {
			continue
		}
		if messageStart.MatchString(line) {
			if cur.Len() > 0 {
				msgs = append(msgs, cur.String())
			}
			cur.Reset()
		}
		if cur.Len() > 0 || messageStart.MatchString(line) {
			cur.WriteString(line + "\n")
		}
	}
	if cur.Len() > 0 {
		msgs = append(msgs, cur.String())
	}
	if len(msgs) == 0 {
		return re.MatchString(output)
	}
	for _, m := range msgs {
		if !re.MatchString(m) {
			return false
		}
	}
	return true
}

// covering returns the entry whose test is the given test or its closest ancestor, so an entry for a test also covers its subtests and a subtest entry wins over its parent's.
func covering[E any](test string, entries []E, name func(E) string) (E, bool) {
	var best E
	found, bestLen := false, -1
	for _, e := range entries {
		n := name(e)
		if (test == n || strings.HasPrefix(test, n+"/")) && len(n) > bestLen {
			best, found, bestLen = e, true, len(n)
		}
	}
	return best, found
}

// classify applies expected failures and quarantine and returns the results, with entries that no longer fit added as failures, and the exit code: 0 clean, 1 any failure, 3 only SKIP-INFRA or todo left.
func classify(results []result, seen map[string]string, ran, broken map[string]bool, efs []expectedFailure, quar []quarantined) ([]result, int) {
	today := time.Now().Format("2006-01-02")
	efName := func(e expectedFailure) string { return e.Test }
	qName := func(q quarantined) string { return q.Test }
	matched := map[string]bool{}
	for i := range results {
		r := &results[i]
		if r.Status == "fail" && !strings.HasSuffix(r.Test, "/(package)") {
			if e, ok := covering(r.Test, efs, efName); ok {
				if matchesAll(e.re, r.output) {
					r.Status, r.Detail = "expected-failure", e.ID+": "+e.Summary
					matched[e.Test] = true
				} else {
					r.Detail = fmt.Sprintf("listed as %s in expected_failures.json, but this failure does not match %q, so it is a new failure: %s", e.ID, e.Match, r.Detail)
				}
			}
		}
		if q, ok := covering(r.Test, quar, qName); ok && (r.Status == "fail" || r.Status == "flaky") && !strings.HasSuffix(r.Test, "/(package)") {
			if q.Expires < today {
				r.Detail = "quarantine expired " + q.Expires + "; " + r.Detail
			} else {
				r.Status = "quarantined"
			}
		}
	}
	for _, e := range efs {
		pkg := packageOf(e.Test)
		if !ran[pkg] || matched[e.Test] {
			continue
		}
		st, ok := seen[e.Test]
		switch {
		case ok && st == "pass":
			results = append(results, result{Test: e.Test, Status: "unexpected-pass", Detail: e.ID + " now passes; remove it from expected_failures.json"})
		case !ok && !broken[pkg] && seen[topOf(e.Test)] != "skip" && seen[topOf(e.Test)] != "unfinished":
			// The package ran but the named test did not: it was renamed or removed, so the entry can never fire again.
			results = append(results, result{Test: e.Test, Status: "fail", Detail: e.ID + " names a test that did not run in its package; fix or remove the entry in expected_failures.json"})
		}
	}
	failed, infraLeft := false, false
	for _, r := range results {
		switch r.Status {
		case "fail", "unexpected-pass", "flaky":
			failed = true
		case "skip-infra", "todo":
			infraLeft = true
		}
	}
	// The cap counts the entries for packages this run ran against the top-level tests it ran, so a run of one plugin is not judged by the whole file.
	tops := map[string]bool{}
	for k := range seen {
		tops[topOf(k)] = true
	}
	inScope := 0
	for _, q := range quar {
		pkg := packageOf(q.Test)
		if ran[pkg] {
			inScope++
		}
		if q.Expires < today {
			fmt.Fprintf(os.Stderr, "e2e: quarantine entry %s expired on %s\n", q.Test, q.Expires)
			failed = true
		}
	}
	if inScope*100 > len(tops)*5 {
		fmt.Fprintf(os.Stderr, "e2e: quarantine holds %d of the %d tests this run ran, over the 5%% cap\n", inScope, len(tops))
		failed = true
	}
	switch {
	case failed:
		return results, 1
	case infraLeft && os.Getenv("E2E_ALLOW_INCOMPLETE") != "1":
		return results, 3
	}
	return results, 0
}

type summary struct {
	WallTime   string         `json:"wall_time"`
	WallNs     time.Duration  `json:"wall_ns"`
	ExitCode   int            `json:"exit_code"`
	Counts     map[string]int `json:"counts"`
	Slowest    []result       `json:"slowest"`
	Quarantine []quarantined  `json:"quarantine"`
	Results    []result       `json:"results"`
}

func summarise(results []result, quar []quarantined, wall time.Duration, code int) summary {
	counts := map[string]int{}
	for _, r := range results {
		counts[r.Status]++
	}
	sort.Slice(results, func(i, j int) bool { return results[i].Test < results[j].Test })
	slow := append([]result(nil), results...)
	sort.Slice(slow, func(i, j int) bool { return slow[i].Duration > slow[j].Duration })
	if len(slow) > 10 {
		slow = slow[:10]
	}
	return summary{WallTime: wall.Round(time.Second).String(), WallNs: wall, ExitCode: code, Counts: counts, Slowest: slow, Quarantine: quar, Results: results}
}

func printSummary(s summary) {
	fmt.Println()
	fmt.Println("==== e2e summary ====")
	fmt.Printf("%-17s %s\n", "wall time", s.WallTime)
	for _, k := range []string{"pass", "fail", "expected-failure", "unexpected-pass", "flaky", "quarantined", "skip-infra", "todo", "untestable"} {
		fmt.Printf("%-17s %d\n", k, s.Counts[k])
	}
	fmt.Println("slowest:")
	for _, r := range s.Slowest {
		if r.Duration > 0 {
			fmt.Printf("  %8s  %s\n", r.Duration.Round(100*time.Millisecond), r.Test)
		}
	}
	fmt.Printf("quarantine (%d):\n", len(s.Quarantine))
	for _, q := range s.Quarantine {
		fmt.Printf("  %s %s to %s: %s\n", q.Test, q.Added, q.Expires, q.Reason)
	}
	var bad []result
	for _, r := range s.Results {
		switch r.Status {
		case "fail", "unexpected-pass", "flaky", "skip-infra", "expected-failure":
			bad = append(bad, r)
		}
	}
	if len(bad) > 0 {
		fmt.Println("details:")
		for _, r := range bad {
			fmt.Printf("  [%s] %s\n      %s\n", r.Status, r.Test, strings.ReplaceAll(r.Detail, "\n", "\n      "))
			if r.Log != "" {
				fmt.Printf("      log: %s\n", r.Log)
			}
		}
	}
	fmt.Printf("exit %d\n", s.ExitCode)
}

func mustJSON(v any) []byte {
	b, _ := json.MarshalIndent(v, "", "  ")
	return b
}
