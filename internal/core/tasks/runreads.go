package tasks

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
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
}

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
	g.readsMu.Lock()
	reads := append([]runRead(nil), g.reads...)
	g.readsMu.Unlock()
	cache := map[string]*tableRead{}
	for _, r := range reads {
		if r.Failure {
			if g.byEvent {
				return reasonFailureRead, nil
			}
			continue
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
	return "", nil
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
