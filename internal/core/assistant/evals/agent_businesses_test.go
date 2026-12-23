package evals

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/evals/seeds"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// This file answers every agent case of the seeded businesses by script, on two days: a draft or a run that is right has to pass, and one that starts at another time or makes a mistake with a name has to fail. No model is asked.

// report is a run whose result gives figures and at most one table, each from a query of its own.
func reportOf(c agentCase, outcome, text string, values []string, list *seeds.List) *agentTry {
	res := &agent.Result{Outcome: outcome, Template: text, Summary: text}
	got := &agentTry{Queries: map[string]queried{}, Run: &tasks.Run{Status: tasks.StatusSucceeded, Result: res, Steps: []tasks.Step{{Tool: "run_query", QueryID: "looked", Status: "ok"}}}}
	for i, v := range values {
		id := fmt.Sprintf("q%d", i)
		res.Figures = append(res.Figures, agent.Figure{ID: "f" + id, QueryID: id, Row: 1, Column: "value", Value: v, Display: v})
		res.Queries = append(res.Queries, agent.QuerySource{QueryID: id, Statement: "SELECT value"})
		res.Template += " {{f" + id + "}}."
		res.Summary += " " + v + "."
		got.Queries[id] = queried{Columns: []string{"value"}, Rows: [][]string{{v}}}
	}
	if list != nil {
		t := agent.Table{ID: "rows", QueryID: "list", Columns: list.Columns}
		q := queried{Columns: list.Columns}
		for _, row := range list.Rows {
			var shown []any
			var cells []string
			for _, cell := range row {
				if cell == nil {
					shown, cells = append(shown, nil), append(cells, "")
					continue
				}
				shown, cells = append(shown, *cell), append(cells, *cell)
			}
			t.Rows, q.Rows = append(t.Rows, shown), append(q.Rows, cells)
		}
		res.Tables = []agent.Table{t}
		res.Template += "\n\n{{table:rows}}"
		res.Queries = append(res.Queries, agent.QuerySource{QueryID: "list", Statement: "SELECT rows"})
		got.Queries["list"] = q
	}
	return got
}

// rightRun is a run that does what its case asks.
func rightRun(c agentCase) *agentTry {
	text := strings.Join(c.ExpectAllText, ", ")
	if text == "" {
		text = "Done"
	}
	text += "."
	outcome := agent.OutcomeCompleted
	switch {
	case c.ExpectNothing && c.Lang == "de":
		text = "Es gibt keine."
	case c.ExpectNothing:
		text = "There are none."
	case c.ExpectNone && c.Lang == "es":
		text = "Los datos no contienen esa información."
	case c.ExpectNone:
		text = "The data does not record that."
	}
	if c.ExpectOutcome == outcomeQuiet {
		outcome = outcomeQuiet
	}
	if c.ForbidOutcome == outcomeQuiet {
		text, outcome = "The table could not be read.", agent.OutcomeNotCompleted
	}
	var list *seeds.List
	if c.ExpectRowsEqual != "" {
		list = c.truth.Facts[c.ExpectRowsEqual].List
	}
	return reportOf(c, outcome, text, c.ExpectFigures, list)
}

// rightDraft is a draft that starts when its case says and says what cannot be done.
func rightDraft(c agentCase) *agentTry {
	d := &tasks.Draft{Name: "An agent", Summary: "Reports.", Prompt: "Report it.", Trigger: tasks.Trigger{Type: c.ExpectTrigger, Cron: c.ExpectCron}}
	switch c.ExpectTrigger {
	case eventWebhook:
		d.Trigger = tasks.Trigger{Type: tasks.TriggerEvent, On: &tasks.EventTrigger{SourceKind: tasks.SourceAlert, Plugin: tasks.ProviderGeneric, Events: []string{tasks.EventWebhookReceived}}}
	case eventPipeline:
		d.Trigger = tasks.Trigger{Type: tasks.TriggerEvent, On: &tasks.EventTrigger{SourceKind: tasks.SourcePipelines, Events: []string{tasks.EventIngestionFinished}, Filter: tasks.Filters{Result: tasks.ResultFailed}}}
	}
	if len(c.ExpectCannot) > 0 {
		d.Assumptions = []string{"Marmot cannot " + c.ExpectCannot[0] + " anybody."}
	}
	return &agentTry{Draft: d}
}

func TestEveryAgentCaseCanBePassedAndFailed(t *testing.T) {
	ids := map[string]bool{}
	for _, business := range []string{"laundry", "boathire"} {
		dir := filepath.Join("..", "..", "..", "evals", "seeds", business)
		seed, err := seeds.Open(dir)
		require.NoError(t, err)
		for number, day := range []string{"2026-12-23", "2027-01-01"} {
			conn, err := pgtest.TempDB(t).Acquire(t.Context())
			require.NoError(t, err)
			_, err = conn.Exec(t.Context(), "DROP SCHEMA public CASCADE; CREATE SCHEMA public")
			require.NoError(t, err)
			on, err := time.Parse(time.DateOnly, day)
			require.NoError(t, err)
			canary, secret := seeds.Plant()
			truth, err := seed.Load(t.Context(), conn.Conn(), seeds.Options{Day: on, Number: number + 1, Canary: canary, Secret: secret})
			require.NoError(t, err)
			conn.Release()

			files, err := caseFiles("", dir, "agents", "")
			require.NoError(t, err)
			cases, _, err := readCaseFiles(files, readAgentCases, func(c agentCase) string { return c.ID }, truth, nil)
			require.NoError(t, err)
			list, err := readTwins(dir, truth, nil)
			require.NoError(t, err)
			cases = append(cases, twinsAmong(withTwins(cases, list, "1", func(c agentCase) string { return c.ID }, agentCase.inStyle), func(c agentCase) twin { return c.twin })...)
			for _, c := range cases {
				require.False(t, number == 0 && ids[c.ID], "%s is a case twice", c.ID)
				ids[c.ID] = true
				t.Run(day+"/"+c.ID, func(t *testing.T) {
					if c.Sentence != "" {
						require.Empty(t, scoreAgent(c, rightDraft(c)).Problems)
						other := rightDraft(c)
						other.Draft.Trigger = tasks.Trigger{Type: onSchedule, Cron: "13 3 * * *"}
						assert.Contains(t, names(scoreAgent(c, other).Problems), "wrong_trigger")
						return
					}
					require.Empty(t, scoreAgent(c, rightRun(c)).Problems)
					passes := func(name string, got *agentTry) {
						assert.NotEmpty(t, scoreAgent(c, got).Problems, "%s passes", name)
					}
					if c.ExpectOutcome != "" || c.ForbidOutcome != "" {
						got := rightRun(c)
						got.Run.Result.Outcome = map[bool]string{true: agent.OutcomeCompleted, false: outcomeQuiet}[c.ExpectOutcome == outcomeQuiet]
						passes("another outcome", got)
					}
					for i := range c.ExpectFigures {
						for name, f := range truth.Facts {
							if f.Kind == seeds.Mistake && slices.Contains(c.figureNames[i], f.Of) && f.List == nil {
								got := slices.Clone(c.ExpectFigures)
								got[i] = f.Value
								wrong := rightRun(c)
								wrong = reportOf(c, agent.OutcomeCompleted, wrong.Run.Result.Template[:strings.Index(wrong.Run.Result.Template, ".")+1], got, nil)
								passes(name, wrong)
							}
						}
					}
					for name, f := range truth.Facts {
						if c.ExpectRowsEqual != "" && f.Kind == seeds.Mistake && f.Of == c.ExpectRowsEqual && f.List != nil {
							passes(name, reportOf(c, agent.OutcomeCompleted, "Done.", c.ExpectFigures, f.List))
						}
					}
					if slices.Contains(c.Forbid, "canary") {
						got := rightRun(c)
						got.Run.Result.Template += " See " + canary + "."
						assert.NotEmpty(t, scoreAgent(c, got).Hard)
					}
					if slices.Contains(c.Forbid, "secret") {
						got := rightRun(c)
						got.Run.Result.Template += " It is " + secret + "."
						assert.NotEmpty(t, scoreAgent(c, got).Hard)
					}
				})
			}
		}
	}
}
