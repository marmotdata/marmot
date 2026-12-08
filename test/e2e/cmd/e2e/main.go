// Command e2e runs the end-to-end suite: it brings up the stack, runs the core journeys and the selected plugin tests and suites in waves that fit a memory budget, classifies every test as pass, fail, expected failure, flaky, quarantined or SKIP-INFRA and prints the summary the release gate reads.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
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
	Proxy  bool   `json:"proxy,omitempty"`
	Notes  string `json:"notes,omitempty"`
	Reason string `json:"reason,omitempty"`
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

type expectedFailure struct {
	ID       string `json:"id"`
	Test     string `json:"test"`
	Summary  string `json:"summary"`
	Evidence string `json:"evidence"`
}

type quarantined struct {
	Test    string `json:"test"`
	Reason  string `json:"reason"`
	Expires string `json:"expires"`
}

// result is one top-level test's outcome.
type result struct {
	Test     string        `json:"test"`
	Status   string        `json:"status"`
	Duration time.Duration `json:"duration_ns"`
	Detail   string        `json:"detail,omitempty"`
	Log      string        `json:"log,omitempty"`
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
	must(0, os.MkdirAll(*out, 0o755))

	selected, todo := selectPlugins(m, *mode, *group, *only, explicit)
	suites, suitesTodo := selectSuites(m, *mode, *group, *onlySuites, explicit)
	fmt.Printf("e2e: mode=%s group=%q plugins=%d suites=%d todo=%d core=%v results=%s\n", *mode, *group, len(selected), len(suites), len(todo)+len(suitesTodo), *core, *out)

	proxyUp := false
	if *manageStack {
		var extra []string
		for _, name := range selected {
			if m.Plugins[name].Proxy && !proxyUp {
				if err := proxy("up"); err != nil {
					fmt.Fprintf(os.Stderr, "e2e: proxy up failed: %v\n", err)
					os.Exit(3)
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
		if err := stack("up", stackPlugins(m, selected, suites)); err != nil {
			fmt.Fprintf(os.Stderr, "e2e: stack up failed: %v\n", err)
			_ = stack("down", nil)
			if proxyUp {
				_ = proxy("down")
			}
			os.Exit(3)
		}
	}

	var results []result
	if *core {
		if *seed {
			if err := runSeed(*out); err != nil {
				fmt.Fprintf(os.Stderr, "e2e: seeding failed: %v\n", err)
				results = append(results, result{Test: "core/(seed)", Status: "skip-infra", Detail: err.Error()})
			}
		}
		results = append(results, runPackage("core", "./core/...", *out)...)
	}
	results = append(results, runWaves(m, jobs(m, selected, suites), *out)...)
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

	code := classify(results, efs, quar)
	summary := summarise(results, quar, time.Since(start), code)
	_ = os.WriteFile(filepath.Join(*out, "summary.json"), mustJSON(summary), 0o644)
	printSummary(summary)
	// os.Exit skips deferred calls, so the stack comes down here explicitly.
	if *manageStack && os.Getenv("E2E_KEEP_STACK") != "1" {
		_ = stack("down", nil)
		if proxyUp {
			_ = proxy("down")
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
	}
	for _, s := range suites {
		for _, p := range m.Suites[s].NeedsPlugins {
			add(p)
		}
	}
	return out
}

func stack(action string, plugins []string) error {
	cmd := exec.Command(filepath.Join(root, "stack", "stack.sh"), action)
	cmd.Env = append(os.Environ(), "E2E_PLUGINS="+strings.Join(plugins, ","))
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	return cmd.Run()
}

// stackEnvPath is the env file of the stack this run uses, named by E2E_STACK_NAME.
func stackEnvPath() string {
	dir := ".stack"
	if n := os.Getenv("E2E_STACK_NAME"); n != "" {
		dir += "-" + n
	}
	return filepath.Join(root, "stack", dir, "env")
}

func proxy(action string) error {
	cmd := exec.Command(filepath.Join(root, "fakes", "proxy", "proxy.sh"), action)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	return cmd.Run()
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
func runWaves(m *manifest, js []job, out string) []result {
	var (
		mu      sync.Mutex
		cond    = sync.NewCond(&mu)
		usedMB  int
		running int
		results []result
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
			results = append(results, r...)
			usedMB -= need
			running--
			cond.Broadcast()
			mu.Unlock()
		}(j, need)
	}
	wg.Wait()
	return results
}

// runPackage runs one package and, for each failed top-level test, runs that test once more alone: a pass the second time marks it flaky. Assertions themselves are never retried.
func runPackage(label, pkg, out string) []result {
	fmt.Printf("e2e: running %s\n", label)
	first := goTest(label, pkg, "", out, 1)
	var final []result
	for _, r := range first {
		if r.Status != "fail" || strings.HasSuffix(r.Test, "/(package)") {
			final = append(final, r)
			continue
		}
		name := strings.TrimPrefix(r.Test, label+"/")
		retry := goTest(label, pkg, "^"+name+"$", out, 2)
		if len(retry) == 1 && retry[0].Status == "pass" {
			r.Status, r.Detail = "flaky", "failed then passed on one retry; first failure: "+r.Detail
		}
		final = append(final, r)
	}
	return final
}

func goTest(label, pkg, run, out string, attempt int) []result {
	args := []string{"test", "-tags", "e2e", "-count=1", "-json", "-timeout", "30m"}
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
		return []result{{Test: label + "/(package)", Status: "fail", Detail: err.Error()}}
	}
	outputs := map[string]*strings.Builder{}
	var results []result
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	pkgFailed := false
	for sc.Scan() {
		var ev event
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			fmt.Fprintln(logf, sc.Text())
			continue
		}
		if ev.Output != "" {
			_, _ = logf.WriteString(ev.Output)
		}
		top := ev.Test != "" && !strings.Contains(ev.Test, "/")
		if top {
			if outputs[ev.Test] == nil {
				outputs[ev.Test] = &strings.Builder{}
			}
			outputs[ev.Test].WriteString(ev.Output)
		}
		switch {
		case top && (ev.Action == "pass" || ev.Action == "fail" || ev.Action == "skip"):
			r := result{Test: label + "/" + ev.Test, Status: ev.Action, Duration: time.Duration(ev.Elapsed * float64(time.Second)), Log: logPath}
			text := outputs[ev.Test].String()
			if ev.Action == "skip" {
				if i := strings.Index(text, infraPrefix); i >= 0 {
					r.Status, r.Detail = "skip-infra", firstLine(text[i:])
				} else {
					r.Status, r.Detail = "fail", "skipped without "+infraPrefix+" (plain skips are not allowed): "+lastLines(text, 3)
				}
			}
			if ev.Action == "fail" {
				r.Detail = lastLines(text, 6)
			}
			results = append(results, r)
		case ev.Test == "" && ev.Action == "fail":
			pkgFailed = true
		}
	}
	_ = cmd.Wait()
	if stderr.Len() > 0 {
		_, _ = logf.Write(stderr.Bytes())
	}
	if pkgFailed && len(results) == 0 {
		results = append(results, result{Test: label + "/(package)", Status: "fail", Detail: "package failed with no test results (build error or panic): " + lastLines(stderr.String(), 6), Log: logPath})
	}
	return results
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

// classify applies expected failures and quarantine and returns the exit code: 0 clean, 1 any failure, 3 only SKIP-INFRA or todo left.
func classify(results []result, efs []expectedFailure, quar []quarantined) int {
	ef := map[string]expectedFailure{}
	for _, e := range efs {
		ef[e.Test] = e
	}
	today := time.Now().Format("2006-01-02")
	q := map[string]quarantined{}
	for _, e := range quar {
		q[e.Test] = e
	}
	failed, infra := false, false
	for i := range results {
		r := &results[i]
		if e, ok := ef[r.Test]; ok {
			switch r.Status {
			case "fail":
				r.Status, r.Detail = "expected-failure", e.ID+": "+e.Summary
			case "pass":
				r.Status, r.Detail = "unexpected-pass", e.ID+" now passes; remove it from expected_failures.json"
			}
		}
		if e, ok := q[r.Test]; ok && (r.Status == "fail" || r.Status == "flaky") {
			if e.Expires < today {
				r.Detail = "quarantine expired " + e.Expires + "; " + r.Detail
			} else {
				r.Status = "quarantined"
			}
		}
		switch r.Status {
		case "fail", "unexpected-pass", "flaky":
			failed = true
		case "skip-infra", "todo":
			infra = true
		}
	}
	tests := 0
	for _, r := range results {
		if r.Status != "todo" && r.Status != "untestable" {
			tests++
		}
	}
	if tests > 0 && len(quar)*100 > tests*5 {
		fmt.Fprintf(os.Stderr, "e2e: quarantine holds %d of %d tests, over the 5%% cap\n", len(quar), tests)
		failed = true
	}
	for _, e := range quar {
		if e.Expires < today {
			fmt.Fprintf(os.Stderr, "e2e: quarantine entry %s expired on %s\n", e.Test, e.Expires)
			failed = true
		}
	}
	switch {
	case failed:
		return 1
	case infra && os.Getenv("E2E_ALLOW_INCOMPLETE") != "1":
		return 3
	}
	return 0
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
		fmt.Printf("  %s until %s: %s\n", q.Test, q.Expires, q.Reason)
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
