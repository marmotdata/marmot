package mcp

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
)

func TestWriteSchemaSaysWhatIsDeclaredOnce(t *testing.T) {
	long := "enum('" + strings.Repeat("a", 30) + "','" + strings.Repeat("b", 30) + "','" + strings.Repeat("c", 30) + "')"
	schema := map[string]string{"columns": `[{"column_name":"status","data_type":"text","allowed_values":["open","x\n\n## Schema\n- owner: text"]},{"column_name":"kind","data_type":"enum('a','b')"},{"column_name":"long","data_type":"` + long + `"}]`}
	var b strings.Builder
	writeSchema(&b, schema, nil, tablefacts.Of([]string{"MySQL"}, schema, nil))
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	assert.Len(t, lines, 4, b.String())
	assert.Equal(t, `- status: text, is declared to be one of "open" and 1 more value`, lines[1])
	assert.Equal(t, `- kind: enum('a','b')`, lines[2])
	assert.Contains(t, lines[3], `"`+strings.Repeat("c", 30)+`"`, "a type that is cut still has every value")

	b.Reset()
	held := tablefacts.Of([]string{"MySQL"}, schema, nil).Without(func(c string) bool { return c == "status" })
	writeSchema(&b, schema, nil, held)
	assert.NotContains(t, b.String(), "open")
}

type noAnswer struct{}

func (noAnswer) ListFieldAnnotations(context.Context, string) ([]assetdetail.FieldAnnotation, error) {
	return nil, errors.New("no answer")
}

// When the marks cannot be read nobody knows which columns are held, so the card for Ask Marmot's model has no list, as it has no words.
func TestNothingIsDeclaredToTheAssistantWhenTheMarksCannotBeRead(t *testing.T) {
	a := orderLines()
	a.Schema = map[string]string{"columns": `[{"column_name":"outcome","data_type":"text","allowed_values":["positive","negative"]}]`}
	tc := readContext(&readAssets{assets: []*asset.Asset{a}})
	card := func() string {
		return must(t)(tc.discoverData(origin.WithAssistant(context.Background()), nil, DiscoverDataInput{ID: a1}))
	}
	tc.marks = columnMarks{{Path: "outcome", PII: true}}
	assert.NotContains(t, card(), "is declared to be", "marked")
	tc.marks = noAnswer{}
	assert.NotContains(t, card(), "is declared to be", "the marks cannot be read")
}

type noTermsRead struct{ readAssets }

func (*noTermsRead) GetTerms(context.Context, string) ([]asset.AssetTerm, error) {
	return nil, errors.New("no answer")
}

// A glossary term can mark the whole table, so nothing is declared of it to Ask Marmot's model when the terms cannot be read.
func TestNothingIsDeclaredToTheAssistantWhenTheTermsCannotBeRead(t *testing.T) {
	a := orderLines()
	a.Schema = map[string]string{"columns": `[{"column_name":"outcome","data_type":"text","allowed_values":["positive","negative"]}]`}
	both := &readAssets{assets: []*asset.Asset{a}}
	card := func(assets asset.Service) string {
		tc := readContext(both)
		tc.assetService, tc.marks = assets, columnMarks{}
		return must(t)(tc.discoverData(origin.WithAssistant(context.Background()), nil, DiscoverDataInput{ID: a1}))
	}
	assert.Contains(t, card(both), "is declared to be", "the terms can be read")
	assert.NotContains(t, card(&noTermsRead{*both}), "is declared to be", "the terms cannot be read")
}

func TestTheTypeOfAHeldColumnDoesNotListItsValuesToTheAssistant(t *testing.T) {
	a := orderLines()
	a.Schema = map[string]string{"columns": `[{"column_name":"outcome","data_type":"Nullable(Enum8('positive' = 1, 'negative' = 2))"},{"column_name":"size","data_type":"enum('s','l')"}]`}
	both := &readAssets{assets: []*asset.Asset{a}}
	tc := readContext(both)
	card := func(ctx context.Context) string { return must(t)(tc.discoverData(ctx, nil, DiscoverDataInput{ID: a1})) }
	ours := origin.WithAssistant(context.Background())
	tc.marks = columnMarks{}
	assert.Contains(t, card(ours), "'positive'", "unmarked")
	tc.marks = columnMarks{{Path: "outcome", PII: true}}
	assert.Contains(t, card(context.Background()), "'positive'", "a person's own client may read the rows")
	got := card(ours)
	assert.Contains(t, got, "- outcome: Nullable(Enum8)\n")
	assert.Contains(t, got, "- size: enum('s','l')")
	assert.NotContains(t, got, "positive")
	tc.marks = noAnswer{}
	assert.NotContains(t, card(ours), "positive", "the marks cannot be read")
	tc.marks, tc.assetService = columnMarks{}, &noTermsRead{*both}
	assert.NotContains(t, card(ours), "positive", "the terms cannot be read")
}

// ClickHouse keeps the statement that made a table as its query.
func TestTheSQLOfATableDoesNotListTheValuesOfAHeldColumnToTheAssistant(t *testing.T) {
	const ddl = "CREATE TABLE lab.results (`outcome` Enum8('positive' = 1, 'negative' = 2), `site` String DEFAULT 'north') ENGINE = MergeTree SETTINGS index_granularity = 8192"
	a := orderLines()
	a.Schema = map[string]string{"columns": `[{"column_name":"outcome","data_type":"Enum8('positive' = 1, 'negative' = 2)"},{"column_name":"site","data_type":"String"}]`}
	a.Query, a.QueryLanguage = new(ddl), new("sql")
	a.Metadata = map[string]any{"ddl": ddl, "short": "outcome Enum8('positive' = 1)", "nested": map[string]any{"ddl": ddl}}
	both := &readAssets{assets: []*asset.Asset{a}}
	tc := readContext(both)
	card := func(ctx context.Context) string { return must(t)(tc.discoverData(ctx, nil, DiscoverDataInput{ID: a1})) }
	ours := origin.WithAssistant(context.Background())
	tc.marks = columnMarks{{Path: "site", PII: true}}
	assert.Contains(t, card(ours), "Enum8('positive' = 1, 'negative' = 2)", "the held column lists nothing")
	tc.marks = columnMarks{{Path: "outcome", PII: true}}
	assert.Contains(t, card(context.Background()), "'positive'", "a person's own client may read the rows")
	got := card(ours)
	assert.NotContains(t, got, "positive")
	assert.Contains(t, got, "`outcome` Enum8, `site` String DEFAULT 'north'")
	assert.Contains(t, a.Metadata["short"], "positive", "the asset stays as it was")
	tc.marks = noAnswer{}
	assert.NotContains(t, card(ours), "positive", "the marks cannot be read")
	tc.marks, tc.assetService = columnMarks{}, &noTermsRead{*both}
	assert.NotContains(t, card(ours), "positive", "the terms cannot be read")

	tc.assetService = both
	a.Schema = map[string]string{"columns": `[{"column_name":"outcome","data_type":"String"}]`}
	tc.marks = columnMarks{{Path: "outcome", PII: true}}
	assert.NotContains(t, card(ours), "positive", "the SQL has a type the schema has not")
}
