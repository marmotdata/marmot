package tasks

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// What a run read, kept so a write its binding lets run without approval runs that way only when everything the run read is shown clean. The model may carry anything it read into a write, so every read in the run counts, not only the ones a proposal cites.

// runRead is one read a run made that returned data.
type runRead struct {
	// From is set for what the catalog can judge: the rows of a query, by where the query log says they came from, and a knowledge entry.
	From *sensitivity.Origin
	// Tool is set for a bound read through a runner: its output has no asset behind it, so it can never be shown clean.
	Tool *toolRead
	// Failures are the pipelines of which the run read why they failed. That is written outside Marmot. For a change it counts only in a run an event started.
	Failures []string
	// Last is set when the run was shown its agent's last result, which was written from sensitive data.
	Last bool
}

// reasonLastRead is why a run that read nothing sensitive itself still counts as one that did.
const reasonLastRead = "Was shown its last result, which was written from sensitive data"

type toolRead struct {
	Source, Action, Title string
}

// recordRead notes a read the run made.
func (g *governed) recordRead(r runRead) {
	g.readsMu.Lock()
	defer g.readsMu.Unlock()
	g.reads = append(g.reads, r)
}

// sensitiveReason says in one line why the run's reads keep a write from running without approval, or "" when every read is shown clean. Anything that cannot be traced to the catalogue counts as sensitive. For a delivery, what bound reads returned (metrics, logs, alerts, workload status) does not count: only the catalogue's data does. Why a pipeline failed counts for both in a run an event started, since whoever can cause the failure writes what the run then reads, and in no other: an agent that checks the pipelines each morning may report them.
func (g *governed) sensitiveReason(ctx context.Context, delivery bool) string {
	if g.byEvent && slices.ContainsFunc(g.readSoFar(), func(r runRead) bool { return len(r.Failures) > 0 }) {
		return reasonFailureRead
	}
	return g.sensitiveData(ctx, delivery)
}

func (g *governed) readSoFar() []runRead {
	g.readsMu.Lock()
	defer g.readsMu.Unlock()
	return slices.Clone(g.reads)
}

// sensitiveData is sensitiveReason for the data alone: why a pipeline failed is nobody's data. It is reasonLastRead only when nothing else is.
func (g *governed) sensitiveData(ctx context.Context, delivery bool) string {
	last := ""
	for _, r := range g.readSoFar() {
		switch {
		case r.Last:
			last = reasonLastRead
		case r.Tool != nil && !delivery:
			return fmt.Sprintf("Used what %s on %s returned", cmp.Or(r.Tool.Title, r.Tool.Action), r.Tool.Source)
		case r.From != nil:
			if held := g.svc.sensitive.Classify(ctx, *r.From); held.Class != sensitivity.Clean {
				return held.Why
			}
		}
	}
	return last
}

// readMark is what a run of an agent that reports to a channel records of what it read, in a step of its own, so whoever posts its result knows whether the channel may have it.
type readMark struct {
	Sensitive bool `json:"read_sensitive"`
	// ByLast is set when only the last result it was shown makes it so.
	ByLast bool `json:"by_last_result,omitempty"`
	// LastRunID is the run whose result it was shown.
	LastRunID string `json:"last_run_id,omitempty"`
	// Received is set when the run was told text written outside Marmot, by what started it or as the reason a pipeline failed, and PostsTo is the channel that may have it all the same: see posts.go.
	Received bool   `json:"received,omitempty"`
	PostsTo  string `json:"posts_to,omitempty"`
}

// markRead is the step that records what the run read, last being the result it was shown. What cannot be told counts as sensitive.
func (g *governed) markRead(ctx context.Context, t *Task, told *triggerDetail, last *agent.LastResult, lastRead *readMark) agent.Step {
	why := g.sensitiveData(ctx, true)
	m := readMark{Sensitive: why != "", ByLast: why == reasonLastRead}
	if last != nil {
		m.LastRunID = last.RunID
	}
	step := agent.Step{Kind: agent.StepNote, Status: agent.StepOK, Summary: "Read nothing marked sensitive"}
	if from := g.received(t, told, lastRead); from.any {
		m.Received = true
		if from.chosen && t.ReportsTo != nil {
			m.PostsTo = t.ReportsTo.ID
		}
		if step.Summary = "Was told text from outside Marmot, which its agent was saved to post"; m.PostsTo == "" {
			step.Summary = "Was told text from outside Marmot. A channel gets a link to the result, not the result, until its agent is saved to post that"
		}
	}
	if m.Sensitive {
		step.Summary = why + ". A channel gets a link to the result, not the result"
	}
	step.Input, _ = json.Marshal(m) //nolint:errchkjson // two booleans and a string
	return step
}

// readMark is what a run recorded of what it read, or nil.
func (s *store) readMark(ctx context.Context, runID string) (*readMark, error) {
	var m readMark
	err := s.db.QueryRow(ctx, `SELECT input FROM task_run_steps WHERE run_id = $1 AND kind = $2 AND input ? 'read_sensitive' ORDER BY seq DESC LIMIT 1`, runID, string(agent.StepNote)).Scan(&m)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading what a run read: %w", err)
	}
	return &m, nil
}

// queryReadOf is a query's read, from its result.
func queryReadOf(source, statement string, res *dataquery.QueryResult) runRead {
	from := &sensitivity.Origin{Kind: sensitivity.Rows, Source: source, Statement: statement, MRNs: res.ReferencedMRNs}
	for _, c := range res.Columns {
		from.Columns = append(from.Columns, c.Name)
	}
	return runRead{From: from}
}
