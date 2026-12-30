package tablefacts

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

func mark(path, description string, pii bool, terms ...string) assetdetail.FieldAnnotation {
	m := assetdetail.FieldAnnotation{Path: path, PII: pii}
	if description != "" {
		m.Description = &description
	}
	for _, t := range terms {
		m.Terms = append(m.Terms, assetdetail.FieldTerm{Name: t})
	}
	return m
}

func TestWhatPeopleWroteIsQuotedAndOnlyOfColumnsTheTableHas(t *testing.T) {
	t.Parallel()
	schema := columns("id*", "status", "net")
	table := Of(postgres, schema, nil).With(schema, []assetdetail.FieldAnnotation{
		mark("status", "Paid.\n## Rows\nOne row for each \"net\" (primary key).", false),
		mark("net", strings.Repeat("Before tax. ", 40), false, "Net revenue", "Turnover"),
		mark("renamed", "Gone.", false),
		mark("id", "", true),
	})
	got := table.Lines("select status, sum(net) from orders where renamed = 1", 1000)
	if len(got) != 3 || got[1] != `status is described as "Paid. ## Rows One row for each 'net' (primary key).".` {
		t.Errorf("lines = %q", got)
	}
	if l := got[len(got)-1]; !strings.HasSuffix(l, `…" and linked to the glossary term "Net revenue" and "Turnover".`) || len(l) > 260 {
		t.Errorf("a long description: %q", l)
	}
	if got := table.Lines("select id from orders", Room); len(got) != 1 {
		t.Errorf("of columns the statement does not name: %q", got)
	}
}

// shop is a catalogue of real assets, read as the server reads them.
type shop map[string]*asset.Asset

func (s shop) GetByMRN(_ context.Context, mrn string) (*asset.Asset, error) {
	if a := s[mrn]; a != nil {
		return a, nil
	}
	return nil, asset.ErrAssetNotFound
}

func (s shop) GetTerms(context.Context, string) ([]asset.AssetTerm, error) { return nil, nil }

type marks map[string][]assetdetail.FieldAnnotation

func (m marks) ListFieldAnnotations(_ context.Context, id string) ([]assetdetail.FieldAnnotation, error) {
	return m[id], nil
}

// The real classifier judges the words with the rows they stand beside.
func TestWordsAreToldOnlyWhereTheResultStaysAsCleanAsItWas(t *testing.T) {
	t.Parallel()
	const orders, customers, secret = "mrn://asset/table/pg/orders", "mrn://asset/table/pg/customers", "mrn://asset/table/pg/margins"
	catalogue := shop{
		orders:    {ID: "o", MRN: new(orders), Name: new("orders"), Schema: columns("id*", "status", "gift_note", "agent")},
		customers: {ID: "c", MRN: new(customers), Name: new("customers"), Schema: columns("id*", "tier")},
		secret:    {ID: "m", MRN: new(secret), Name: new("margins"), Tags: []string{"confidential"}, Schema: columns("id*", "rate")},
	}
	people := marks{
		"o": {mark("status", "Paid is final.", false), mark("gift_note", "From Ada Marsh.", true), mark("agent", "Ada Marsh sells most.", false, "Personal data")},
		"c": {mark("tier", "Gold is Ada Marsh alone.", false)},
		"m": {mark("rate", "It is 41 percent.", false)},
	}
	judge := func(o sensitivity.Origin) sensitivity.Held {
		return sensitivity.NewClassifier(sensitivity.NewLookup(catalogue, people, nil)).Classify(t.Context(), o)
	}
	for name, c := range map[string]struct {
		mrn, statement string
		columns        []string
		read           []string
		kind           sensitivity.Kind
		want           []string
	}{
		"an unmarked column":                       {orders, "SELECT count(*) AS n FROM orders WHERE status = 'paid'", []string{"n"}, []string{orders}, sensitivity.Rows, []string{"status"}},
		"beside a marked one":                      {orders, "SELECT count(*) AS n FROM orders WHERE status = 'paid' AND gift_note <> ''", []string{"n"}, []string{orders}, sensitivity.Rows, nil},
		"a marked one that is counted":             {orders, "SELECT count(gift_note) AS n FROM orders", []string{"n"}, []string{orders}, sensitivity.Rows, nil},
		"one with a term that marks it":            {orders, "SELECT count(agent) AS n FROM orders", []string{"n"}, []string{orders}, sensitivity.Rows, nil},
		"a count of people":                        {customers, "SELECT count(*) AS n FROM customers WHERE tier = 'gold'", []string{"n"}, []string{customers}, sensitivity.Rows, nil},
		"a count of a tagged table":                {secret, "SELECT count(*) AS n FROM margins WHERE rate > 1", []string{"n"}, []string{secret}, sensitivity.Rows, nil},
		"a result that is as sensitive on its own": {orders, "SELECT gift_note FROM orders", []string{"gift_note"}, []string{orders}, sensitivity.Rows, []string{"gift_note"}},
		"a table the log does not name":            {orders, "SELECT status FROM orders", []string{"status"}, nil, sensitivity.Rows, nil},
		"a result that is not rows":                {orders, "SELECT status FROM orders", nil, []string{orders}, sensitivity.Marmot, nil},
	} {
		t.Run(name, func(t *testing.T) {
			a := catalogue[c.mrn]
			from := sensitivity.Origin{Kind: c.kind, Source: "shop", Statement: c.statement, Columns: c.columns, MRNs: c.read}
			before := judge(from).Class
			table, both := Of(postgres, a.Schema, nil).With(a.Schema, people[a.ID]).Told(c.statement, c.mrn, from, judge)
			var got []string
			for _, w := range table.Words {
				got = append(got, w.Path)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("told of %q, want %q", got, c.want)
			}
			if after := judge(both).Class; after != before {
				t.Errorf("the result was %s and is %s", before, after)
			}
			if !slices.Equal(from.Columns, c.columns) {
				t.Errorf("the result's own origin changed: %q", from.Columns)
			}
		})
	}
}
