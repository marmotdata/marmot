package tasks

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// What a run read, kept so a write its binding lets run without approval runs that way only when everything the run read is shown clean. The model may carry anything it read into a write, so every read in the run counts, not only the ones a proposal cites.

// runRead is one read a run made that returned data.
type runRead struct {
	// Query is set for a data query: the source, the statement, the MRNs the query log says it touched and the result's column names.
	Query *queryRead
	// Tool is set for a bound read through a runner: its output has no asset behind it, so it can never be shown clean.
	Tool *toolRead
	// Failure is set when the run read why a pipeline failed. That is written outside Marmot, and it counts only in a run an event started.
	Failure bool
	// Last is set when the run was shown its agent's last result, which was written from sensitive data.
	Last bool
}

// reasonLastRead is why a run that read nothing sensitive itself still counts as one that did.
const reasonLastRead = "Was shown its last result, which was written from sensitive data"

type queryRead struct {
	Source    string
	Statement string
	MRNs      []string
	Columns   []string
}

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
func (g *governed) sensitiveReason(ctx context.Context, delivery bool) (string, error) {
	if g.byEvent && slices.ContainsFunc(g.readSoFar(), func(r runRead) bool { return r.Failure }) {
		return reasonFailureRead, nil
	}
	return g.sensitiveData(ctx, delivery)
}

func (g *governed) readSoFar() []runRead {
	g.readsMu.Lock()
	defer g.readsMu.Unlock()
	return slices.Clone(g.reads)
}

// sensitiveData is sensitiveReason for the data alone: why a pipeline failed is nobody's data. It is reasonLastRead only when nothing else is.
func (g *governed) sensitiveData(ctx context.Context, delivery bool) (string, error) {
	last := ""
	cache := map[string]*tableRead{}
	for _, r := range g.readSoFar() {
		if r.Last {
			last = reasonLastRead
		}
		if r.Tool != nil {
			if delivery {
				continue
			}
			return fmt.Sprintf("Used what %s on %s returned", cmp.Or(r.Tool.Title, r.Tool.Action), r.Tool.Source), nil
		}
		q := r.Query
		if q == nil {
			continue
		}
		if len(q.MRNs) == 0 {
			return "Ran a query on " + q.Source + " that could not be traced to catalogued tables", nil
		}
		for _, mrn := range q.MRNs {
			if strings.HasPrefix(mrn, "mrn://source/") {
				return "Ran a query on " + q.Source + " that could not be traced to catalogued tables", nil
			}
			t, ok := cache[mrn]
			if !ok {
				var err error
				if t, err = g.svc.tableRead(ctx, mrn); err != nil {
					return "", err
				}
				cache[mrn] = t
			}
			if t == nil {
				return "Read " + mrn + ", which is not in the catalogue", nil
			}
			if why := sensitiveRead(*t, q.Statement, q.Columns); why != "" {
				return why, nil
			}
		}
	}
	return last, nil
}

// readMark is what a run of an agent that reports to a channel records of what it read, in a step of its own, so whoever posts its result knows whether the channel may have it.
type readMark struct {
	Sensitive bool `json:"read_sensitive"`
	// ByLast is set when only the last result it was shown makes it so.
	ByLast bool `json:"by_last_result,omitempty"`
	// LastRunID is the run whose result it was shown.
	LastRunID string `json:"last_run_id,omitempty"`
}

// markRead is the step that records what the run read, last being the result it was shown. What cannot be told counts as sensitive.
func (g *governed) markRead(ctx context.Context, last *agent.LastResult) agent.Step {
	why, err := g.sensitiveData(ctx, true)
	if err != nil {
		log.Warn().Err(err).Str("run_id", g.runID).Msg("Telling whether a run read sensitive data failed, so it counts as one that did")
		why = "Marmot could not tell whether what it read is sensitive"
	}
	m := readMark{Sensitive: why != "", ByLast: why == reasonLastRead}
	if last != nil {
		m.LastRunID = last.RunID
	}
	step := agent.Step{Kind: agent.StepNote, Status: agent.StepOK, Summary: "Read nothing marked sensitive"}
	if m.Sensitive {
		step.Summary = why + ". A channel gets a link to the result, not the result"
	}
	step.Input, _ = json.Marshal(m) //nolint:errchkjson // two booleans and a string
	return step
}

// ReadSensitive reports whether a run read data marked sensitive, itself or through the last result it was shown. A run that did not record it counts as one that did.
func (s *Service) ReadSensitive(ctx context.Context, runID string) (bool, error) {
	m, err := s.store.readMark(ctx, runID)
	return m == nil || m.Sensitive, err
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

// tableRead reads what the catalogue says of a table: its name, description, tags, glossary terms and columns. Nil when it is not catalogued.
func (s *Service) tableRead(ctx context.Context, mrn string) (*tableRead, error) {
	a, err := s.catalog.GetByMRN(ctx, mrn)
	if errors.Is(err, asset.ErrAssetNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", mrn, err)
	}
	t := &tableRead{Tags: a.Tags, Columns: schemaColumns(a.Schema)}
	if a.Name != nil {
		t.Name = *a.Name
	}
	if t.Name == "" {
		t.Name = mrn
	}
	switch {
	case a.UserDescription != nil && *a.UserDescription != "":
		t.Description = *a.UserDescription
		if a.Description != nil {
			t.Description += " " + *a.Description
		}
	case a.Description != nil:
		t.Description = *a.Description
	}
	if a.ID != "" {
		if t.Terms, err = s.store.assetTerms(ctx, a.ID); err != nil {
			return nil, err
		}
	}
	return t, nil
}

// assetTerms lists the names of the glossary terms an asset is linked to.
func (s *store) assetTerms(ctx context.Context, assetID string) ([]string, error) {
	rows, err := s.db.Query(ctx, `
		SELECT gt.name FROM asset_terms at JOIN glossary_terms gt ON gt.id = at.glossary_term_id
		WHERE at.asset_id::text = $1 AND gt.deleted_at IS NULL ORDER BY gt.name`, assetID)
	if err != nil {
		return nil, fmt.Errorf("reading glossary terms: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// queryReadOf is a query's read, from its result.
func queryReadOf(source, statement string, res *dataquery.QueryResult) runRead {
	q := &queryRead{Source: source, Statement: statement, MRNs: res.ReferencedMRNs}
	for _, c := range res.Columns {
		q.Columns = append(q.Columns, c.Name)
	}
	return runRead{Query: q}
}
