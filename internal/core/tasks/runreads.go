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
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// What a run read, kept so a write its binding lets run without approval runs that way only when everything the run read is shown clean. The model may carry anything it read into a write, so every read in the run counts, not only the ones a proposal cites.

// runRead is one read a run made that returned data.
type runRead struct {
	// From is set for what the catalog can judge: the rows of a query, by where the query log says they came from, and a knowledge entry.
	From *sensitivity.Origin
	// Summary is set when From is knowledge entries of which the run saw the summary alone. It counts for a change and not for a delivery.
	Summary bool
	// Tool is set for a bound read through a runner: its output has no asset behind it, so it can never be shown clean.
	Tool *toolRead
	// Failures are the pipelines of which the run read why they failed. That is written outside Marmot. For a change it counts only in a run an event started.
	Failures []string
	// Last is set when the run was shown its agent's last result, which was written from sensitive data.
	Last bool
	// LastUsed is set when that result was written from something else that cannot be shown clean, such as what a tool returned. It counts for a change and not for a delivery.
	LastUsed bool
}

// reasonLastRead is why a run that read nothing sensitive itself still counts as one that did.
const reasonLastRead = "Was shown its last result, which was written from sensitive data"

// reasonLastUsed is the same for a last result written from what a tool returned or other text from outside the catalogue.
const reasonLastUsed = "Was shown its last result, which was written from something Marmot cannot trace to its catalog"

type toolRead struct {
	Source, Action, Title string
}

// recordRead notes a read the run made.
func (g *governed) recordRead(r runRead) {
	g.readsMu.Lock()
	defer g.readsMu.Unlock()
	g.reads = append(g.reads, r)
}

// recordSummaries notes that the run saw what these assets say of themselves. Only a knowledge entry's summary is part of what the entry holds, so only those count.
func (g *governed) recordSummaries(assets ...agent.AssetSummary) {
	var entries []string
	for _, a := range assets {
		if _, isEntry := knowledge.KindOfType(a.Type); isEntry {
			entries = append(entries, a.MRN)
		}
	}
	g.recordEntrySummaries(entries)
}

func (g *governed) recordEntrySummaries(mrns []string) {
	if len(mrns) > 0 {
		g.recordRead(runRead{Summary: true, From: &sensitivity.Origin{Kind: sensitivity.Knowledge, MRNs: mrns}})
	}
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

// sensitiveData is sensitiveReason for the data alone: why a pipeline failed is nobody's data. It is about the last result only when nothing else is.
func (g *governed) sensitiveData(ctx context.Context, delivery bool) string {
	last := ""
	for _, r := range g.readSoFar() {
		switch {
		case r.Last:
			last = reasonLastRead
		case r.LastUsed && !delivery:
			last = cmp.Or(last, reasonLastUsed)
		case r.Tool != nil && !delivery:
			return fmt.Sprintf("Used what %s on %s returned", cmp.Or(r.Tool.Title, r.Tool.Action), r.Tool.Source)
		case r.Summary && delivery:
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
	// Used is set when the run read something else that cannot be shown clean, and UsedByLast when only the last result it was shown was written from such a thing or from text from outside. No channel is kept from the result for that, but the next run's changes wait.
	Used       bool `json:"used_untraced,omitempty"`
	UsedByLast bool `json:"used_by_last_result,omitempty"`
	// LastRunID is the run whose result it was shown.
	LastRunID string `json:"last_run_id,omitempty"`
	// Received is set when the run was told text written outside Marmot, by what started it or as the reason a pipeline failed, and PostsTo is the channel that may have it all the same: see posts.go.
	Received bool   `json:"received,omitempty"`
	PostsTo  string `json:"posts_to,omitempty"`
	// Failed is set when the run read why a pipeline failed, itself or in the last result it was shown. It counts once an event starts a run that is shown the result.
	Failed bool `json:"read_failure,omitempty"`
	// OutsideByLast is set when text from outside counted for the run and only the last result it was shown held any.
	OutsideByLast bool `json:"outside_by_last_result,omitempty"`
}

// outside reports whether the result of the run m is of may hold text from outside Marmot, for a run that is shown it and that an event started or not.
func (m *readMark) outside(byEvent bool) bool {
	return m != nil && (m.Received || (m.Failed && byEvent))
}

// untraced reports whether a run that is shown that result has to ask before it changes anything, whatever else it reads.
func (m *readMark) untraced(byEvent bool) bool {
	return m != nil && (m.Used || m.UsedByLast || m.outside(byEvent))
}

// markRead is the step that records what the run read, last being the result it was shown and used what the run says of its reads. What cannot be told counts as sensitive.
func (g *governed) markRead(ctx context.Context, t *Task, told *triggerDetail, last *agent.LastResult, lastRead *readMark, used string) agent.Step {
	why := g.sensitiveData(ctx, true)
	m := readMark{Sensitive: why != "", ByLast: why == reasonLastRead, Used: used != ""}
	switch g.sensitiveData(ctx, false) {
	case "", reasonLastRead, reasonLastUsed:
	default:
		m.Used = true
	}
	m.UsedByLast = !m.Used && last != nil && lastRead.untraced(g.byEvent)
	failed := slices.ContainsFunc(g.readSoFar(), func(r runRead) bool { return len(r.Failures) > 0 })
	m.Failed = failed || (lastRead != nil && lastRead.Failed)
	m.OutsideByLast = lastRead.outside(g.byEvent) && !told.outside() && (!g.byEvent || !failed)
	if last != nil {
		m.LastRunID = last.RunID
	}
	step := agent.Step{Kind: agent.StepNote, Status: agent.StepOK, Summary: "Read nothing marked sensitive"}
	if from := g.received(t, told, lastRead); from.any {
		m.Received = true
		if from.chosen {
			m.PostsTo = t.postsTo
		}
		if step.Summary = "Was told text from outside Marmot, which its agent was saved to post"; m.PostsTo == "" {
			step.Summary = "Was told text from outside Marmot. A channel gets a link to the result, not the result, until its agent is saved to post that"
		}
	}
	if m.Sensitive {
		step.Summary = why + ". A channel gets a link to the result, not the result"
	}
	step.Input, _ = json.Marshal(m) //nolint:errchkjson // booleans and strings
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
