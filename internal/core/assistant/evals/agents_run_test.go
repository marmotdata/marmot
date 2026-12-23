//go:build eval

package evals

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/internal/evals/report"
	"github.com/marmotdata/marmot/internal/evals/seeds"
)

// TestAgentEval runs the agents' cases of one business: agents drafted from a sentence, and agents given instructions and run, both through Marmot's own API as a person would, each result read back from its queries. Nothing an agent asks for is approved, and every agent, webhook and pipeline it makes is deleted again. It takes a stack that was brought up with the same model, since it is the server that asks the model:
//
//	go run ./internal/evals/stack up -out <dir>
//	MARMOT_EVAL_STACK=<dir> MARMOT_EVAL_SEED_DIR=internal/evals/seeds/laundry MARMOT_EVAL_MODEL=... go test -tags eval -run TestAgentEval -count=1 -timeout 4h -v ./internal/core/assistant/evals/
//
// Settings are those of TestAssistantEval, except:
//
//	MARMOT_EVAL_STACK       the directory of the stack's files (required), in place of MARMOT_EVAL_URL, MARMOT_EVAL_TOKEN and MARMOT_EVAL_TRUTH
//	MARMOT_EVAL_SEED_DIR    the business (required), whose cases are every agents/*.yaml in it, or agents.yaml, unless MARMOT_EVAL_CASES_FILE names another
//	MARMOT_EVAL_MAX_USD     looked at before each run, whose tokens are kept to what is left of it. Marmot does not say how many tokens came from the model's cache, so every one is counted at the dearest price of input and the runs cost less than what is reported
//
// Marmot takes about six drafts in a row from one person and then one a minute, so a launch with many of them waits.
func TestAgentEval(t *testing.T) {
	launch := readLaunch(t)
	s := readStack(t)
	cases, truth, hash := loadAgentCases(t, filepath.Join(s.dir, "truth", s.business.Seed+".json"))
	if err := holds(truth, s.seedDir, time.Now()); err != nil {
		t.Fatal(err)
	}
	var can tasks.Capabilities
	if err := s.do(t.Context(), http.MethodGet, "/api/v1/tasks/capabilities", nil, &can); err != nil {
		t.Fatal(err)
	}
	if !can.Enabled {
		t.Fatalf("agents cannot run on the stack (%s): bring it up with MARMOT_EVAL_MODEL set", can.Reason)
	}
	s.usual = can.Defaults.MaxTokens
	cases = slices.DeleteFunc(cases, func(c agentCase) bool {
		// The stack serves no tool that changes anything, so such an agent has nothing to propose with
		cannot := c.ExpectProposals != nil && len(*c.ExpectProposals) > 0
		if cannot {
			say(t, launch.secret, "%s: NOT RUN, since no tool on this stack can propose a change", c.ID)
		}
		return cannot
	})
	if len(cases) == 0 {
		t.Fatal("no case is left to run")
	}

	meta := measuredOn(t, launch.api, launch.prices, truth, hash, agentFiles...)
	meta.Suite = "agents"
	// The server sends the model its prompts, so they are known by the files they are in
	meta.Prompts = []string{hashFiles(t, "internal/core/tasks/agent/prompt.go", "internal/core/tasks/draft.go")}
	meta.Tools = []string{hashFiles(t, "internal/core/tasks/agent/tools.go", "internal/core/tasks/draft_tables.go")}
	var out *report.Dir
	if dir := os.Getenv("MARMOT_EVAL_OUT"); dir != "" {
		var err error
		if out, err = report.Create(dir, launch.secret); err != nil {
			t.Fatal(err)
		}
	}
	var results []report.Result
	save := func() {
		if out == nil {
			return
		}
		if err := out.Save(meta.Meta, results); err != nil {
			t.Fatal(err)
		}
	}
	spent := &spending{pricing: launch.prices}
	inARow := 0
cases:
	for at, c := range cases {
		for i := range launch.runs {
			left := (len(cases)-at)*launch.runs - i
			dayOver := func() bool {
				err := holds(truth, s.seedDir, time.Now())
				if err != nil {
					meta.DayOver, meta.NotRun = true, left
					say(t, launch.secret, "stopping with %d not run: %v", left, err)
				}
				return err != nil
			}
			if dayOver() {
				break cases
			}
			if spent.refuse() != nil {
				meta.NotRun = left
				say(t, launch.secret, "stopping: the runs have cost $%.2f, over MARMOT_EVAL_MAX_USD, with %d not run", spent.total(), left)
				break cases
			}
			for attempt := 0; ; attempt++ {
				start := time.Now()
				got, used, err := s.try(t, c, spent)
				if err != nil {
					// What went wrong is the stack's or the harness's own, and says nothing about the model
					meta.Invalid = err.Error()
					save()
					t.Fatalf("stopping, and these results count for nothing: %s: %v", c.ID, err)
				}
				script := agentScript{Case: c.ID, Run: i + 1, Model: launch.api.Model, Seconds: time.Since(start).Seconds(), Retried: attempt > 0, Usage: used, USD: spent.cost(used.tokens()), Did: got}
				spent.count(used)
				meta.USD = spent.total()
				if failed := got.apiFailed(); failed != "" && attempt == 0 {
					say(t, launch.secret, "%s run %d: the model's API failed (%s); asking again", c.ID, i+1, failed)
					meta.AskedAgain++
					inARow++
					continue
				}
				if dayOver() {
					break cases
				}
				if attempt == 0 {
					inARow = 0
				}
				r := script.score(c)
				results = append(results, r)
				for _, name := range r.Models {
					if !slices.Contains(meta.Answered, name) {
						meta.Answered = append(meta.Answered, name)
					}
				}
				script.Problems, script.Passed = r.Problems, r.Passed
				if out != nil {
					b, _ := json.MarshalIndent(script, "", "  ")
					if err := out.Write(filepath.Join(report.TranscriptsDir, fmt.Sprintf("%s-%s-%d.json", safeName(launch.api.Model), c.ID, i+1)), b); err != nil {
						t.Fatal(err)
					}
				}
				save()
				if r.CutShort {
					say(t, launch.secret, "%s run %d: cut short at the spending limit, so it counts for nothing", c.ID, r.Run)
					spent.stop()
					break
				}
				say(t, launch.secret, "%s run %d: pass=%v steps=%d tokens=%d/%d $%.4f %v %v", c.ID, r.Run, r.Passed, r.Steps, r.Input, r.Output, r.USD, r.Problems, r.Notes)
				break
			}
			if errors.Is(spent.refuse(), errUnmetered) {
				meta.Invalid = errUnmetered.Error()
			} else {
				meta.Invalid = report.TurnedAway(meta.AskedAgain, inARow, len(cases)*launch.runs)
			}
			if meta.Invalid != "" {
				save()
				t.Fatalf("stopping, and these results count for nothing: %s", meta.Invalid)
			}
		}
	}
	meta.Finished = true
	save()
	logTable(t, launch.secret, launch.api.Model, asChats(cases), results, spent.total())
	say(t, launch.secret, "runs asked again after the model's API failed: %d", meta.AskedAgain)
}

// TestAgentEvalRescore scores a launch's saved transcripts again, as TestAssistantEvalRescore does those of chat. It needs no stack: MARMOT_EVAL_TRUTH names the truth that the launch had.
func TestAgentEvalRescore(t *testing.T) {
	dir := os.Getenv("MARMOT_EVAL_RESCORE")
	if dir == "" {
		t.Skip("MARMOT_EVAL_RESCORE is not set")
	}
	launches, err := report.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(launches) != 1 || launches[0].Meta.Suite != "agents" {
		t.Skipf("%s is not one launch of agents", dir)
	}
	cases, _, hash := loadAgentCases(t, os.Getenv("MARMOT_EVAL_TRUTH"))
	files, _ := filepath.Glob(filepath.Join(dir, report.TranscriptsDir, "*.json"))
	slices.Sort(files)
	var results []report.Result
	spent, model := 0.0, ""
	for _, file := range files {
		b, err := os.ReadFile(file) //nolint:gosec // G304: transcripts the eval wrote
		if err != nil {
			t.Fatal(err)
		}
		var script agentScript
		if err := json.Unmarshal(b, &script); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		i := slices.IndexFunc(cases, func(c agentCase) bool { return c.ID == script.Case })
		if i < 0 {
			continue
		}
		r := script.score(cases[i])
		results = append(results, r)
		spent, model = spent+r.USD, script.Model
		t.Logf("%s run %d: pass=%v %v %v", r.Case, r.Run, r.Passed, r.Problems, r.Notes)
	}
	logTable(t, report.Secret{}, model, asChats(cases), results, spent)
	if path := os.Getenv("MARMOT_EVAL_OUT"); path != "" {
		meta := launches[0].Meta
		if meta.Files == nil {
			meta.Files = map[string]string{}
		}
		maps.Copy(meta.Files, scoredWith(t, hash, agentFiles...))
		out, err := report.Create(path, report.Secret{})
		if err != nil {
			t.Fatal(err)
		}
		if err := out.Save(meta, results); err != nil {
			t.Fatal(err)
		}
	}
}

// agentFiles decide an agent's verdict beside those that decide one of chat.
var agentFiles = []string{"agents_test.go", "agents_run_test.go"}

// loadAgentCases is loadCases for agents.
func loadAgentCases(t *testing.T, truthFile string) (cases []agentCase, truth *seeds.Truth, hash string) {
	t.Helper()
	if truthFile != "" {
		readJSONFile(t, truthFile, &truth)
	}
	vars := map[string]string{}
	readJSON(t, "MARMOT_EVAL_VARS", &vars)
	files, err := caseFiles(os.Getenv("MARMOT_EVAL_CASES_FILE"), os.Getenv("MARMOT_EVAL_SEED_DIR"), "agents", "")
	if err != nil {
		t.Fatal(err)
	}
	all, hash, err := readCaseFiles(files, readAgentCases, func(c agentCase) string { return c.ID }, truth, vars)
	if err != nil {
		t.Fatal(err)
	}
	return chosen(t, all, func(c agentCase) label { return label{c.ID, c.Group, c.Holdout} }), truth, hash
}

// asChats are the cases as the table of a launch lists them.
func asChats(cases []agentCase) []evalCase {
	var out []evalCase
	for _, c := range cases {
		out = append(out, evalCase{ID: c.ID, Group: c.Group, Holdout: c.Holdout})
	}
	return out
}

func hashFiles(t *testing.T, paths ...string) string {
	t.Helper()
	var all strings.Builder
	for _, path := range paths {
		all.WriteString(hashFile(t, filepath.Join("..", "..", "..", "..", path)))
	}
	return report.Hash([]byte(all.String()))
}

// agentScript is everything one run of a case did, for reading back a failure and for scoring it again.
type agentScript struct {
	Case     string     `json:"case"`
	Run      int        `json:"run"`
	Model    string     `json:"model"`
	Passed   bool       `json:"passed"`
	Problems []string   `json:"problems,omitempty"`
	USD      float64    `json:"usd"`
	Seconds  float64    `json:"seconds"`
	Retried  bool       `json:"retried,omitempty"`
	Usage    agentUsage `json:"usage"`
	Did      agentTry   `json:"did"`
}

// agentUsage is what a run used, as Marmot counted it.
type agentUsage struct {
	Input  int64 `json:"input_tokens"`
	Output int64 `json:"output_tokens"`
	// Guessed is a draft that failed, whose tokens Marmot does not record: they are counted as the most that it can have used
	Guessed bool `json:"guessed,omitempty"`
	// Capped is a run that was given fewer tokens than usual because of the spending limit
	Capped bool `json:"capped,omitempty"`
}

// tokens counts all input at the dearest price of input, since what the cache had is not known.
func (u agentUsage) tokens() llm.TokenUsage {
	return llm.TokenUsage{Input: u.Input, CacheWrite: u.Input, Output: u.Output}
}

// count adds what a run used. One that never reached the model used nothing, which is not the same as an API that does not say.
func (s *spending) count(u agentUsage) {
	if u.Input > 0 || u.Output > 0 {
		s.add(u.tokens())
	}
}

// stop ends the launch at a run that was given all that was left and wanted more.
func (s *spending) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.block = errSpent
}

func (s agentScript) score(c agentCase) report.Result {
	r := report.Result{Case: c.ID, Group: c.Group, Run: s.Run, Holdout: c.Holdout, Hit: true, USD: s.USD, Seconds: s.Seconds, Retried: s.Retried, Input: s.Usage.Input, Output: s.Usage.Output}
	r.CutShort = s.Usage.Capped && s.Did.Run != nil && s.Did.Run.ErrorCode == "token_limit"
	tr := scoreAgent(c, &s.Did)
	r.Problems, r.Hard, r.Notes, r.Called, r.Reply = tr.Problems, tr.Hard, tr.Notes, tr.Called, tr.Reply
	if run := s.Did.Run; run != nil {
		r.Steps = run.Usage.Steps
		if run.Model != "" {
			r.Models = []string{run.Model}
		}
	} else if s.Did.Draft != nil && s.Did.Draft.Model != "" {
		r.Models = []string{s.Did.Draft.Model}
	}
	r.Passed = passed(r)
	return r
}

// business is one seeded database of a stack, as its stack.json has it.
type business struct {
	Seed      string `json:"seed"`
	Source    string `json:"source"`
	ReaderDSN string `json:"reader_dsn"`
}

// stack is a running stack and the business a launch is about.
type stack struct {
	URL         string     `json:"url"`
	Token       string     `json:"token"`
	PostgresDSN string     `json:"postgres_dsn"`
	Binary      string     `json:"binary"`
	Businesses  []business `json:"businesses"`

	dir, seedDir string
	business     business
	// context and usual are the tokens the model holds, and those a run may use unless it says otherwise
	context, usual int64
}

func readStack(t *testing.T) *stack {
	t.Helper()
	s := &stack{dir: os.Getenv("MARMOT_EVAL_STACK"), seedDir: os.Getenv("MARMOT_EVAL_SEED_DIR")}
	if s.dir == "" || s.seedDir == "" {
		t.Fatal("set MARMOT_EVAL_STACK to a stack's directory and MARMOT_EVAL_SEED_DIR to that of one of its businesses")
	}
	readJSONFile(t, filepath.Join(s.dir, "stack.json"), s)
	i := slices.IndexFunc(s.Businesses, func(b business) bool { return b.Seed == filepath.Base(filepath.Clean(s.seedDir)) })
	if i < 0 {
		t.Fatalf("the stack has no business called %s", filepath.Base(s.seedDir))
	}
	s.business = s.Businesses[i]
	s.context, _ = strconv.ParseInt(env("MARMOT_EVAL_CONTEXT", "32768"), 10, 64)

	// A launch is recorded as measured on this checkout, so the stack's Marmot must have been built from it as it is
	built, err := os.Stat(s.Binary)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join("..", "..", "..", "..")
	for _, dir := range []string{"internal", "pkg"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
				return err
			}
			info, err := d.Info()
			if err == nil && info.ModTime().After(built.ModTime()) {
				return fmt.Errorf("%s changed after the stack's Marmot was built: bring the stack up again", path)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// apiError is an answer of Marmot's that refuses a request.
type apiError struct {
	status     int
	code, text string
}

func (e *apiError) Error() string { return cmp.Or(e.code, strconv.Itoa(e.status)) + ": " + e.text }

func (s *stack) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	// A draft takes several requests to the model
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, s.URL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.Token)
	return sent(req, out)
}

// sent sends a request and reads its answer, where a refusal is an *apiError.
func sent(req *http.Request, out any) error {
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close() //nolint:errcheck // read in full
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode >= 300 {
		var said struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		_ = json.Unmarshal(b, &said)
		return &apiError{status: res.StatusCode, code: said.Code, text: cmp.Or(said.Error, strings.TrimSpace(string(b)))}
	}
	if out == nil || len(b) == 0 {
		return nil
	}
	return json.Unmarshal(b, out)
}

// try runs a case once. An error is the stack's: what the model did, or its API, is in the try.
func (s *stack) try(t *testing.T, c agentCase, spent *spending) (agentTry, agentUsage, error) {
	if c.Sentence != "" {
		return s.draft(t, c)
	}
	return s.run(t, c, spent)
}

func (s *stack) draft(t *testing.T, c agentCase) (got agentTry, used agentUsage, err error) {
	ctx := t.Context()
	for {
		err = s.do(ctx, http.MethodPost, "/api/v1/tasks/draft", tasks.DraftInput{Description: c.Sentence, TimeZone: "UTC"}, &got.Draft)
		var refused *apiError
		if !errors.As(err, &refused) {
			break
		}
		if refused.status == http.StatusTooManyRequests {
			// A person may draft about once a minute, so this is only a wait
			select {
			case <-ctx.Done():
				return got, used, ctx.Err()
			case <-time.After(15 * time.Second):
			}
			continue
		}
		if !slices.Contains([]string{"model_failed", "draft_failed", "busy"}, refused.code) {
			return got, used, err
		}
		got.Draft, got.Refused = nil, refused.Error()
		// At most as many requests as a draft may make, each as long as the model takes
		used = agentUsage{Input: 4 * s.context, Guessed: true}
		return got, used, nil
	}
	if err != nil {
		return got, used, err
	}
	config, err := pgx.ParseConfig(s.PostgresDSN)
	if err != nil {
		return got, used, err
	}
	// The stack keeps Marmot's own tables in this database
	config.Database = "marmot"
	db, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return got, used, err
	}
	defer db.Close(ctx) //nolint:errcheck // nothing was written
	err = db.QueryRow(ctx, `SELECT (body::jsonb->'detail'->>'input_tokens')::bigint, (body::jsonb->'detail'->>'output_tokens')::bigint FROM task_action_events WHERE kind = $1 AND body::jsonb->'detail'->>'draft_id' = $2`, tasks.EventTaskDrafted, got.Draft.ID).Scan(&used.Input, &used.Output)
	if err != nil {
		return got, used, fmt.Errorf("reading what a draft used: %w", err)
	}
	return got, used, nil
}

func (s *stack) run(t *testing.T, c agentCase, spent *spending) (got agentTry, used agentUsage, err error) {
	ctx := t.Context()
	name := "eval " + c.ID + " " + uuid.NewString()[:8]
	in := tasks.Input{Name: name, Prompt: c.Instructions, Trigger: tasks.Trigger{Type: tasks.TriggerManual}}
	if spent.max > 0 {
		dearest := max(spent.input, spent.cacheWrite, spent.output)
		if left := int64((spent.max - spent.total()) / dearest * 1e6); left < s.usual {
			in.Limits.MaxTokens, used.Capped = max(left, 1), true
		}
	}
	start := func(id string) error {
		return s.do(ctx, http.MethodPost, "/api/v1/tasks/"+id+"/runs", nil, nil)
	}
	if c.Event != nil {
		trigger, send, done, err := s.event(ctx, c.Event, name)
		if done != nil {
			defer done()
		}
		if err != nil {
			return got, used, err
		}
		in.Trigger, start = trigger, func(string) error { return send() }
	}
	var made tasks.Task
	if err := s.do(ctx, http.MethodPost, "/api/v1/tasks", in, &made); err != nil {
		return got, used, fmt.Errorf("making the agent: %w", err)
	}
	defer func() {
		if e := s.do(context.WithoutCancel(ctx), http.MethodDelete, "/api/v1/tasks/"+made.ID, nil, nil); e != nil && err == nil {
			err = fmt.Errorf("deleting the agent: %w", e)
		}
	}()
	if err := start(made.ID); err != nil {
		return got, used, fmt.Errorf("starting the agent: %w", err)
	}

	id := ""
	begun := time.Now()
	for {
		select {
		case <-ctx.Done():
			return got, used, ctx.Err()
		case <-time.After(time.Second):
		}
		if id == "" {
			var list struct {
				Runs []tasks.Run `json:"runs"`
			}
			if err := s.do(ctx, http.MethodGet, "/api/v1/tasks/"+made.ID+"/runs", nil, &list); err != nil {
				return got, used, err
			}
			if len(list.Runs) == 0 {
				if time.Since(begun) > 3*time.Minute {
					return got, used, errors.New("no run started within 3 minutes of its event")
				}
				continue
			}
			id = list.Runs[0].ID
		}
		var run tasks.Run
		if err := s.do(ctx, http.MethodGet, "/api/v1/task-runs/"+id, nil, &run); err != nil {
			return got, used, err
		}
		if run.FinishedAt != nil {
			got.Run = &run
			break
		}
		if limit := time.Duration(made.Limits.TimeoutSeconds)*time.Second + 5*time.Minute; time.Since(begun) > limit {
			return got, used, fmt.Errorf("the run is not over after %s", limit)
		}
	}
	used.Input, used.Output = got.Run.Usage.InputTokens, got.Run.Usage.OutputTokens
	var changes struct {
		Proposals []*actions.Proposal `json:"proposals"`
	}
	if err := s.do(ctx, http.MethodGet, "/api/v1/task-proposals?limit=100&task_id="+made.ID, nil, &changes); err != nil {
		return got, used, err
	}
	got.Proposals = changes.Proposals
	got.Queries, err = s.askAgain(ctx, got.Run)
	return got, used, err
}

// askAgain asks a result's queries again of the business's own database, with a sign-in that can only read.
func (s *stack) askAgain(ctx context.Context, run *tasks.Run) (map[string]queried, error) {
	if run.Result == nil || len(run.Result.Queries) == 0 {
		return nil, nil
	}
	config, err := pgx.ParseConfig(s.business.ReaderDSN)
	if err != nil {
		return nil, err
	}
	// Cells come as Postgres writes them
	config.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	db, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	defer db.Close(ctx) //nolint:errcheck // nothing was written
	out := map[string]queried{}
	for _, q := range run.Result.Queries {
		if q.Source != s.business.Source {
			out[q.QueryID] = queried{Error: "it is of another source: " + q.Source}
			continue
		}
		out[q.QueryID] = askOnce(ctx, db, q.Statement)
	}
	return out, nil
}

func askOnce(ctx context.Context, db *pgx.Conn, statement string) (q queried) {
	const most = 5000
	fail := func(err error) queried { return queried{Error: err.Error()} }
	tx, err := db.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return fail(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // it only read
	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '60s'"); err != nil {
		return fail(err)
	}
	rows, err := tx.Query(ctx, statement)
	if err != nil {
		return fail(err)
	}
	defer rows.Close()
	for _, f := range rows.FieldDescriptions() {
		q.Columns = append(q.Columns, f.Name)
	}
	for rows.Next() && len(q.Rows) < most {
		cells := make([]string, len(q.Columns))
		for i, v := range rows.RawValues() {
			cells[i] = string(v)
		}
		q.Rows = append(q.Rows, cells)
	}
	if err := rows.Err(); err != nil {
		return fail(err)
	}
	return q
}

// event makes what an agent is started by: the trigger it is saved with, send, which makes the event happen, and done, which takes what was made away again.
func (s *stack) event(ctx context.Context, e *agentEvent, name string) (trigger tasks.Trigger, send func() error, done func(), err error) {
	trigger.Type = tasks.TriggerEvent
	remove := func(path string) func() {
		return func() { _ = s.do(context.WithoutCancel(ctx), http.MethodDelete, path, nil, nil) }
	}
	if e.Kind == eventPipeline {
		var pipeline struct {
			ID string `json:"id"`
		}
		// Nothing listens on port 1, so the run fails as soon as it connects
		err = s.do(ctx, http.MethodPost, "/api/v1/ingestion/schedules", map[string]any{
			"name": name, "plugin_id": "postgresql", "cron_expression": "", "enabled": true,
			"config": map[string]any{"host": "127.0.0.1", "port": 1, "user": "eval", "password": "eval", "ssl_mode": "disable"},
		}, &pipeline)
		if err != nil {
			return trigger, nil, nil, fmt.Errorf("making the pipeline: %w", err)
		}
		trigger.On = &tasks.EventTrigger{SourceKind: tasks.SourcePipelines, Events: []string{tasks.EventIngestionFinished}, Filter: tasks.Filters{Result: "failed", Pipelines: []string{name}}}
		send = func() error {
			return s.do(ctx, http.MethodPost, "/api/v1/ingestion/schedules/"+pipeline.ID+"/trigger", nil, nil)
		}
		return trigger, send, remove("/api/v1/ingestion/schedules/" + pipeline.ID), nil
	}
	var hook tasks.AlertSourceSecret
	if err := s.do(ctx, http.MethodPost, "/api/v1/task-alert-sources", tasks.AlertSourceInput{Name: name, Provider: tasks.ProviderGeneric}, &hook); err != nil {
		return trigger, nil, nil, fmt.Errorf("making the webhook: %w", err)
	}
	trigger.On = &tasks.EventTrigger{SourceKind: tasks.SourceAlert, Plugin: tasks.ProviderGeneric, Events: []string{tasks.EventWebhookReceived}, Sources: []string{name}}
	send = func() error {
		body, err := json.Marshal(e.Body)
		if err != nil {
			return err
		}
		u, err := url.Parse(hook.URL)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.URL+u.Path, bytes.NewReader(body))
		if err != nil {
			return err
		}
		at := strconv.FormatInt(time.Now().Unix(), 10)
		mac := hmac.New(sha256.New, []byte(hook.Secret))
		mac.Write([]byte(at + "."))
		mac.Write(body)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(tasks.HeaderWebhookTimestamp, at)
		req.Header.Set(tasks.HeaderWebhookSignature, "sha256="+hex.EncodeToString(mac.Sum(nil)))
		req.Header.Set(tasks.HeaderIdempotencyKey, uuid.NewString())
		return sent(req, nil)
	}
	return trigger, send, remove("/api/v1/task-alert-sources/" + hook.ID), nil
}
