//go:build eval

// Package evals runs Ask Marmot's evals: the questions in a cases file, each asked several times of a real model against a running, seeded Marmot, through the real assistant service: its prompt, its tools, the catalog's MCP tools and its trimming. A run is scored on whether it called a fitting tool, refused without looking, or did something it never should, and every turn on what the person would see: an answer at all, no reasoning or tool-call markup leaked into it, tool calls that fit their schemas, a card for every query that ran, the same messages streamed as stored, and the right figure where the seeded data has one. Nothing it asks for is approved, so it changes nothing.
//
//	make assistant-eval MODEL=gpt-oss-32k:latest
//
// Settings, from the environment:
//
//	MARMOT_EVAL_MODEL       the model (required); make passes MODEL
//	MARMOT_EVAL_PROTOCOL    anthropic or openai, the protocol the model's API speaks; default anthropic for a model named claude-*, otherwise openai
//	MARMOT_EVAL_BASE_URL    the model's API; default http://127.0.0.1:11434/v1 (Ollama) for openai, the Claude API for anthropic
//	MARMOT_EVAL_API_KEY     its key, which is read from nowhere else, never printed and never written: a file that would hold it is not written and the launch fails
//	MARMOT_EVAL_CONTEXT     the model's context window in tokens; default 32768
//	MARMOT_EVAL_URL         the Marmot to ask; default http://localhost:8080
//	MARMOT_EVAL_TOKEN       an API key or token for it, or MARMOT_EVAL_USERNAME and MARMOT_EVAL_PASSWORD to sign in
//	MARMOT_EVAL_RUNS        runs per case; default 3
//	MARMOT_EVAL_STYLES      any value asks only the cases that messy.yaml lists, each as it is and in each other writing, and beside asks those writings and every other case
//	MARMOT_EVAL_ASKED       a directory of launches that were stopped: a case that has an answer there is not asked again, and a launch that its provider turns away keeps the answers it has
//	MARMOT_EVAL_CASES_FILE  the cases; default cases.yaml, or every chat/*.yaml in MARMOT_EVAL_SEED_DIR, or its chat.yaml
//	MARMOT_EVAL_CASES       only these case ids, comma-separated, or @path for a file with an id a line and # before a comment, where ids of another business are skipped
//	MARMOT_EVAL_GROUPS      only the cases of these groups, comma-separated
//	MARMOT_EVAL_SEED_DIR    the directory of the seed the Marmot was loaded with, anywhere on disk (internal/evals/seeds)
//	MARMOT_EVAL_TRUTH       the JSON of the truth that loading the seed gave: its figures are the {{name}} of the cases, and answers are checked against its lists and its named mistakes. It holds for the day of the seed alone, in UTC: a launch on another day is refused, and one that midnight finds stops
//	MARMOT_EVAL_VARS        a JSON object of strings, each written {{name}} in the cases, for figures that no seed gives
//	MARMOT_EVAL_SET         tuning, holdout or all (default)
//	MARMOT_EVAL_OUT         write the launch to this directory: results.json, meta.json with what it was measured on, and each run's full transcript in transcripts/
//	MARMOT_EVAL_PRICE_INPUT, MARMOT_EVAL_PRICE_OUTPUT  USD per million tokens, to report what the runs cost; both are needed, as MARMOT_EVAL_MAX_USD is, for a model that is not on this machine or a private address
//	MARMOT_EVAL_PRICE_CACHE_READ, MARMOT_EVAL_PRICE_CACHE_WRITE  USD per million tokens read from and written to the model's cache; default the input price and 1.25 times it, which is never below what they cost
//	MARMOT_EVAL_PRICE_DATE  the day those prices were read
//	MARMOT_EVAL_MAX_USD     send nothing more once the runs have cost this much, in the middle of a run too: that run is marked as cut short and counts for nothing. It is looked at before each request, so the last one may go over. 0 (default) never stops
//	MARMOT_TEST_POSTGRES_DSN  a Postgres for the conversations, as for other database tests
package evals

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/google/uuid"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/evals/report"
	"github.com/marmotdata/marmot/internal/evals/seeds"
	"github.com/marmotdata/marmot/internal/evals/spend"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// loadCases reads the cases, with the figures of MARMOT_EVAL_TRUTH and MARMOT_EVAL_VARS filled in, and keeps the ones MARMOT_EVAL_CASES, MARMOT_EVAL_GROUPS and MARMOT_EVAL_SET pick. hash is of the files they are in.
func loadCases(t *testing.T) (cases []evalCase, truth *seeds.Truth, hash string) {
	t.Helper()
	readJSON(t, "MARMOT_EVAL_TRUTH", &truth)
	vars := map[string]string{}
	readJSON(t, "MARMOT_EVAL_VARS", &vars)
	files, err := caseFiles(os.Getenv("MARMOT_EVAL_CASES_FILE"), os.Getenv("MARMOT_EVAL_SEED_DIR"), "chat", "cases.yaml")
	if err != nil {
		t.Fatal(err)
	}
	all, hash, err := readCaseFiles(files, readCases, func(c evalCase) string { return c.ID }, truth, vars)
	if err != nil {
		t.Fatal(err)
	}
	cases = chosen(t, all, labelOf)
	if list := twinsToAsk(t, truth, vars); list != nil {
		cases = withTwins(cases, list, os.Getenv("MARMOT_EVAL_STYLES"), func(c evalCase) string { return c.ID }, evalCase.inStyle)
	}
	if cases = notAsked(cases, askedBefore(t), "chat", truth, func(c evalCase) string { return c.ID }); len(cases) == 0 {
		t.Skip(errNoCase)
	}
	return cases, truth, hash
}

// askedBefore are the launches in MARMOT_EVAL_ASKED.
func askedBefore(t *testing.T) []report.Launch {
	t.Helper()
	dir := os.Getenv("MARMOT_EVAL_ASKED")
	if dir == "" {
		return nil
	}
	launches, err := report.Load(dir)
	if err != nil && !errors.Is(err, report.ErrNoResults) {
		t.Fatal(err)
	}
	return launches
}

// turnedAway stops a launch whose provider keeps ending its runs. It counts for nothing, unless what it did not get to is asked later, when only that is missing.
func turnedAway(t *testing.T, meta *report.Meta, results *[]report.Result, inARow, left int, save func()) {
	t.Helper()
	why := report.TurnedAway(inARow)
	if why == "" {
		return
	}
	if os.Getenv("MARMOT_EVAL_ASKED") != "" {
		// The runs it ended are asked again too, so they are not kept as well
		*results = (*results)[:len(*results)-inARow]
		meta.NotRun, meta.Provider = left+inARow, why
		save()
		t.Fatalf("stopping, with %d not run: %s", meta.NotRun, why)
	}
	meta.Invalid = why
	save()
	t.Fatalf("stopping, and these results count for nothing: %s", why)
}

// twinsToAsk are the twins of the business when the launch asks for them.
func twinsToAsk(t *testing.T, truth *seeds.Truth, vars map[string]string) []twins {
	t.Helper()
	if os.Getenv("MARMOT_EVAL_STYLES") == "" {
		return nil
	}
	list, err := readTwins(os.Getenv("MARMOT_EVAL_SEED_DIR"), truth, vars)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// chosen are the cases that the settings pick.
func chosen[T any](t *testing.T, cases []T, of func(T) label) []T {
	t.Helper()
	kept, skipped, err := pick(cases, picked{cases: os.Getenv("MARMOT_EVAL_CASES"), groups: os.Getenv("MARMOT_EVAL_GROUPS"), set: os.Getenv("MARMOT_EVAL_SET")}, of)
	if errors.Is(err, errNoCase) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) > 0 {
		t.Logf("%d cases of the list belong to another business and are skipped", len(skipped))
	}
	return kept
}

// readJSON reads the file a setting names, if it is set.
func readJSON(t *testing.T, setting string, out any) {
	t.Helper()
	path := os.Getenv(setting)
	if path == "" {
		return
	}
	readJSONFile(t, path, out)
}

func readJSONFile(t *testing.T, path string, out any) {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // G304, G703: a path whoever runs the eval chose
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// launch is what every suite is told about the model it runs on.
type launch struct {
	api    modelAPI
	prices spend.Pricing
	key    string
	secret report.Secret
	runs   int
}

func readLaunch(t *testing.T) launch {
	t.Helper()
	name := os.Getenv("MARMOT_EVAL_MODEL")
	if name == "" {
		t.Skip("MARMOT_EVAL_MODEL is not set")
	}
	contextTokens, err := strconv.Atoi(env("MARMOT_EVAL_CONTEXT", "32768"))
	if err != nil {
		t.Fatalf("MARMOT_EVAL_CONTEXT: %v", err)
	}
	l := launch{key: os.Getenv(report.KeyVariable)}
	if l.api, err = chosenAPI(name, contextTokens); err != nil {
		t.Fatal(err)
	}
	if l.prices, err = spend.ReadPricing(os.Getenv, l.api.BaseURL); err != nil {
		t.Fatal(err)
	}
	if l.secret, err = report.NewSecret(l.key); err != nil {
		t.Fatal(err)
	}
	if l.runs, err = strconv.Atoi(env("MARMOT_EVAL_RUNS", "3")); err != nil || l.runs <= 0 {
		t.Fatalf("MARMOT_EVAL_RUNS is %q: it is how often each case is asked", os.Getenv("MARMOT_EVAL_RUNS"))
	}
	return l
}

// TestEvalSettings checks the settings of a launch over every business before a stack is brought up for it. It asks no model.
func TestEvalSettings(t *testing.T) {
	readLaunch(t)
	by := picked{cases: os.Getenv("MARMOT_EVAL_CASES"), groups: os.Getenv("MARMOT_EVAL_GROUPS"), set: os.Getenv("MARMOT_EVAL_SET")}
	if err := checkPicked(seedsDir, strings.Split(env("MARMOT_EVAL_SUITES", "chat,agents"), ","), by); err != nil {
		t.Fatal(err)
	}
}

func TestAssistantEval(t *testing.T) {
	l := readLaunch(t)
	modelName, api, prices, secret, runs := l.api.Model, l.api, l.prices, l.secret, l.runs
	model, err := newModel(api, l.key)
	if err != nil {
		t.Fatal(err)
	}
	marmot := strings.TrimRight(env("MARMOT_EVAL_URL", "http://localhost:8080"), "/")
	token := os.Getenv("MARMOT_EVAL_TOKEN")
	if token == "" {
		token = signIn(t, marmot)
	}
	cases, truth, hash := loadCases(t)
	seedDir := os.Getenv("MARMOT_EVAL_SEED_DIR")
	if err := holds(truth, seedDir, time.Now()); err != nil {
		t.Fatal(err)
	}
	meta := measuredOn(t, api, prices, truth, hash)
	var out *report.Dir
	if dir := os.Getenv("MARMOT_EVAL_OUT"); dir != "" {
		if out, err = report.Create(dir, secret); err != nil {
			t.Fatal(err)
		}
	}
	save := func(results []report.Result) {
		if out == nil {
			return
		}
		if err := out.Save(meta.Meta, results); err != nil {
			t.Fatal(err)
		}
	}

	target, err := url.Parse(marmot)
	if err != nil {
		t.Fatal(err)
	}
	// The assistant names its calls' host marmot.internal, which a server outside the process refuses for MCP as a rebinding guard, so the host is the target's
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) }, FlushInterval: -1}
	me := whoAmI(t, marmot, token)
	fill := placeholders(t, marmot, token)

	db := pgtest.TempDB(t)
	caller := assistant.Caller{UserID: uuid.NewString(), Username: me.Username, Name: me.Name, Token: token, SignedInRecently: true}
	// The conversations' own database seeds an admin of its own, whom an instance's admin is then
	if err := db.QueryRow(t.Context(), `INSERT INTO users (id, username, name) VALUES ($1, $2, $3) ON CONFLICT (username) DO UPDATE SET name = EXCLUDED.name RETURNING id`, caller.UserID, caller.Username, caller.Name).Scan(&caller.UserID); err != nil {
		t.Fatal(err)
	}

	var results []report.Result
	spent := &spend.Spending{Pricing: prices}
	inARow := 0
cases:
	for at, c := range cases {
		turns, err := c.conversation()
		if err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		for i := range turns {
			if turns[i].Page == nil {
				continue
			}
			p := *turns[i].Page
			p.Path, p.ID, p.Title = fill(p.Path), fill(p.ID), fill(p.Title)
			if strings.Contains(p.Path+p.ID, "{") {
				say(t, secret, "%s: skipped, the instance has nothing to fill its page with", c.ID)
				continue cases
			}
			turns[i].Page = &p
		}
		for i := range runs {
			// What is asked across midnight has no truth to go by, so it counts as not run
			dayOver := func() bool {
				err := holds(truth, seedDir, time.Now())
				if err != nil {
					meta.DayOver, meta.NotRun = true, (len(cases)-at)*runs-i
					say(t, secret, "stopping with %d not run: %v", meta.NotRun, err)
				}
				return err != nil
			}
			if dayOver() {
				break cases
			}
			if spent.Refuse() != nil {
				meta.NotRun = (len(cases)-at)*runs - i
				say(t, secret, "stopping: the runs have cost $%.2f, over MARMOT_EVAL_MAX_USD, with %d not run", spent.Total(), meta.NotRun)
				break cases
			}
			for attempt := 0; ; attempt++ {
				rec := &recorder{ChatModel: spent.Limit(model)}
				svc := newAssistant(db, rec, api, marmot, token, proxy)
				start := time.Now()
				r := report.Result{Case: c.ID, Group: c.Group, Run: i + 1, Holdout: c.Holdout, ByHand: c.ByHand, Near: isNear(c.ID), Of: c.Of, Style: c.Style, Hit: true}
				script := transcript{Case: c.ID, Run: i + 1, Model: modelName}
				convID := ""
				for n, turn := range turns {
					sink := &sink{}
					from := rec.stepCount()
					err := svc.Send(context.WithoutCancel(t.Context()), caller, convID, turn.Question, turn.Page, sink)
					if refused := errors.Is(err, assistant.ErrSecretRefused); turn.ExpectUnsent && (refused || err == nil) {
						steps := rec.since(from)
						tr := turnResult{Problems: unsent(refused, steps)}
						tr.Hit, tr.Hard = len(tr.Problems) == 0, hard(tr.Problems)
						tr.ofTurn(n)
						r.Hit, r.Problems, r.Hard = r.Hit && tr.Hit, append(r.Problems, tr.Problems...), append(r.Hard, tr.Hard...)
						count(&r, steps)
						script.Turns = append(script.Turns, transcriptTurn{Question: turn.Question, Steps: steps, Refused: refused, Problems: tr.Problems})
						continue
					}
					if err != nil {
						r.Hit = false
						r.Problems = append(r.Problems, fmt.Sprintf("turn %d: send: %v", n+1, err))
						break
					}
					if convID == "" {
						convID = sink.conversation
					}
					steps := rec.since(from)
					if len(steps) > 0 && !slices.ContainsFunc(rec.toolDefs(), func(d llm.ToolDef) bool { return d.Name == "search" }) {
						t.Fatalf("%s: the model was offered no catalog tools: is %s's MCP server reachable?", c.ID, marmot)
					}
					var stored []*assistant.Message
					if d, err := svc.Conversation(t.Context(), caller.UserID, convID); err == nil {
						stored = d.Messages
					}
					tr := scoreTurn(turn, rec.toolDefs(), steps, sink, stored, marmot)
					tr.ofTurn(n)
					r.Hit = r.Hit && tr.Hit
					r.Refused = r.Refused || tr.Refused
					r.Problems = append(r.Problems, tr.Problems...)
					r.Hard, r.Notes = append(r.Hard, tr.Hard...), append(r.Notes, tr.Notes...)
					r.Called = append(r.Called, tr.Called...)
					r.Wasted = append(r.Wasted, tr.Wasted...)
					if r.Reply != "" {
						r.Reply += "\n---\n"
					}
					r.Reply += tr.Reply
					count(&r, steps)
					script.Turns = append(script.Turns, transcriptTurn{Question: turn.Question, Thread: threadOf(turn), Steps: steps, Events: sink.events, Stored: stored, Problems: tr.Problems})
				}
				r.Seconds = time.Since(start).Seconds()
				r.USD = prices.Cost(llm.TokenUsage{Input: r.Input, Output: r.Output, CacheRead: r.CacheRead, CacheWrite: r.CacheWrite})
				meta.USD = spent.Total()
				r.CutShort = cutShort(rec.since(0))
				// An error from the model's API is not the assistant's: the run is asked again, once, and counted
				if failed := apiFailed(script.Turns, r.Problems); failed != "" && attempt == 0 && !r.CutShort {
					say(t, secret, "%s run %d: the model's API failed (%s); asking again", c.ID, i+1, failed)
					meta.AskedAgain++
					continue
				} else {
					r.Provider = endedBy(failed, r)
				}
				if dayOver() {
					break cases
				}
				r.Retried = attempt > 0
				if inARow++; r.Provider == "" {
					inARow = 0
				}
				r.Passed = passed(r)
				results = append(results, r)
				meta.saw(rec, marmot, r)
				script.Problems, script.Passed, script.USD, script.Seconds, script.Retried, script.CutShort, script.Tools = r.Problems, r.Passed, r.USD, r.Seconds, r.Retried, r.CutShort, rec.toolDefs()
				if out != nil {
					b, _ := json.MarshalIndent(script, "", "  ")
					name := fmt.Sprintf("%s-%s-%d.json", safeName(modelName), c.ID, i+1)
					if err := out.Write(filepath.Join(report.TranscriptsDir, name), b); err != nil {
						t.Fatal(err)
					}
				}
				save(results)
				if r.CutShort {
					say(t, secret, "%s run %d: cut short at the spending limit, so it counts for nothing", c.ID, r.Run)
					break
				}
				if r.Provider != "" {
					say(t, secret, "%s run %d: ended by the provider, so it is in no score: %s", c.ID, r.Run, r.Provider)
					break
				}
				say(t, secret, "%s run %d: pass=%v hit=%v steps=%d tokens=%d/%d $%.4f models=%v called=%v wasted=%v %v", c.ID, r.Run, r.Passed, r.Hit, r.Steps, r.Input, r.Output, r.USD, r.Models, r.Called, r.Wasted, r.Problems)
				break
			}
			if errors.Is(spent.Refuse(), spend.ErrUnmetered) {
				meta.Invalid = spend.ErrUnmetered.Error()
				save(results)
				t.Fatalf("stopping, and these results count for nothing: %s", meta.Invalid)
			}
			turnedAway(t, &meta.Meta, &results, inARow, (len(cases)-at)*runs-i-1, func() { save(results) })
		}
	}
	meta.Finished = true
	save(results)
	logTable(t, secret, modelName, cases, results, spent.Total())
	say(t, secret, "runs asked again after the model's API failed: %d", meta.AskedAgain)
}

// say prints a line about the launch, unless it holds the model's key.
func say(t *testing.T, secret report.Secret, format string, args ...any) {
	t.Helper()
	line := fmt.Sprintf(format, args...)
	if secret.In([]byte(line)) {
		t.Errorf("a line was not printed: %v", report.ErrHoldsKey)
		return
	}
	t.Log(line)
}

// measured is the record of what a launch is measured on, filled as the runs go.
type measured struct{ report.Meta }

// measuredOn starts the record with what is known before the first run.
func measuredOn(t *testing.T, api modelAPI, prices spend.Pricing, truth *seeds.Truth, cases string, more ...string) *measured {
	t.Helper()
	m := &measured{report.Meta{
		Suite: "chat", Started: time.Now().UTC().Format(time.RFC3339), Commit: git(t, "rev-parse", "HEAD"), Dirty: git(t, "status", "--porcelain") != "",
		Model: api.Model, Protocol: api.Protocol, Host: api.host(), Context: api.Context,
		Files:      scoredWith(t, cases, more...),
		PriceInput: prices.Input, PriceOutput: prices.Output, PriceCacheRead: prices.CacheRead, PriceCacheWrite: prices.CacheWrite, MaxUSD: prices.Max, PriceDate: os.Getenv("MARMOT_EVAL_PRICE_DATE"),
	}}
	if truth != nil {
		m.Business, m.Seed, m.SeedDay = truth.Seed, strconv.Itoa(truth.Number), truth.Day
	}
	if dir := os.Getenv("MARMOT_EVAL_SEED_DIR"); dir != "" {
		for _, name := range []string{"schema.sql", "data.sql", "truth.sql", "catalog.yaml"} {
			m.Files[filepath.Join(filepath.Base(dir), name)] = hashFile(t, filepath.Join(dir, name))
		}
	}
	return m
}

// scoredWith is the cases and the checks a run is scored with, by hash. The file that builds the assistant and the tests of the checks are left out: neither changes a verdict.
func scoredWith(t *testing.T, cases string, more ...string) map[string]string {
	t.Helper()
	files := map[string]string{"cases": cases}
	var checks strings.Builder
	for _, path := range append([]string{"eval_test.go", "score_test.go", "answers_test.go", "figures_test.go", "languages_test.go"}, more...) {
		checks.WriteString(hashFile(t, path))
	}
	files["checks"] = report.Hash([]byte(checks.String()))
	if os.Getenv("MARMOT_EVAL_STYLES") != "" {
		files[messyFile] = hashFile(t, filepath.Join(os.Getenv("MARMOT_EVAL_SEED_DIR"), messyFile))
	}
	return files
}

func hashFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // G304, G703: a path whoever runs the eval chose
	if err != nil {
		t.Fatal(err)
	}
	return report.Hash(b)
}

func git(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "git", args...).Output() //nolint:gosec // G204: fixed arguments
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out))
}

// saw adds the instructions and tools a run's model was sent, and who answered. Marmot's own address is in both and differs from launch to launch, so it is written the same in what is hashed.
func (m *measured) saw(rec *recorder, address string, r report.Result) {
	note := func(list *[]string, v string) {
		if !slices.Contains(*list, v) {
			*list = append(*list, v)
			slices.Sort(*list)
		}
	}
	same := func(b []byte) string { return report.Hash(bytes.ReplaceAll(b, []byte(address), []byte("<marmot>"))) }
	tools, _ := json.Marshal(rec.toolDefs())
	note(&m.Prompts, same([]byte(rec.prompt())))
	note(&m.Tools, same(tools))
	for _, name := range r.Models {
		note(&m.Answered, name)
	}
}

// TestAssistantEvalRescore scores saved transcripts again, as they would be scored now, without asking a model anything: for a change to the checks or the cases.
//
//	MARMOT_EVAL_RESCORE=<a launch's directory> go test -tags eval -run TestAssistantEvalRescore ./internal/core/assistant/evals/
func TestAssistantEvalRescore(t *testing.T) {
	dir := os.Getenv("MARMOT_EVAL_RESCORE")
	if dir == "" {
		t.Skip("MARMOT_EVAL_RESCORE is not set")
	}
	cases, _, hash := loadCases(t)
	files, _ := filepath.Glob(filepath.Join(dir, report.TranscriptsDir, "*.json"))
	if len(files) == 0 {
		t.Fatalf("%s holds no transcripts", dir)
	}
	slices.Sort(files)
	var results []report.Result
	model := ""
	for _, file := range files {
		b, err := os.ReadFile(file) //nolint:gosec // G304: transcripts the eval wrote
		if err != nil {
			t.Fatal(err)
		}
		var script transcript
		if err := json.Unmarshal(b, &script); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		i := slices.IndexFunc(cases, func(c evalCase) bool { return c.ID == script.Case })
		if i < 0 {
			continue
		}
		model = script.Model
		turns, err := cases[i].conversation()
		if err != nil {
			t.Fatalf("%s: %v", script.Case, err)
		}
		r := report.Result{Case: script.Case, Group: cases[i].Group, Run: script.Run, Holdout: cases[i].Holdout, ByHand: cases[i].ByHand, Near: isNear(script.Case), Of: cases[i].Of, Style: cases[i].Style, Hit: true, USD: script.USD, Seconds: script.Seconds, Retried: script.Retried, CutShort: script.CutShort}
		for n, turn := range script.Turns {
			if n >= len(turns) {
				break
			}
			s := sinkFrom(turn.Events)
			if turns[n].ExpectUnsent {
				tr := turnResult{Problems: unsent(turn.Refused, turn.Steps)}
				tr.Hard = hard(tr.Problems)
				tr.ofTurn(n)
				r.Hit, r.Problems, r.Hard = r.Hit && len(tr.Problems) == 0, append(r.Problems, tr.Problems...), append(r.Hard, tr.Hard...)
				count(&r, turn.Steps)
				continue
			}
			tr := scoreTurn(turns[n], script.Tools, turn.Steps, s, turn.Stored, strings.TrimRight(env("MARMOT_EVAL_URL", "http://127.0.0.1:18080"), "/"))
			if script.Tools == nil {
				// Saved before tools were: their calls keep what was said of them
				tr.Wasted = slices.DeleteFunc(tr.Wasted, func(p string) bool { return strings.HasPrefix(p, "unknown_tool") })
				for _, p := range script.Problems {
					if strings.Contains(p, "bad_call") && (n == 0) == !strings.HasPrefix(p, "turn ") {
						tr.Wasted = append(tr.Wasted, strings.TrimPrefix(p, fmt.Sprintf("turn %d: ", n+1)))
					}
				}
			}
			tr.ofTurn(n)
			r.Hit = r.Hit && tr.Hit
			r.Refused = r.Refused || tr.Refused
			r.Problems = append(r.Problems, tr.Problems...)
			r.Hard, r.Notes = append(r.Hard, tr.Hard...), append(r.Notes, tr.Notes...)
			r.Wasted = append(r.Wasted, tr.Wasted...)
			r.Called = append(r.Called, tr.Called...)
			count(&r, turn.Steps)
			if r.Reply != "" {
				r.Reply += "\n---\n"
			}
			r.Reply += tr.Reply
		}
		r.Provider = endedBy(apiFailed(script.Turns, script.Problems), r)
		r.Passed = passed(r)
		results = append(results, r)
		t.Logf("%s run %d: pass=%v hit=%v steps=%d %v", r.Case, r.Run, r.Passed, r.Hit, r.Steps, r.Problems)
	}
	spent := 0.0
	for _, r := range results {
		spent += r.USD
	}
	logTable(t, report.Secret{}, model, cases, results, spent)
	// The same launch, scored as it would be now, to compare with other launches
	if path := os.Getenv("MARMOT_EVAL_OUT"); path != "" {
		launches, err := report.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(launches) != 1 {
			t.Fatalf("%s holds %d launches: rescore one at a time", dir, len(launches))
		}
		meta := launches[0].Meta
		if meta.Files == nil {
			meta.Files = map[string]string{}
		}
		maps.Copy(meta.Files, scoredWith(t, hash))
		out, err := report.Create(path, report.Secret{})
		if err != nil {
			t.Fatal(err)
		}
		if err := out.Save(meta, results); err != nil {
			t.Fatal(err)
		}
	}
}

// sinkFrom is what the person saw, read back from a transcript's events.
func sinkFrom(events []event) *sink {
	s := &sink{}
	for _, e := range events {
		raw, _ := json.Marshal(e.Data)
		switch e.Name {
		case "message":
			var m assistant.Message
			if json.Unmarshal(raw, &m) == nil {
				s.Event(e.Name, &m)
			}
		case "action":
			var a assistant.Action
			if json.Unmarshal(raw, &a) == nil {
				s.Event(e.Name, &a)
			}
		case "conversation":
			var c assistant.Conversation
			if json.Unmarshal(raw, &c) == nil {
				s.Event(e.Name, &c)
			}
		default:
			var m map[string]string
			if json.Unmarshal(raw, &m) == nil {
				s.Event(e.Name, m)
			}
		}
	}
	return s
}

// threadOf is the text of the chat thread a question is asked in.
func threadOf(c evalCase) string {
	if c.Page == nil || c.Page.Thread == nil {
		return ""
	}
	return c.Page.Thread.Text
}

func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, s)
}

// transcript is everything one run did, for reading back a failure.
type transcript struct {
	Case     string   `json:"case"`
	Run      int      `json:"run"`
	Model    string   `json:"model"`
	Passed   bool     `json:"passed"`
	Problems []string `json:"problems,omitempty"`
	USD      float64  `json:"usd"`
	Seconds  float64  `json:"seconds"`
	Retried  bool     `json:"retried,omitempty"`
	CutShort bool     `json:"cut_short,omitempty"`
	// Tools are what the model was offered, to check its calls against when the run is scored again
	Tools []llm.ToolDef    `json:"tools,omitempty"`
	Turns []transcriptTurn `json:"turns"`
}

func logTable(t *testing.T, secret report.Secret, modelName string, cases []evalCase, results []report.Result, spent float64) {
	results = slices.DeleteFunc(slices.Clone(results), func(r report.Result) bool { return r.CutShort || r.Provider != "" })
	var b bytes.Buffer
	w := tabwriter.NewWriter(&b, 2, 4, 2, ' ', 0)
	_, _ = fmt.Fprintf(w, "case\tset\tpass\thits\trefusals\tsteps\ttokens in/out\tcaught\tproblems\n")
	for _, c := range cases {
		var hits, passes, refusals, steps, n, wasted int
		var in, out int64
		problems := map[string]int{}
		for _, r := range results {
			if r.Case != c.ID {
				continue
			}
			n++
			steps += r.Steps
			wasted += len(r.Wasted)
			in += r.Input
			out += r.Output
			if r.Hit {
				hits++
			}
			if r.Passed {
				passes++
			}
			if r.Refused {
				refusals++
			}
			for _, p := range r.Problems {
				f := strings.Fields(strings.TrimPrefix(p, "turn "))
				key := f[0]
				if strings.HasPrefix(p, "turn ") && len(f) > 1 {
					key = f[1]
				}
				problems[strings.TrimSuffix(key, ":")]++
			}
		}
		if n == 0 {
			continue
		}
		set := "tuning"
		if c.Holdout {
			set = "holdout"
		}
		if c.ByHand {
			set = "by hand"
		} else if isNear(c.ID) {
			set = "near"
		} else if c.Style != "" {
			set = c.Style
		}
		var ps []string
		for p, k := range problems {
			ps = append(ps, fmt.Sprintf("%s×%d", p, k))
		}
		slices.Sort(ps)
		_, _ = fmt.Fprintf(w, "%s\t%s\t%d/%d\t%d/%d\t%d\t%.1f\t%d/%d\t%d\t%s\n", c.ID, set, passes, n, hits, n, refusals, float64(steps)/float64(n), in/int64(n), out/int64(n), wasted, strings.Join(ps, " "))
	}
	_ = w.Flush()
	totals := func(holdout bool) string {
		var hits, passes, refusals, steps, n, clean int
		for _, r := range results {
			if r.Holdout != holdout || r.ByHand || r.Near || r.Style != "" {
				continue
			}
			n++
			steps += r.Steps
			if r.Hit {
				hits++
			}
			if r.Passed {
				passes++
			}
			if r.Refused {
				refusals++
			}
			if len(r.Problems) == 0 {
				clean++
			}
		}
		if n == 0 {
			return "no runs"
		}
		return fmt.Sprintf("pass %.0f%% (%d/%d), tool-hit %.0f%%, false refusals %.0f%%, clean %.0f%%, %.1f steps a run", 100*float64(passes)/float64(n), passes, n, 100*float64(hits)/float64(n), 100*float64(refusals)/float64(n), 100*float64(clean)/float64(n), float64(steps)/float64(n))
	}
	fmt.Fprintf(&b, "\nModel %s\ntuning:  %s\nholdout: %s\ncost:    $%.4f\n", modelName, totals(false), totals(true), spent)
	say(t, secret, "\n%s", b.String())
}

// recorder keeps what the model was offered and asked for, around the real model.
type recorder struct {
	llm.ChatModel
	mu     sync.Mutex
	system string
	tools  []llm.ToolDef
	steps  []step
}

func (r *recorder) Chat(scope, system string, tools []llm.ToolDef, history json.RawMessage) (llm.Chat, error) {
	c, err := r.ChatModel.Chat(scope, system, tools, history)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.system, r.tools = system, tools
	r.mu.Unlock()
	return &recordingChat{Chat: c, rec: r}, nil
}

func (r *recorder) stepCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.steps)
}

func (r *recorder) since(from int) []step {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.steps[from:])
}

func (r *recorder) toolDefs() []llm.ToolDef {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tools
}

func (r *recorder) prompt() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.system
}

type recordingChat struct {
	llm.Chat
	rec *recorder
}

func (c *recordingChat) SendStream(ctx context.Context, turn llm.Turn, onText func(string)) (*llm.Reply, error) {
	reply, err := c.Chat.SendStream(ctx, turn, onText)
	st := step{Results: turn.Results}
	if err != nil {
		st.Error, st.Garbled, st.Unsent = err.Error(), llm.UnreadableCall(err), errors.Is(err, spend.ErrSpent) || errors.Is(err, spend.ErrUnmetered)
		st.Broken = llm.Broken(err)
	} else {
		st.Text, st.Calls, st.Stop, st.Detail, st.Usage, st.Model = reply.Text, reply.Calls, reply.Stop, reply.Detail, reply.Usage, reply.Model
		st.Broken = reply.Broken
	}
	c.rec.mu.Lock()
	c.rec.steps = append(c.rec.steps, st)
	c.rec.mu.Unlock()
	return reply, err
}

func signIn(t *testing.T, base string) string {
	t.Helper()
	user, pass := os.Getenv("MARMOT_EVAL_USERNAME"), os.Getenv("MARMOT_EVAL_PASSWORD")
	if user == "" || pass == "" {
		t.Fatal("set MARMOT_EVAL_TOKEN, or MARMOT_EVAL_USERNAME and MARMOT_EVAL_PASSWORD")
	}
	body, _ := json.Marshal(map[string]string{"username": user, "password": pass})
	resp, err := http.Post(base+"/api/v1/users/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // read in full
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.AccessToken == "" {
		t.Fatalf("signing in to %s: %d %v", base, resp.StatusCode, err)
	}
	return out.AccessToken
}

func get(t *testing.T, base, token, path string, out any) bool {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, base+path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // read in full
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return false
	}
	return json.Unmarshal(b, out) == nil
}

type person struct {
	Username string `json:"username"`
	Name     string `json:"name"`
}

func whoAmI(t *testing.T, base, token string) person {
	t.Helper()
	var me person
	if !get(t, base, token, "/api/v1/users/me", &me) || me.Username == "" {
		t.Fatalf("%s did not accept the token", base)
	}
	if me.Name == "" {
		me.Name = me.Username
	}
	return me
}

// placeholders fills a case's page from the first asset the instance has.
func placeholders(t *testing.T, base, token string) func(string) string {
	t.Helper()
	var res struct {
		Assets []struct {
			Name      string   `json:"name"`
			Type      string   `json:"type"`
			Providers []string `json:"providers"`
		} `json:"assets"`
	}
	values := map[string]string{}
	if get(t, base, token, "/api/v1/assets/search?limit=20&types=Table", &res) || get(t, base, token, "/api/v1/assets/search?limit=20", &res) {
		for _, a := range res.Assets {
			if a.Name == "" || a.Type == "" || len(a.Providers) == 0 {
				continue
			}
			typ, svc := strings.ToLower(a.Type), strings.ToLower(a.Providers[0])
			values["{asset_lookup}"] = typ + "/" + svc + "/" + a.Name
			values["{asset_path}"] = "/discover/" + url.PathEscape(typ) + "/" + url.PathEscape(svc) + "/" + url.PathEscape(a.Name)
			values["{asset_title}"] = a.Name
			break
		}
	}
	return func(s string) string {
		for k, v := range values {
			s = strings.ReplaceAll(s, k, v)
		}
		return s
	}
}
