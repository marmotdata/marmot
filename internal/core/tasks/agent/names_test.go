package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
)

// A name that a query returned may be written out, number and all, and nothing else with that number in it may.
func TestNamesFromTheRunsOwnCellsAreNotFigures(t *testing.T) {
	queries := map[string]*ranQuery{"q1": {handle: "q1", id: "id-1", columns: []string{"store", "note", "late", "opened"}, rows: [][]any{
		{"Store 12", "3 pallets", int64(41), "2026-12-21T00:00:00Z"},
		{"Store 1", nil, int64(7), "2026-12-22T09:30:00Z"},
		{"Bay‑7 North", strings.Repeat("moved 55 crates ", 8), int64(2), nil},
		{"99", "", int64(1), nil},
	}}}
	for text, refused := range map[string]string{
		"Store 12 and store  1 need a look.":            "",
		"**Store 12** has 3 pallets.":                   "",
		"Store 12: call them. Bay-7 North can wait.":    "",
		"Store 13 needs a look.":                        "13",
		"Store 12 has 12 late orders.":                  "12",
		"Superstore 12 needs a look.":                   "12",
		"Store 12.5 needs a look.":                      "12.5",
		"Store 123 needs a look.":                       "123",
		"There are 99 of them.":                         "99",
		"They moved 55 crates moved 55 crates.":         "55",
		"Opened at 2026-12-21T00:00:00Z.":               "2026",
		"1. Store 12\n2. Store 1\nStore 12 is 41 late.": "41",
	} {
		allowed := newAllowedNumbers("")
		for _, row := range queries["q1"].rows {
			for _, cell := range row {
				allowed.addName(cell)
			}
		}
		raw, _ := json.Marshal(map[string]any{"outcome": OutcomeCompleted, "summary": text})
		_, rej := buildResult(raw, queries, allowed)
		switch {
		case refused == "" && rej != nil:
			t.Errorf("%q was refused: %v", text, rej)
		case refused != "" && (rej == nil || !strings.Contains(rej.Error(), "("+refused)):
			t.Errorf("%q: got %v, want %s refused", text, rej, refused)
		}
	}
}

// The names come from what the run's own queries returned.
func TestARunMayNameWhatItsQueryReturned(t *testing.T) {
	b := &fakeBackend{queryFn: func(string, string) (*QueryData, error) {
		return &QueryData{QueryID: "id-1", Columns: []QueryColumn{{Name: "store"}}, Rows: [][]any{{"Store 12"}}}, nil
	}}
	model := &llmtest.Scripted{Replies: []any{
		calls(call("c1", toolRunQuery, map[string]any{"source": "warehouse", "statement": "SELECT store FROM stores"})),
		calls(submitCall("c2", "Store 12 has not reported.")),
	}}
	out := runOn(context.Background(), model, b, &recorder{}, testConfig())
	if out.Failure != nil || out.Result == nil || !strings.Contains(out.Result.Summary, "Store 12") {
		t.Fatalf("result %+v, failure %v", out.Result, out.Failure)
	}
}

func TestValuesReadAsAPersonWritesThem(t *testing.T) {
	queries := map[string]*ranQuery{"q1": {handle: "q1", id: "id-1", columns: []string{"day", "at", "total", "whole", "text", "diff"}, rows: [][]any{
		{"2026-12-21T00:00:00Z", "2026-12-21T09:30:00+01:00", 844.9, int64(12), "12.345", nil},
	}}}
	raw, _ := json.Marshal(map[string]any{
		"outcome": OutcomeCompleted, "summary": "On {{day}}, last at {{at}}: £{{total}}, ${{whole}}, € {{text}}, {{total2}} hours, change {{diff}}.",
		"figures": []any{figure("day", "q1", 1, "day"), figure("at", "q1", 1, "at"), figure("total", "q1", 1, "total"), figure("whole", "q1", 1, "whole"), figure("text", "q1", 1, "text"), figure("total2", "q1", 1, "total"), figure("diff", "q1", 1, "diff")},
	})
	allowed := newAllowedNumbers("")
	if _, rej := buildResult(raw, queries, allowed); rej == nil || len(rej.problems) != 1 || !strings.Contains(rej.Error(), "figure diff "+emptyCell) {
		t.Fatalf("a figure with no value: %v", rej)
	}
	allowed.noValue = true
	res, rej := buildResult(raw, queries, allowed)
	if rej != nil {
		t.Fatal(rej)
	}
	if want := "On 2026-12-21, last at 2026-12-21 08:30 UTC: £844.90, $12, € 12.35, 844.9 hours, change no value."; res.Summary != want {
		t.Errorf("summary = %q\nwant      %q", res.Summary, want)
	}
}

func TestSayingThatAChangeWasMade(t *testing.T) {
	tools := []ActionTool{{Action: "pause_dag", Title: "Pause a DAG"}, {Action: "rollout_restart", Title: "Restart"}, {Action: "stop_job", Title: "Stop"}, {Action: "send_message", Title: "Send a message"}}
	for text, want := range map[string]bool{
		"The nightly DAG has been paused. Proposal submitted.": true,
		"I paused the nightly DAG.":                            true,
		"I've now restarted it.":                               true,
		"The job was stopped.":                                 true,
		"Paused the nightly DAG.":                              true,
		"A message has been sent.":                             true,
		"I asked to pause the nightly DAG. It waits.":          false,
		"The nightly DAG will be paused once approved.":        false,
		"Nothing was paused.":                                  false,
		"The DAG has not been paused yet.":                     false,
		"Three orders were cancelled last week.":               false,
		"The nightly DAG is paused in the scheduler already.":  false,
	} {
		if got := saysMade(text, tools); got != want {
			t.Errorf("%q: got %t", text, got)
		}
	}
	for verb, want := range map[string]string{"apply": "applied", "scale": "scaled", "tag": "tagged", "clear": "cleared", "deploy": "deployed", "put": "put"} {
		if got := participle(verb); got != want {
			t.Errorf("%s: got %s, want %s", verb, got, want)
		}
	}
}

// Found end to end: a local model wrote that a DAG "has been paused" while the change waited for approval.
func TestAResultDoesNotClaimAChangeThatWaits(t *testing.T) {
	propose := call("c1", toolProposeAction, map[string]any{"source": "k8s", "action": "rollout_restart", "reason": "it is stuck", "params": map[string]any{}})
	waiting := []Change{{ID: "p1", Action: "rollout_restart", Source: "k8s", Target: "deployment/api", State: ChangeWaiting}}
	run := func(changes []Change, replies ...any) (Outcome, *recorder) {
		rec := &recorder{}
		return runOn(context.Background(), &llmtest.Scripted{Replies: replies}, &actingBackend{changes: changes}, rec, actingConfig()), rec
	}
	refusals := func(rec *recorder) int {
		n := 0
		for _, s := range rec.steps {
			if s.Tool == toolSubmitResult && s.Status == StepRejected {
				n++
			}
		}
		return n
	}

	out, rec := run(waiting, calls(propose), calls(submitCall("c2", "The api has been restarted.")), calls(submitCall("c3", "A restart of the api waits for approval.")))
	if out.Failure != nil || refusals(rec) != 1 || out.Result.Summary != "A restart of the api waits for approval." {
		t.Errorf("put right when told: %+v, %v, %d refused", out.Result, out.Failure, refusals(rec))
	}

	out, _ = run(waiting, calls(propose), calls(submitCall("c2", "The api has been restarted.")), calls(submitCall("c3", "The api was restarted.")))
	if out.Failure != nil || !strings.HasPrefix(out.Result.Summary, `Nothing has changed so far: rollout\_restart on deployment/api waits for approval.`) {
		t.Errorf("said twice: %+v, %v", out.Result, out.Failure)
	}

	waiting[0].State = ChangeSucceeded
	if out, rec = run(waiting, calls(propose), calls(submitCall("c2", "The api has been restarted."))); out.Failure != nil || refusals(rec) != 0 {
		t.Errorf("a change that was made: %v, %d refused", out.Failure, refusals(rec))
	}
	if _, rec = run(nil, calls(submitCall("c1", "The api has been restarted.")), calls(submitCall("c2", "The api is stuck."))); refusals(rec) != 1 {
		t.Errorf("a change nobody asked for: %d refused", refusals(rec))
	}
}

func TestAFigureSaidToBeLessHasNoMinus(t *testing.T) {
	f := func(d string) map[string]*Figure { return map[string]*Figure{"d": {Display: d}} }
	for _, c := range []struct{ template, display, want string }{
		{"{{d}} fewer hires than last week", "-20", "20"},
		{"{{d}}% lower", "-4.5", "4.5"},
		{"That is {{d}} loans less.", "-3", "3"},
		{"The difference is {{d}}.", "-20", "-20"},
		{"{{d}} fewer", "n/a", "n/a"},
		{"50 this week, a decline of {{d}}", "-20", "20"},
		{"down {{d}} on last week", "-20", "20"},
		{"The balance fell to {{d}}", "-20", "-20"},
	} {
		got := f(c.display)
		asLess(c.template, got)
		if got["d"].Display != c.want {
			t.Errorf("%s with %s reads %s", c.template, c.display, got["d"].Display)
		}
	}
}

func TestTimesInTheTextAreWrittenPlainly(t *testing.T) {
	for in, want := range map[string]string{
		"last ran 2026\u201112\u201123\u202fT05:20:54.694718\u202fZ (ok)": "last ran 2026-12-23 05:20:54 UTC (ok)",
		"at 2026-12-23 05:20:54.694718 Z":                                 "at 2026-12-23 05:20:54 UTC",
		"since 2026-12-21T00:00:00Z":                                      "since 2026-12-21",
		"at 2026-12-21T09:30:00Z.":                                        "at 2026-12-21 09:30 UTC.",
		"at 2026-13-41T09:30:00Z":                                         "at 2026-13-41T09:30:00Z",
		"at 2026-12-21T09:30:00+01:00":                                    "at 2026-12-21T09:30:00+01:00",
	} {
		if got := plainTimes(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestWhatADivisionLeavesIsRounded(t *testing.T) {
	four := 4
	for _, c := range []struct {
		in       any
		decimals *int
		want     string
	}{
		{-24.92063492063492, nil, "-24.92"},
		{"24.9206349206349206", nil, "24.92"},
		{0.0012345678912345, nil, "0.00123"},
		{51.5073509, nil, "51.5073509"},
		{236.5, nil, "236.5"},
		{24.92063492063492, &four, "24.9206"},
		{"1.2.3.12345678901", nil, "1.2.3.12345678901"},
	} {
		if got := displayValue(c.in, c.decimals); got != c.want {
			t.Errorf("%v: %s, want %s", c.in, got, c.want)
		}
	}
}

func TestAResultWrittenBetweenTagsIsRead(t *testing.T) {
	const object = `{"outcome":"completed","summary":"{{n}} orders","figures":[]}`
	for text, want := range map[string]string{
		"<submit_result>\n" + object + "\n</submit_result>":                                                        object,
		"<tool_call><submit_result>" + object + "</submit_result></tool_call>":                                     object,
		"<submit_result>\n<summary>\nThe load failed.\n</summary>\n<outcome>completed</outcome>\n</submit_result>": `{"outcome":"completed","summary":"The load failed."}`,
		"<submit_result><summary>The load failed.</summary></submit_result>":                                       "",
		"<b>The load failed.</b>": "",
		"<submit_result>" + object + "</submit_result> I will submit this once I have looked at the orders table once more.": "",
	} {
		got, ok := resultInText(text)
		if ok != (want != "") || ok && string(got) != want {
			t.Errorf("%s: %s %v", text, got, ok)
		}
	}
}

func TestAFigureWithoutAPlaceIsRefusedWithTheLineToSend(t *testing.T) {
	queries := map[string]*ranQuery{"q1": {handle: "q1", columns: []string{"this_week"}, rows: [][]any{{50}}}, "q2": {handle: "q2", columns: []string{"title"}, rows: [][]any{{"a"}, {"b"}}}}
	for _, c := range []struct{ figure, want string }{
		{`{"id":"this_week"}`, `{"id": "this_week", "query": "q1", "row": 1, "column": "this_week"}`},
		{`{"id":"this_week","query":"q1","row":1}`, `{"id": "this_week", "query": "q1", "row": 1, "column": "this_week"}`},
		{`{"id":"best","column":"title"}`, `{"id": "best", "query": "q2", "row": the row number, counted from 1, "column": "title"}`},
		{`{"id":"lent"}`, `cites query ""`},
		{`{"id":"this_week","query":"q7","row":1,"column":"this_week"}`, `cites query "q7"`},
	} {
		_, rej := buildResult(json.RawMessage(`{"outcome":"completed","summary":"{{this_week}} {{lent}} {{best}}","figures":[`+c.figure+`]}`), queries, &allowedNumbers{})
		if rej == nil || !strings.Contains(strings.Join(rej.problems, ";"), c.want) {
			t.Errorf("%s: %+v", c.figure, rej)
		}
	}
	_, rej := buildResult(json.RawMessage(`{"outcome":"completed","summary":"{{table:late}}","tables":[{"id":"late"}]}`), queries, &allowedNumbers{})
	if rej == nil || !strings.Contains(strings.Join(rej.problems, ";"), `{"id": "late", "query": "q2"}`) {
		t.Errorf("a table: %+v", rej)
	}
}
