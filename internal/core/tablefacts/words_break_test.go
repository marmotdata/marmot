package tablefacts

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

const wideMRN = "mrn://asset/table/pg/wide"

// described is a table of n columns, each described by a person, and a query that names them all.
func described(n int) (shop, marks, Table, sensitivity.Origin) {
	var names []string
	var said []assetdetail.FieldAnnotation
	for i := range n {
		c := fmt.Sprintf("measure_%04d", i)
		names = append(names, c)
		said = append(said, mark(c, "Net of returns and before tax, as finance counts it since the change of March.", false))
	}
	a := &asset.Asset{ID: "w", MRN: new(wideMRN), Name: new("wide"), Schema: columns(names...)}
	from := sensitivity.Origin{Kind: sensitivity.Rows, Source: "shop", Statement: "SELECT " + strings.Join(names, ", ") + " FROM wide", Columns: names, MRNs: []string{wideMRN}}
	return shop{wideMRN: a}, marks{"w": said}, Of(nil, a.Schema, nil).With(a.Schema, said), from
}

// Each judgement reads every table of the query from the database again, three queries a table, while two or three words fit beside a result.
func TestTheGateIsAskedOnlyOfWordsThatCanBeSaid(t *testing.T) {
	t.Parallel()
	catalogue, people, table, from := described(60)
	asked := 0
	table, _ = table.Told(from.Statement, wideMRN, from, func(o sensitivity.Origin) sensitivity.Held {
		asked++
		return sensitivity.NewClassifier(sensitivity.NewLookup(catalogue, people, nil)).Classify(t.Context(), o)
	})
	if said := len(table.Lines(from.Statement, Room)); asked > 12 {
		t.Errorf("the gate was asked %d times to say %d lines", asked, said)
	}
}

// Words that found no room were never told, so a later mark on their column has nothing to hold back, and a count beside which nothing stands stays a count.
func TestAResultCarriesOnlyTheWordsThatWereSaid(t *testing.T) {
	t.Parallel()
	const mrn = "mrn://asset/table/pg/orders"
	a := &asset.Asset{ID: "o", MRN: new(mrn), Name: new("orders"), Schema: columns("settlement_reference_number", "status")}
	long := strings.Repeat("Set by the clearing house. ", 20)
	people := marks{"o": {mark("settlement_reference_number", long, false, strings.Repeat("settlement ", 7), strings.Repeat("clearing ", 9))}}
	judge := func(o sensitivity.Origin) sensitivity.Held {
		return sensitivity.NewClassifier(sensitivity.NewLookup(shop{mrn: a}, people, nil)).Classify(t.Context(), o)
	}
	from := sensitivity.Origin{Kind: sensitivity.Rows, Source: "shop", Statement: "SELECT count(*) AS n FROM orders WHERE settlement_reference_number IS NULL", Columns: []string{"n"}, MRNs: []string{mrn}}
	table, both := Of(nil, a.Schema, nil).With(a.Schema, people["o"]).Told(from.Statement, mrn, from, judge)
	if lines := table.Lines(from.Statement, Room); len(lines) != 0 {
		t.Fatalf("the words were meant to find no room: %q", lines)
	}
	people["o"][0].PII = true
	if before, after := judge(from).Class, judge(both).Class; before != after {
		t.Errorf("a count that is %s on its own is %s for words nobody was told", before, after)
	}
}

// A result whose columns are not known counts as having read a table nobody catalogued the columns of. A word added to it must not make its columns known.
func TestAWordDoesNotMakeAResultLessSensitive(t *testing.T) {
	t.Parallel()
	const orders, raw = "mrn://asset/table/pg/orders", "mrn://asset/table/pg/raw_events"
	catalogue := shop{
		orders: {ID: "o", MRN: new(orders), Name: new("orders"), Schema: columns("id*", "status")},
		raw:    {ID: "r", MRN: new(raw), Name: new("raw_events")},
	}
	people := marks{"o": {mark("status", "Paid is final.", false)}}
	judge := func(o sensitivity.Origin) sensitivity.Held {
		return sensitivity.NewClassifier(sensitivity.NewLookup(catalogue, people, nil)).Classify(t.Context(), o)
	}
	from := sensitivity.Origin{Kind: sensitivity.Rows, Source: "shop", Statement: "SELECT o.status, r.body FROM orders o JOIN raw_events r ON r.id = o.id", MRNs: []string{orders, raw}}
	_, both := Of(nil, catalogue[orders].Schema, nil).With(catalogue[orders].Schema, people["o"]).Told(from.Statement, orders, from, judge)
	if before, after := judge(from).Class, judge(both).Class; before != after {
		t.Errorf("the result was %s and is %s", before, after)
	}
}

// A topic's key and value each have an id, and a line cannot say which of the two a person wrote of.
func TestWordsStayWithTheSchemaTheyWereWrittenOn(t *testing.T) {
	t.Parallel()
	schema := map[string]string{
		"key":   `{"type":"record","name":"K","fields":[{"name":"id","type":"string"}]}`,
		"value": `{"type":"record","name":"V","fields":[{"name":"id","type":"long"},{"name":"total","type":"long"}]}`,
	}
	onKey, onValue := mark("id", "The customer the message is about.", false), mark("id", "The order.", false)
	onKey.Schema, onValue.Schema = "key", "value"
	table := Of(nil, schema, nil).With(schema, []assetdetail.FieldAnnotation{onKey, onValue})
	for _, c := range asset.Columns(schema) {
		if w, ok := table.On(c.Name); ok {
			t.Errorf("%s %s is %s, which may be of the other", c.Name, c.Type, w.Said(100))
		}
	}
}

// The columns people wrote of and those the classifier knows are read from the schema by two readers, and only one of them follows a reference.
func TestAMarkBehindAReferenceHoldsTheWords(t *testing.T) {
	t.Parallel()
	schema := map[string]string{"value": `{"type":"object","properties":{"buyer":{"$ref":"#/definitions/party"}},"definitions":{"party":{"type":"object","properties":{"nick":{"type":"string","description":"Personal data","pii":true}}}}}`}
	people := []assetdetail.FieldAnnotation{mark("buyer.nick", "Mostly Ada Marsh.", false)}
	a := &asset.Asset{ID: "o", Schema: schema}
	table := Of(nil, schema, nil).With(schema, people).Without(sensitivity.Describe(a, nil, people).ColumnHeld)
	if w, ok := table.On("buyer.nick"); ok {
		t.Errorf("the source marks the column and its words are given: %s", w.Said(100))
	}
}

// The card of a wide table shows 80 columns, and working out whose words are held looks at every pair of columns.
func TestAWideTablesCardTakesLittleTime(t *testing.T) {
	catalogue, people, table, _ := described(3000)
	takesUnder(t, 3*time.Second, "3000 described columns", func() {
		table.Without(sensitivity.Describe(catalogue[wideMRN], nil, people["w"]).ColumnHeld)
	})
}

// takesUnder tries up to three times, since a busy machine makes any single try slow.
func takesUnder(t *testing.T, limit time.Duration, what string, do func()) {
	t.Helper()
	var took time.Duration
	for range 3 {
		start := time.Now()
		do()
		if took = time.Since(start); took < limit {
			return
		}
	}
	t.Errorf("%s took %s, three times over %s", what, took.Round(time.Millisecond), limit)
}

// Each is a column its source marks where the classifier's reader of schemas does not look.
func TestAMarkTheClassifierDoesNotReadHoldsTheWords(t *testing.T) {
	t.Parallel()
	const person = `{"name":"nick","type":"string","doc":"Personal data"}`
	for path, schema := range map[string]string{
		"nick":          `{"type":"record","name":"V","fields":[` + person + `]}`,
		"buyer.nick":    `{"type":"object","properties":{"buyer":{"allOf":[{"type":"object","properties":{"nick":{"type":"string","description":"Personal data"}}}]}}}`,
		"seller.nick":   `{"type":"record","name":"V","fields":[{"name":"buyer","type":{"type":"record","name":"P","fields":[` + person + `]}},{"name":"seller","type":"P"}]}`,
		"people[].nick": `{"type":"record","name":"V","fields":[{"name":"people","type":{"type":"map","values":{"type":"record","name":"P","fields":[` + person + `]}}}]}`,
	} {
		all := map[string]string{"value": schema}
		people := []assetdetail.FieldAnnotation{mark(path, "Mostly Ada Marsh.", false)}
		table := Of(nil, all, nil).With(all, people)
		if len(table.Words) != 1 {
			t.Errorf("%s is not a column: %v", path, asset.Columns(all))
		}
		if w, ok := table.Without(sensitivity.Describe(&asset.Asset{Schema: all}, nil, people).ColumnHeld).On(path); ok {
			t.Errorf("%s: %s", path, w.Said(100))
		}
	}
}
