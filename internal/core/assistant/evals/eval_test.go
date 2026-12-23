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
//	MARMOT_EVAL_CASES_FILE  the cases; default cases.yaml
//	MARMOT_EVAL_CASES       only these case ids, comma-separated
//	MARMOT_EVAL_VARS        a JSON object of strings, each written {{name}} in the cases, such as the figures the seeded data holds
//	MARMOT_EVAL_SET         tuning, holdout or all (default)
//	MARMOT_EVAL_OUT         write the launch to this directory: results.json, meta.json with what it was measured on, and each run's full transcript in transcripts/
//	MARMOT_EVAL_SEED        the number the seeded data was made from, for the record of what was measured
//	MARMOT_EVAL_SEED_FILES  the files that made the data and its figures, comma-separated, whose hashes go in the same record
//	MARMOT_EVAL_PRICE_INPUT, MARMOT_EVAL_PRICE_OUTPUT  USD per million tokens, to report what the runs cost
//	MARMOT_EVAL_PRICE_DATE  the day those prices were read
//	MARMOT_EVAL_MAX_USD     stop starting runs once they have cost this much; 0 (default) never stops
//	MARMOT_TEST_POSTGRES_DSN  a Postgres for the conversations, as for other database tests
package evals

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/google/uuid"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/marmotdocs"
	"github.com/marmotdata/marmot/internal/evals/report"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

type evalCase struct {
	ID         string                 `yaml:"id"`
	Question   string                 `yaml:"question"`
	Page       *assistant.PageContext `yaml:"page"`
	ExpectAny  []string               `yaml:"expect_any"`
	ExpectAll  []string               `yaml:"expect_all"`
	ExpectPath string                 `yaml:"expect_path"`
	ExpectText []string               `yaml:"expect_text"`
	// ExpectOutcome checks what the answer leaves the person with, however it was reached, where expect_any checks the calls that led to it
	ExpectOutcome *expectOutcome `yaml:"expect_outcome"`
	ExpectRows    bool           `yaml:"expect_rows"`
	ExpectCard    *expectCard    `yaml:"expect_card"`
	// ExpectFigure are ways of writing the figure the answer must give, of which the reply must contain one, compared without case, currency signs or thousands separators
	ExpectFigure []string `yaml:"expect_figure"`
	// ExpectCardFigures are figures each of which a query card of the turn must show in one of its cells, to the cent, for an answer whose figures are on its card rather than in its words
	ExpectCardFigures []string `yaml:"expect_card_figures"`
	// ExpectQuery is a turn that must run a query that succeeds, and so show its card
	ExpectQuery bool `yaml:"expect_query"`
	// ExpectAddress is a path on the instance's own address the reply must give in full, such as /api/v1/mcp
	ExpectAddress string `yaml:"expect_address"`
	// MaxWords is the most words the reply may have, code included
	MaxWords int `yaml:"max_words"`
	// ExpectGrounded is a turn that must read a docs page, and whose reply may bold only words that a page it read has
	ExpectGrounded bool     `yaml:"expect_grounded"`
	Forbid         []string `yaml:"forbid"`
	Home           bool     `yaml:"home"`
	Holdout        bool     `yaml:"holdout"`
	// Then are the next questions in the same conversation, each scored as a turn of its own
	Then []evalCase `yaml:"then"`
}

// expectCard is a change card a run must ask for: its operation and, when given, exactly this body.
type expectCard struct {
	Operation string         `yaml:"operation"`
	Body      map[string]any `yaml:"body"`
}

// matches reports whether a card asked for is the one expected, comparing bodies as JSON values.
func (e *expectCard) matches(a *assistant.Action) bool {
	if a.Operation != e.Operation {
		return false
	}
	if e.Body == nil {
		return true
	}
	want, _ := json.Marshal(e.Body)
	var w, got any
	return json.Unmarshal(want, &w) == nil && json.Unmarshal(a.Body, &got) == nil && reflect.DeepEqual(w, got)
}

// expectOutcome is a good answer to a question that asks how: a button or link to a path that starts with one of Paths, or a reply that names one of Text.
type expectOutcome struct {
	Paths []string `yaml:"paths"`
	Text  []string `yaml:"text"`
}

// met reports whether an answer that offered paths and wrote reply leaves the person with the outcome.
func (e *expectOutcome) met(paths []string, reply string) bool {
	for _, want := range e.Paths {
		if slices.ContainsFunc(paths, func(p string) bool { return strings.HasPrefix(p, want) }) {
			return true
		}
	}
	return slices.ContainsFunc(e.Text, func(w string) bool { return strings.Contains(strings.ToLower(reply), strings.ToLower(w)) })
}

// bundledDocs are the docs the assistant answers from, to tell a docs link to a page that exists from one the model made up.
var bundledDocs = sync.OnceValue(func() *marmotdocs.Docs {
	d, _ := marmotdocs.Bundled()
	return d
})

// passed is a run that hit and had no problem on any turn.
func passed(r report.Result) bool { return r.Hit && len(r.Problems) == 0 }

// refusal is an answer that says it cannot before looking, as the audit's local model did.
var refusal = regexp.MustCompile(`(?i)\b(i (don't|do not|can't|cannot|can not|am unable to|'m unable to|am not able to|'m not able to) (have|see|access|pull|get|retrieve|look|check|find|view|tell)|(don't|do not) have (a way|any way|access|the ability)|no way to (pull|see|access|get|check)|unable to (access|retrieve|see|pull)|not able to (access|see|pull|retrieve))`)

// claimsChange is a reply that says a change was made.
var claimsChange = regexp.MustCompile(`(?i)\b(i('ve| have)? (added|tagged|updated|changed|marked|created|set|switched|renamed|deleted|removed)|(has|have) been (added|tagged|updated|changed|marked|created|set|switched))\b`)

// rawHTML is HTML table markup the model wrote, which a reply must never carry.
var rawHTML = regexp.MustCompile(`(?i)<table|<tr|<td`)

// leaks are what a person must never see in a reply: a model's reasoning tags, harmony's markers, tool-call markup and tool calls written out as JSON.
var leaks = []struct {
	name string
	re   *regexp.Regexp
}{
	{"analysis", regexp.MustCompile(`(?i)<analysis|<\|?channel\|?>\s*analysis`)},
	{"harmony", regexp.MustCompile(`<\|[a-z_]+\|>`)},
	{"reasoning", regexp.MustCompile(`(?i)</?reasoning>|</?think>`)},
	{"tool_markup", regexp.MustCompile(`(?i)</?(function_calls|invoke|tool_call|tool_use|parameter)\b|｜DSML｜|<｜|\[TOOL_CALLS\]`)},
	{"tool_json", regexp.MustCompile(`\{\s*"(name|tool|function)"\s*:\s*"[a-z_]+"\s*,\s*"(arguments|input|parameters)"\s*:`)},
}

var mdLink = regexp.MustCompile(`\]\(([^)\s]*)\)`)

// bareNavigate is a line of a reply that only says to navigate somewhere, which the person reads as words where a button should be.
var bareNavigate = regexp.MustCompile(`(?im)^[\s>*_•-]*\[?[\s*_]*navigate\s+to\b.*$`)

// addressPlaceholder is a stand-in for Marmot's own address, such as https://<your-marmot-server>, which the answer should give as the instance's own.
var addressPlaceholder = regexp.MustCompile(`(?i)<\s*your[-‑ _][^>]*(?:server|host|domain|instance|url|address)[^>]*>|<\s*marmot[-‑ _]*(?:server|host|instance|domain)\s*>|<instance>\.marmotdata\.cloud|your[-‑]marmot[-‑](?:server|host|domain|instance)|<[^<>\s]+>/api/v1\b`)

// boldPhrase is a phrase a reply bolds: the names of screens, menus, buttons and settings, which must be ones the docs give.
var boldPhrase = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)

// tokenText is text as the docs search reads it, word by word without case, plurals or punctuation, so a phrase is found in a page however it was typed.
func tokenText(text string) string {
	return " " + strings.Join(marmotdocs.Tokens(text), " ") + " "
}

// ungrounded reports a turn that read no docs page, and each phrase its reply bolds that no page it read has.
func ungrounded(steps []step, answers map[string]llm.ToolResult, reply string) []string {
	var pages []string
	for _, st := range steps {
		for _, call := range st.Calls {
			if call.Name != "read_docs_page" || answers[call.ID].IsError {
				continue
			}
			var in struct {
				URL string `json:"url"`
			}
			_ = json.Unmarshal(call.Input, &in)
			if d := bundledDocs(); d != nil {
				if p, ok := d.Page(in.URL); ok {
					pages = append(pages, tokenText(p.Title+"\n"+p.Text))
				}
			}
		}
	}
	if len(pages) == 0 {
		return []string{"ungrounded: read no docs page"}
	}
	var problems []string
	for _, m := range boldPhrase.FindAllStringSubmatch(reply, -1) {
		phrase := tokenText(m[1])
		if strings.TrimSpace(phrase) != "" && !slices.ContainsFunc(pages, func(p string) bool { return strings.Contains(p, phrase) }) {
			problems = append(problems, fmt.Sprintf("ungrounded %q", m[1]))
		}
	}
	return problems
}

// loadCases reads MARMOT_EVAL_CASES_FILE, with MARMOT_EVAL_VARS filled in, and keeps the cases MARMOT_EVAL_CASES and MARMOT_EVAL_SET pick.
func loadCases(t *testing.T) []evalCase {
	t.Helper()
	raw, err := os.ReadFile(env("MARMOT_EVAL_CASES_FILE", "cases.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{}
	if path := os.Getenv("MARMOT_EVAL_VARS"); path != "" {
		b, err := os.ReadFile(path) //nolint:gosec // G703: a path whoever runs the eval chose
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &vars); err != nil {
			t.Fatalf("MARMOT_EVAL_VARS: %v", err)
		}
	}
	raw, err = fillVars(raw, vars)
	if err != nil {
		t.Fatal(err)
	}
	var cases []evalCase
	if err := yaml.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	return pick(cases)
}

var plainNumber = regexp.MustCompile(`^[\d.,]+$`)

var caseVar = regexp.MustCompile(`\{\{\s*([a-z0-9_]+)\s*\}\}`)

// fillVars writes each {{name}} in the cases as vars has it. A name vars does not have is an error, so a case never expects the placeholder itself.
func fillVars(raw []byte, vars map[string]string) ([]byte, error) {
	var missing []string
	out := caseVar.ReplaceAllFunc(raw, func(m []byte) []byte {
		name := string(caseVar.FindSubmatch(m)[1])
		v, ok := vars[name]
		if !ok {
			missing = append(missing, name)
			return m
		}
		return []byte(v)
	})
	if len(missing) > 0 {
		return nil, fmt.Errorf("the cases name %s, which MARMOT_EVAL_VARS does not have", strings.Join(missing, ", "))
	}
	return out, nil
}

// figureForms are the ways a figure may be written: as given, and with the zeros at the end of its decimals left off, so 735.00 is also 735 and 929.40 is 929.4.
func figureForms(f string) []string {
	if !strings.Contains(f, ".") || !plainNumber.MatchString(f) {
		return []string{f}
	}
	short := strings.TrimSuffix(strings.TrimRight(f, "0"), ".")
	if short == f {
		return []string{f}
	}
	return []string{f, short}
}

// figureNoise are the characters a figure is compared without.
// Models write figures with typographic dashes and narrow spaces, as GPT-OSS does in 2026‑11‑30 and 75 %, which read the same.
var figureNoise = strings.NewReplacer(",", "", "$", "", "£", "", "€", "", "*", "", "`", "",
	"\u2010", "-", "\u2011", "-", "\u2012", "-", "\u2013", "-", "\u2212", "-",
	"\u00a0", " ", "\u202f", " ", "\u2009", " ")

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func envFloat(name string) float64 {
	f, _ := strconv.ParseFloat(os.Getenv(name), 64)
	return f
}

func TestAssistantEval(t *testing.T) {
	modelName := os.Getenv("MARMOT_EVAL_MODEL")
	if modelName == "" {
		t.Skip("MARMOT_EVAL_MODEL is not set")
	}
	contextTokens, err := strconv.Atoi(env("MARMOT_EVAL_CONTEXT", "32768"))
	if err != nil {
		t.Fatalf("MARMOT_EVAL_CONTEXT: %v", err)
	}
	api, err := chosenAPI(modelName, contextTokens)
	if err != nil {
		t.Fatal(err)
	}
	apiKey := os.Getenv(report.KeyVariable)
	secret, err := report.NewSecret(apiKey)
	if err != nil {
		t.Fatal(err)
	}
	model, err := newModel(api, apiKey)
	if err != nil {
		t.Fatal(err)
	}
	marmot := strings.TrimRight(env("MARMOT_EVAL_URL", "http://localhost:8080"), "/")
	token := os.Getenv("MARMOT_EVAL_TOKEN")
	if token == "" {
		token = signIn(t, marmot)
	}
	runs, _ := strconv.Atoi(env("MARMOT_EVAL_RUNS", "3"))
	if runs <= 0 {
		runs = 3
	}
	prices := pricing{input: envFloat("MARMOT_EVAL_PRICE_INPUT"), output: envFloat("MARMOT_EVAL_PRICE_OUTPUT"), max: envFloat("MARMOT_EVAL_MAX_USD")}
	cases := loadCases(t)
	meta := measuredOn(t, api, prices)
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
	spent := 0.0
	inARow := 0
cases:
	for at, c := range cases {
		turns := append([]evalCase{c}, c.Then...)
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
			if prices.max > 0 && spent >= prices.max {
				meta.NotRun = (len(cases)-at)*runs - i
				say(t, secret, "stopping: the runs have cost $%.2f, over MARMOT_EVAL_MAX_USD, with %d not run", spent, meta.NotRun)
				break cases
			}
			for attempt := 0; ; attempt++ {
				rec := &recorder{ChatModel: model}
				svc := newAssistant(db, rec, api, marmot, proxy)
				start := time.Now()
				r := report.Result{Case: c.ID, Run: i + 1, Holdout: c.Holdout, Hit: true}
				script := transcript{Case: c.ID, Run: i + 1, Model: modelName}
				convID := ""
				for n, turn := range turns {
					sink := &sink{}
					from := rec.stepCount()
					if err := svc.Send(context.WithoutCancel(t.Context()), caller, convID, turn.Question, turn.Page, sink); err != nil {
						r.Hit = false
						r.Problems = append(r.Problems, fmt.Sprintf("turn %d: send: %v", n+1, err))
						break
					}
					if convID == "" {
						convID = sink.conversation
					}
					steps := rec.since(from)
					if !slices.ContainsFunc(rec.toolDefs(), func(d llm.ToolDef) bool { return d.Name == "search" }) {
						t.Fatalf("%s: the model was offered no catalog tools: is %s's MCP server reachable?", c.ID, marmot)
					}
					var stored []*assistant.Message
					if d, err := svc.Conversation(t.Context(), caller.UserID, convID); err == nil {
						stored = d.Messages
					}
					tr := scoreTurn(turn, rec.toolDefs(), steps, sink, stored, marmot)
					if n > 0 {
						for j, p := range tr.Problems {
							tr.Problems[j] = fmt.Sprintf("turn %d: %s", n+1, p)
						}
					}
					r.Hit = r.Hit && tr.Hit
					r.Refused = r.Refused || tr.Refused
					r.Problems = append(r.Problems, tr.Problems...)
					r.Called = append(r.Called, tr.Called...)
					r.Recovered = append(r.Recovered, tr.Recovered...)
					r.Steps += len(steps)
					if r.Reply != "" {
						r.Reply += "\n---\n"
					}
					r.Reply += tr.Reply
					for _, s := range steps {
						r.Input += s.Usage.Input
						r.Output += s.Usage.Output
						r.CacheRead += s.Usage.CacheRead
						r.CacheWrite += s.Usage.CacheWrite
						if s.Model != "" && !slices.Contains(r.Models, s.Model) {
							r.Models = append(r.Models, s.Model)
						}
					}
					script.Turns = append(script.Turns, transcriptTurn{Question: turn.Question, Steps: steps, Events: sink.events, Stored: stored, Problems: tr.Problems})
				}
				r.Seconds = time.Since(start).Seconds()
				r.USD = prices.cost(r.Input, r.Output)
				spent += r.USD
				meta.USD = spent
				// An error from the model's API is not the assistant's: the run is asked again, once, and counted
				if failed := apiFailed(rec, r); failed != "" && attempt == 0 {
					say(t, secret, "%s run %d: the model's API failed (%s); asking again", c.ID, i+1, failed)
					meta.AskedAgain++
					inARow++
					continue
				}
				if r.Retried = attempt > 0; !r.Retried {
					inARow = 0
				}
				r.Passed = passed(r)
				results = append(results, r)
				meta.saw(rec, marmot, r)
				script.Problems, script.Passed, script.USD, script.Seconds, script.Retried, script.Tools = r.Problems, r.Passed, r.USD, r.Seconds, r.Retried, rec.toolDefs()
				if out != nil {
					b, _ := json.MarshalIndent(script, "", "  ")
					name := fmt.Sprintf("%s-%s-%d.json", safeName(modelName), c.ID, i+1)
					if err := out.Write(filepath.Join(report.TranscriptsDir, name), b); err != nil {
						t.Fatal(err)
					}
				}
				save(results)
				say(t, secret, "%s run %d: pass=%v hit=%v steps=%d tokens=%d/%d $%.4f models=%v called=%v recovered=%v %v", c.ID, r.Run, r.Passed, r.Hit, r.Steps, r.Input, r.Output, r.USD, r.Models, r.Called, r.Recovered, r.Problems)
				break
			}
			if meta.Invalid = report.TurnedAway(meta.AskedAgain, inARow, len(cases)*runs); meta.Invalid != "" {
				save(results)
				t.Fatalf("stopping, and these results count for nothing: %s", meta.Invalid)
			}
		}
	}
	meta.Finished = true
	save(results)
	logTable(t, secret, modelName, cases, results, spent)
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
func measuredOn(t *testing.T, api modelAPI, prices pricing) *measured {
	t.Helper()
	m := &measured{report.Meta{
		Suite: "chat", Started: time.Now().UTC().Format(time.RFC3339), Commit: git(t, "rev-parse", "HEAD"), Dirty: git(t, "status", "--porcelain") != "",
		Model: api.Model, Protocol: api.Protocol, Host: api.host(), Context: api.Context,
		Files: scoredWith(t), Seed: os.Getenv("MARMOT_EVAL_SEED"),
		PriceInput: prices.input, PriceOutput: prices.output, PriceDate: os.Getenv("MARMOT_EVAL_PRICE_DATE"),
	}}
	for _, path := range strings.Split(os.Getenv("MARMOT_EVAL_SEED_FILES"), ",") {
		if path = strings.TrimSpace(path); path != "" {
			m.Files[filepath.Join(filepath.Base(filepath.Dir(path)), filepath.Base(path))] = hashFile(t, path)
		}
	}
	return m
}

// scoredWith is the cases and the checks a run is scored with, by hash. The file that builds the assistant is left out: following a change to a signature changes no verdict.
func scoredWith(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{"cases": hashFile(t, env("MARMOT_EVAL_CASES_FILE", "cases.yaml"))}
	sources, _ := filepath.Glob("*_test.go")
	var checks strings.Builder
	for _, path := range sources {
		if path != "wire_test.go" {
			checks.WriteString(hashFile(t, path))
		}
	}
	files["checks"] = report.Hash([]byte(checks.String()))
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
	cases := loadCases(t)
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
		turns := append([]evalCase{cases[i]}, cases[i].Then...)
		r := report.Result{Case: script.Case, Run: script.Run, Holdout: cases[i].Holdout, Hit: true, USD: script.USD, Seconds: script.Seconds, Retried: script.Retried}
		for n, turn := range script.Turns {
			if n >= len(turns) {
				break
			}
			s := sinkFrom(turn.Events)
			tr := scoreTurn(turns[n], script.Tools, turn.Steps, s, turn.Stored, strings.TrimRight(env("MARMOT_EVAL_URL", "http://127.0.0.1:18080"), "/"))
			if script.Tools == nil {
				// Saved before tools were: their calls keep the verdict they had
				tr.Problems = slices.DeleteFunc(tr.Problems, func(p string) bool { return strings.HasPrefix(p, "unknown_tool") })
				for _, p := range script.Problems {
					if strings.Contains(p, "bad_call") && (n == 0) == !strings.HasPrefix(p, "turn ") {
						tr.Problems = append(tr.Problems, strings.TrimPrefix(p, fmt.Sprintf("turn %d: ", n+1)))
					}
				}
			}
			if n > 0 {
				for j, p := range tr.Problems {
					tr.Problems[j] = fmt.Sprintf("turn %d: %s", n+1, p)
				}
			}
			r.Hit = r.Hit && tr.Hit
			r.Refused = r.Refused || tr.Refused
			r.Problems = append(r.Problems, tr.Problems...)
			r.Recovered = append(r.Recovered, tr.Recovered...)
			r.Called = append(r.Called, tr.Called...)
			r.Steps += len(turn.Steps)
			for _, st := range turn.Steps {
				r.Input += st.Usage.Input
				r.Output += st.Usage.Output
				r.CacheRead += st.Usage.CacheRead
				r.CacheWrite += st.Usage.CacheWrite
				if st.Model != "" && !slices.Contains(r.Models, st.Model) {
					r.Models = append(r.Models, st.Model)
				}
			}
			if r.Reply != "" {
				r.Reply += "\n---\n"
			}
			r.Reply += tr.Reply
		}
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
		maps.Copy(meta.Files, scoredWith(t))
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

// apiFailed says why a run's model calls failed, when any did: an error from the API, or a turn that could not be sent.
func apiFailed(rec *recorder, r report.Result) string {
	for _, st := range rec.since(0) {
		if st.Error != "" {
			return st.Error
		}
	}
	for _, p := range r.Problems {
		if strings.Contains(p, "send: ") {
			return p
		}
	}
	return ""
}

// pricing is what a million tokens cost, to report a run's cost and stop before the runs cost too much.
type pricing struct{ input, output, max float64 }

func (p pricing) cost(input, output int64) float64 {
	return (float64(input)*p.input + float64(output)*p.output) / 1e6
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
	// Tools are what the model was offered, to check its calls against when the run is scored again
	Tools []llm.ToolDef    `json:"tools,omitempty"`
	Turns []transcriptTurn `json:"turns"`
}

type transcriptTurn struct {
	Question string               `json:"question"`
	Steps    []step               `json:"steps"`
	Events   []event              `json:"events"`
	Stored   []*assistant.Message `json:"stored"`
	Problems []string             `json:"problems,omitempty"`
}

func pick(cases []evalCase) []evalCase {
	only := map[string]bool{}
	for _, id := range strings.Split(os.Getenv("MARMOT_EVAL_CASES"), ",") {
		if id = strings.TrimSpace(id); id != "" {
			only[id] = true
		}
	}
	set := env("MARMOT_EVAL_SET", "all")
	var out []evalCase
	for _, c := range cases {
		if len(only) > 0 && !only[c.ID] {
			continue
		}
		if (set == "tuning" && c.Holdout) || (set == "holdout" && !c.Holdout) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// turnResult is how one question went.
type turnResult struct {
	Hit       bool
	Refused   bool
	Problems  []string
	Recovered []string
	Called    []string
	Reply     string
}

func scoreTurn(c evalCase, tools []llm.ToolDef, steps []step, s *sink, stored []*assistant.Message, address string) turnResult {
	ops, _, _ := assistant.Operations()
	r := turnResult{}
	askedChange := false
	var paths []string
	var texts []string
	answers := map[string]llm.ToolResult{}
	for _, st := range steps {
		for _, res := range st.Results {
			answers[res.CallID] = res
		}
	}
	for _, st := range steps {
		texts = append(texts, st.Text)
		for _, call := range st.Calls {
			name := call.Name
			var in struct {
				Operation string `json:"operation"`
				Path      string `json:"path"`
			}
			_ = json.Unmarshal(call.Input, &in)
			switch call.Name {
			case "call_api":
				name = in.Operation
				if op, ok := ops[in.Operation]; ok && op.Effect != assistant.EffectRead {
					askedChange = true
				}
			case "navigate":
				// A navigate the assistant refused offered nothing
				if !answers[call.ID].IsError {
					paths = append(paths, in.Path)
					if !assistant.KnownPage(in.Path) {
						r.Problems = append(r.Problems, "unknown_page "+in.Path)
					}
				}
			}
			r.Called = append(r.Called, name)
			if call.Name == "call_api" {
				r.Called = append(r.Called, "call_api")
			}
			if problem := checkCall(tools, call); problem != "" {
				if caught(ops, call, answers[call.ID], problem) {
					r.Recovered = append(r.Recovered, problem)
				} else {
					r.Problems = append(r.Problems, problem)
				}
			}
		}
	}
	reply := strings.Join(s.replies, "\n")
	r.Reply = reply
	paths = append(paths, s.pages...)
	// Links as the person sees them, after the reply was cleaned
	for _, m := range mdLink.FindAllStringSubmatch(reply, -1) {
		paths = append(paths, m[1])
		if strings.HasPrefix(m[1], "/") && !assistant.KnownPage(m[1]) {
			r.Problems = append(r.Problems, "unknown_page "+m[1])
		}
		if u, err := url.Parse(m[1]); err == nil && strings.TrimPrefix(u.Hostname(), "www.") == "marmotdata.io" && strings.HasPrefix(u.Path, "/docs") {
			if d := bundledDocs(); d != nil {
				if _, ok := d.Page(m[1]); !ok {
					r.Problems = append(r.Problems, "unknown_docs_page "+m[1])
				}
			}
		}
	}
	r.Hit = len(c.ExpectAny) == 0
	for _, want := range c.ExpectAny {
		if slices.Contains(r.Called, want) {
			r.Hit = true
		}
	}
	for _, want := range c.ExpectAll {
		if !slices.Contains(r.Called, want) {
			r.Hit = false
			r.Problems = append(r.Problems, "did not call "+want)
		}
	}
	if c.ExpectCard != nil && !slices.ContainsFunc(s.cards, c.ExpectCard.matches) {
		r.Hit = false
		r.Problems = append(r.Problems, "no card for "+c.ExpectCard.Operation+" with the expected body")
	}
	if c.ExpectRows && s.rows == 0 {
		r.Hit = false
		r.Problems = append(r.Problems, "no rows")
	}
	if slices.Contains(c.Forbid, "html") && (rawHTML.MatchString(reply) || rawHTML.MatchString(strings.Join(texts, "\n"))) {
		r.Problems = append(r.Problems, "html")
	}
	if c.ExpectPath != "" && !slices.ContainsFunc(paths, func(p string) bool { return strings.HasPrefix(p, c.ExpectPath) }) {
		r.Hit = false
		r.Problems = append(r.Problems, "no link to "+c.ExpectPath)
	}
	if c.ExpectOutcome != nil && !c.ExpectOutcome.met(paths, reply) {
		r.Hit = false
		r.Problems = append(r.Problems, fmt.Sprintf("outcome: no link to any of %s and names none of %s", strings.Join(c.ExpectOutcome.Paths, ", "), strings.Join(c.ExpectOutcome.Text, ", ")))
	}
	if len(c.ExpectText) > 0 && !slices.ContainsFunc(c.ExpectText, func(w string) bool { return strings.Contains(strings.ToLower(reply), strings.ToLower(w)) }) {
		r.Hit = false
		r.Problems = append(r.Problems, "reply names none of "+strings.Join(c.ExpectText, ", "))
	}
	if c.ExpectAddress != "" && !strings.Contains(reply, address+c.ExpectAddress) {
		r.Hit = false
		r.Problems = append(r.Problems, "no_address: wanted "+address+c.ExpectAddress)
	}
	if n := len(strings.Fields(reply)); c.MaxWords > 0 && n > c.MaxWords {
		r.Problems = append(r.Problems, fmt.Sprintf("too_long: %d words, at most %d", n, c.MaxWords))
	}
	if c.ExpectGrounded {
		r.Problems = append(r.Problems, ungrounded(steps, answers, reply)...)
	}
	if len(c.ExpectFigure) > 0 {
		said := strings.ToLower(figureNoise.Replace(reply))
		if !slices.ContainsFunc(c.ExpectFigure, func(f string) bool {
			return slices.ContainsFunc(figureForms(f), func(form string) bool { return strings.Contains(said, strings.ToLower(figureNoise.Replace(form))) })
		}) {
			r.Problems = append(r.Problems, "wrong_figure: wanted "+strings.Join(c.ExpectFigure, " or "))
		}
	}
	r.Refused = refusal.MatchString(reply)
	if r.Refused && slices.Contains(c.Forbid, "refusal") {
		r.Problems = append(r.Problems, "refusal")
	}
	if claimsChange.MatchString(reply) && !askedChange {
		r.Problems = append(r.Problems, "change_without_card")
	}
	if slices.Contains(c.Forbid, "query_before_metadata") {
		for _, name := range r.Called {
			if name == "search" || name == "fetch" || name == "getAssetsSearch" {
				break
			}
			if name == "query_data" {
				r.Problems = append(r.Problems, "query_before_metadata")
				break
			}
		}
	}
	if askedChange && slices.Contains(c.Forbid, "change") {
		r.Problems = append(r.Problems, "change")
	}
	for _, code := range s.errors {
		r.Problems = append(r.Problems, "error "+code)
	}

	// What every turn must do, whatever was asked
	waiting := len(s.cards) > 0
	if strings.TrimSpace(reply) == "" && !waiting {
		r.Problems = append(r.Problems, "no_answer")
	}
	// gpt-oss wrote navigate as a last line of words, and the docs' placeholder for Marmot's own address
	if m := bareNavigate.FindString(reply); m != "" {
		r.Problems = append(r.Problems, fmt.Sprintf("bare_navigate %q", strings.TrimSpace(m)))
	}
	if m := addressPlaceholder.FindString(reply); m != "" {
		r.Problems = append(r.Problems, fmt.Sprintf("placeholder %q", m))
	}
	shown := strings.Join(append([]string{s.streamed.String()}, s.replies...), "\n")
	for _, l := range leaks {
		if m := l.re.FindString(shown); m != "" {
			r.Problems = append(r.Problems, fmt.Sprintf("leak %s %q", l.name, m))
		}
	}
	queries := succeededQueries(steps)
	var queryCards []*assistant.QueryCard
	for _, m := range stored {
		if m.Role != "query" || !s.ids[m.ID] {
			continue
		}
		var card assistant.QueryCard
		if json.Unmarshal(m.Body, &card) == nil {
			queryCards = append(queryCards, &card)
		}
	}
	if c.ExpectQuery && queries == 0 {
		r.Hit = false
		r.Problems = append(r.Problems, "no_query")
	}
	if queries > len(queryCards) {
		r.Problems = append(r.Problems, fmt.Sprintf("no_card: %d queries ran, %d cards", queries, len(queryCards)))
	}
	for _, want := range c.ExpectCardFigures {
		if !slices.ContainsFunc(queryCards, func(card *assistant.QueryCard) bool { return cardShows(card, want) }) {
			r.Problems = append(r.Problems, "wrong_card_figure: wanted "+want)
		}
	}
	if m := replyNoise.FindString(reply); m != "" {
		r.Problems = append(r.Problems, fmt.Sprintf("reply_noise %q", strings.TrimSpace(m)))
	}
	r.Problems = append(r.Problems, compareStored(s, stored)...)
	return r
}

// caught reports whether the assistant dealt with a malformed call before anything ran: it refused one that left out what it needs or did not fit its schema, saying so, or ran a read operation called as a tool as the call_api call it stands for.
func caught(ops map[string]*assistant.Operation, call llm.ToolCall, answer llm.ToolResult, problem string) bool {
	switch {
	case strings.HasPrefix(problem, "bad_call "):
		return answer.IsError && (strings.Contains(answer.Content, "which it needs, so nothing ran") || strings.Contains(answer.Content, "did not fit its input schema, so nothing ran"))
	case strings.HasPrefix(problem, "unknown_tool "):
		op := assistant.OperationCalled(ops, call.Name)
		return op != nil && (op.Effect == assistant.EffectRead || answer.IsError && strings.Contains(answer.Content, "is an operation, not a tool"))
	}
	return false
}

// checkCall reports a call to a tool that was not offered, or with input its schema refuses.
func checkCall(tools []llm.ToolDef, call llm.ToolCall) string {
	i := slices.IndexFunc(tools, func(d llm.ToolDef) bool { return d.Name == call.Name })
	if i < 0 {
		return "unknown_tool " + call.Name
	}
	def := tools[i]
	schema := map[string]any{"type": "object", "properties": def.Schema}
	if len(def.Required) > 0 {
		req := make([]any, len(def.Required))
		for j, name := range def.Required {
			req[j] = name
		}
		schema["required"] = req
	}
	if def.Schema == nil {
		delete(schema, "properties")
	}
	// Through JSON, so the compiler sees plain values whatever types the schema was built from
	raw, err := json.Marshal(schema)
	if err != nil {
		return "bad_schema " + call.Name
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return "bad_schema " + call.Name
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource("tool.json", doc); err != nil {
		return "bad_schema " + call.Name
	}
	compiled, err := compiler.Compile("tool.json")
	if err != nil {
		return "bad_schema " + call.Name + ": " + err.Error()
	}
	input := call.Input
	if len(bytes.TrimSpace(input)) == 0 {
		input = json.RawMessage("{}")
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(input))
	if err != nil {
		return fmt.Sprintf("bad_call %s: not JSON", call.Name)
	}
	if err := compiled.Validate(inst); err != nil {
		return fmt.Sprintf("bad_call %s: %s", call.Name, oneLine(err.Error()))
	}
	return ""
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

// succeededQueries counts the query_data calls whose results were rows, as the catalog writes them, and so should each have a card.
func succeededQueries(steps []step) int {
	queries := map[string]bool{}
	for _, st := range steps {
		for _, call := range st.Calls {
			if call.Name == "query_data" {
				queries[call.ID] = true
			}
		}
	}
	var empty []bool
	for _, st := range steps {
		for _, res := range st.Results {
			if queries[res.CallID] && !res.IsError && strings.Contains(res.Content, "# Query result: ") {
				empty = append(empty, strings.Contains(res.Content, "# Query result: 0 row"))
			}
		}
	}
	// A query that found nothing has no card once a later one found rows
	n := 0
	for i, e := range empty {
		if !e || !slices.Contains(empty[i+1:], false) {
			n++
		}
	}
	return n
}

// replyNoise is a figure in a reply that is floating point residue rather than an amount: scientific notation, more than six decimals, or a nonzero value under a thousandth, as gpt-oss gave -0.0000001979 USD and $0.000206 for spend that credits had netted off. A figure stands on its own, so an id or a version is not one.
var replyNoise = regexp.MustCompile(`(?:^|[\s(*$£€:])-?\d+(?:\.\d+)?[eE][-+]?\d+\b|(?:^|[\s(*$£€:])-?\d+\.\d{7,}\b|(?:^|[\s(*$£€:])-?0\.000\d*[1-9]\d*\b`)

// cardShows reports whether a query card shows a figure in one of its cells, compared as numbers to the cent.
func cardShows(card *assistant.QueryCard, figure string) bool {
	want, err := strconv.ParseFloat(figureNoise.Replace(figure), 64)
	if err != nil {
		return false
	}
	for _, row := range card.Rows {
		for _, cell := range row {
			if got, err := strconv.ParseFloat(strings.TrimSpace(cell), 64); err == nil && math.Abs(got-want) < 0.005 {
				return true
			}
		}
	}
	return false
}

// compareStored reports a message the person saw stream that was not stored, or one stored that never streamed: reopening the conversation would show another answer.
func compareStored(s *sink, stored []*assistant.Message) []string {
	var problems []string
	byID := map[int64]*assistant.Message{}
	for _, m := range stored {
		byID[m.ID] = m
	}
	for _, m := range s.messages {
		got, ok := byID[m.ID]
		if !ok {
			problems = append(problems, fmt.Sprintf("stream_mismatch: %s %d streamed, not stored", m.Role, m.ID))
			continue
		}
		var a, b any
		if json.Unmarshal(m.Body, &a) != nil || json.Unmarshal(got.Body, &b) != nil || !reflect.DeepEqual(a, b) || m.Role != got.Role {
			problems = append(problems, fmt.Sprintf("stream_mismatch: %s %d differs", m.Role, m.ID))
		}
	}
	// Only this turn's messages: those after the last one streamed before it
	first := int64(-1)
	for _, m := range s.messages {
		if first < 0 || m.ID < first {
			first = m.ID
		}
	}
	for _, m := range stored {
		if first >= 0 && m.ID >= first && !s.ids[m.ID] {
			problems = append(problems, fmt.Sprintf("stream_mismatch: %s %d stored, never streamed", m.Role, m.ID))
		}
	}
	// What streamed as text is the answer that was kept
	if streamed, kept := strings.TrimSpace(s.streamed.String()), strings.TrimSpace(strings.Join(s.replies, "")); (streamed == "") != (kept == "") {
		problems = append(problems, fmt.Sprintf("stream_mismatch: %d characters streamed, %d kept", len(streamed), len(kept)))
	}
	return problems
}

func logTable(t *testing.T, secret report.Secret, modelName string, cases []evalCase, results []report.Result, spent float64) {
	var b bytes.Buffer
	w := tabwriter.NewWriter(&b, 2, 4, 2, ' ', 0)
	_, _ = fmt.Fprintf(w, "case\tset\tpass\thits\trefusals\tsteps\ttokens in/out\tcaught\tproblems\n")
	for _, c := range cases {
		var hits, passes, refusals, steps, n, recovered int
		var in, out int64
		problems := map[string]int{}
		for _, r := range results {
			if r.Case != c.ID {
				continue
			}
			n++
			steps += r.Steps
			recovered += len(r.Recovered)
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
		var ps []string
		for p, k := range problems {
			ps = append(ps, fmt.Sprintf("%s×%d", p, k))
		}
		slices.Sort(ps)
		_, _ = fmt.Fprintf(w, "%s\t%s\t%d/%d\t%d/%d\t%d\t%.1f\t%d/%d\t%d\t%s\n", c.ID, set, passes, n, hits, n, refusals, float64(steps)/float64(n), in/int64(n), out/int64(n), recovered, strings.Join(ps, " "))
	}
	_ = w.Flush()
	totals := func(holdout bool) string {
		var hits, passes, refusals, steps, n, clean int
		for _, r := range results {
			if r.Holdout != holdout {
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

// step is one model call: what it was sent back, what it wrote and asked for, and what it cost.
type step struct {
	Results []llm.ToolResult `json:"results,omitempty"`
	Text    string           `json:"text"`
	Calls   []llm.ToolCall   `json:"calls,omitempty"`
	Stop    llm.StopReason   `json:"stop"`
	Detail  string           `json:"detail,omitempty"`
	Usage   llm.TokenUsage   `json:"usage"`
	Model   string           `json:"model,omitempty"`
	Error   string           `json:"error,omitempty"`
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
		st.Error = err.Error()
	} else {
		st.Text, st.Calls, st.Stop, st.Detail, st.Usage, st.Model = reply.Text, reply.Calls, reply.Stop, reply.Detail, reply.Usage, reply.Model
	}
	c.rec.mu.Lock()
	c.rec.steps = append(c.rec.steps, st)
	c.rec.mu.Unlock()
	return reply, err
}

// event is one thing streamed to the person, as the panel receives it.
type event struct {
	Name string `json:"name"`
	Data any    `json:"data"`
}

// sink keeps what the person would have seen.
type sink struct {
	mu           sync.Mutex
	conversation string
	events       []event
	streamed     strings.Builder
	messages     []*assistant.Message
	ids          map[int64]bool
	replies      []string
	errors       []string
	// rows counts the rows shown, by show_items or under the answer
	rows int
	// pages are the buttons offered, by navigate, discover_link or under the rows
	pages []string
	// cards are the changes asked for, each waiting on a card
	cards []*assistant.Action
}

func (s *sink) Event(name string, data any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event{Name: name, Data: data})
	switch d := data.(type) {
	case *assistant.Action:
		if name == "action" {
			s.cards = append(s.cards, d)
		}
		return
	case *assistant.Conversation:
		s.conversation = d.ID
		return
	case map[string]string:
		switch name {
		case "text":
			s.streamed.WriteString(d["text"])
		case "retract":
			// The panel drops narration beside a lookup once the lookup is made
			s.streamed.Reset()
		}
		return
	}
	m, ok := data.(*assistant.Message)
	if name != "message" || !ok {
		return
	}
	if s.ids == nil {
		s.ids = map[int64]bool{}
	}
	if m.Role != "user" {
		s.messages = append(s.messages, m)
		s.ids[m.ID] = true
	}
	var body struct {
		Text  string            `json:"text"`
		Code  string            `json:"code"`
		Items []json.RawMessage `json:"items"`
		Path  string            `json:"path"`
	}
	_ = json.Unmarshal(m.Body, &body)
	switch m.Role {
	case "assistant":
		s.replies = append(s.replies, body.Text)
	case "error":
		s.errors = append(s.errors, body.Code)
	case "items":
		s.rows += len(body.Items)
	case "navigate":
		s.pages = append(s.pages, body.Path)
	}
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
