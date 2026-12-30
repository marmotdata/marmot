package firstquestions

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

const (
	// maxSources is how many sources are looked through for the one with the most to ask.
	maxSources = 10
	// maxTables is how many tables of a source are read, the most queried first.
	maxTables = 1000
	// maxChecks bounds how many questions are put to the sensitivity check, which reads the catalog for each.
	maxChecks = 30
)

// Sources are the queryable sources and tables a person may use.
type Sources interface {
	ListSources(ctx context.Context, filter dataquery.SourceFilter) ([]*dataquery.Source, int, error)
	ListSourceTables(ctx context.Context, principal auth.Principal, sourceName, search string, limit int) ([]dataquery.SourceTable, error)
}

// Assets reads what the catalog says of many tables at once.
type Assets interface {
	GetByMRNs(ctx context.Context, mrns []string) (map[string]*asset.Asset, error)
}

// Service makes questions for a person from the tables they may query.
type Service struct {
	sources Sources
	assets  Assets
	check   sensitivity.Classifier
	told    Told
}

// Told gives assets as people are told of them.
type Told interface {
	Told(ctx context.Context, list ...*asset.Asset) ([]*asset.Asset, error)
}

func NewService(sources Sources, assets Assets, check sensitivity.Classifier) *Service {
	return &Service{sources: sources, assets: assets, check: check}
}

// WithTold leaves out what people turned off of what tests showed.
func (s *Service) WithTold(told Told) *Service {
	s.told = told
	return s
}

// For gives up to three questions about one source. Without a source's name it is the one with the most to ask, and the first of those.
func (s *Service) For(ctx context.Context, principal auth.Principal, source string) ([]Question, error) {
	sources, _, err := s.sources.ListSources(ctx, dataquery.SourceFilter{Search: source, Limit: 200, Principal: principal})
	if err != nil {
		return nil, fmt.Errorf("listing sources: %w", err)
	}
	var best []Question
	looked := 0
	for _, src := range sources {
		if source != "" && src.Name != source {
			continue
		}
		if looked++; looked > maxSources {
			break
		}
		questions, err := s.of(ctx, principal, src)
		if err != nil {
			return nil, err
		}
		if len(questions) > len(best) {
			best = questions
		}
		if len(best) == maxQuestions {
			break
		}
	}
	return best, nil
}

func (s *Service) of(ctx context.Context, principal auth.Principal, source *dataquery.Source) ([]Question, error) {
	listed, err := s.sources.ListSourceTables(ctx, principal, source.Name, "", maxTables)
	if err != nil {
		return nil, fmt.Errorf("listing the tables of a source: %w", err)
	}
	// A question about a table that people replaced teaches the wrong one
	here := map[string]bool{}
	for _, t := range listed {
		here[t.AssetID] = true
	}
	listed = slices.DeleteFunc(listed, func(t dataquery.SourceTable) bool {
		return t.Replaced != nil && slices.ContainsFunc(t.Replaced.Newer, func(id string) bool { return here[id] })
	})
	mrns := make([]string, len(listed))
	for i, t := range listed {
		mrns[i] = t.MRN
	}
	assets, err := s.assets.GetByMRNs(ctx, mrns)
	if err != nil {
		return nil, fmt.Errorf("reading tables: %w", err)
	}
	if s.told != nil {
		called := slices.Collect(maps.Keys(assets))
		list := make([]*asset.Asset, len(called))
		for i, name := range called {
			list[i] = assets[name]
		}
		told, err := s.told.Told(ctx, list...)
		if err != nil {
			return nil, err
		}
		assets = map[string]*asset.Asset{}
		for i, name := range called {
			assets[name] = told[i]
		}
	}
	var tables []*table
	for _, l := range listed {
		a, from := assets[l.MRN], tableIn(l.SampleStatement)
		if a == nil || from == "" {
			continue
		}
		t := &table{mrn: l.MRN, schema: l.Schema, name: tableName(l, a), from: from, rows: l.RowCount, queries: l.Queries}
		t.keys, _ = asset.ForeignKeys(a.Metadata)
		named := bigQueryTypes(a.Schema)
		for _, c := range sensitivity.SchemaColumns(a.Schema) {
			t.columns = append(t.columns, column{name: c.Name, kind: cmp.Or(named[c.Name], c.Type)})
		}
		tables = append(tables, t)
	}
	checks := 0
	byCategory, byMonth := candidates(tables, slices.Contains(columnar, source.PluginID))
	out := choose(byCategory, byMonth, func(q Question) bool {
		if checks++; checks > maxChecks {
			return false
		}
		held := s.check.Classify(ctx, sensitivity.Origin{Kind: sensitivity.Rows, MRNs: q.Tables, Source: source.Name, Statement: q.statement, Columns: q.columns})
		return held.Class == sensitivity.Clean
	})
	for i := range out {
		out[i].Source, out[i].PluginID = source.Name, source.PluginID
	}
	return out, nil
}

// tableName is the table's name without its database and schema, which some plugins put into an asset's name.
func tableName(l dataquery.SourceTable, a *asset.Asset) string {
	for _, key := range []string{"table_name", "table_id"} {
		if name, _ := a.Metadata[key].(string); name != "" {
			return name
		}
	}
	return l.Name
}

// bigQueryTypes are what BigQuery calls its columns' types, since its schema otherwise has only JSON's string for a date.
func bigQueryTypes(schema map[string]string) map[string]string {
	out := map[string]string{}
	for _, raw := range schema {
		var doc struct {
			Properties map[string]struct {
				Type string `json:"bigQueryType"`
			} `json:"properties"`
		}
		if json.Unmarshal([]byte(raw), &doc) == nil {
			for name, p := range doc.Properties {
				out[name] = p.Type
			}
		}
	}
	return out
}
