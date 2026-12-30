package tasks

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

const orderLinesMRN = "mrn://table/postgresql/shop.order_lines"

func orderLinesAsset() *asset.Asset {
	return &asset.Asset{ID: "lines", MRN: new(orderLinesMRN), Name: new("order_lines"), Type: "Table", Providers: []string{"PostgreSQL"},
		Schema:   map[string]string{"columns": `[{"column_name":"order_id","data_type":"integer","is_primary_key":true},{"column_name":"line_no","data_type":"integer","is_primary_key":true},{"column_name":"qty","data_type":"integer","comment":"Pieces, not boxes."}]`},
		Metadata: map[string]any{"foreign_keys": []any{map[string]any{"columns": []any{"order_id"}, "referenced_table": "shop.orders", "referenced_columns": []any{"id"}}}}}
}

const orderLinesKey = "One row for each order_id and line_no together (primary key). One of them alone may repeat."

func TestAnAgentReadsATablesRealColumns(t *testing.T) {
	a := newActionHarness(t)
	a.catalog.assets = map[string]*asset.Asset{orderLinesMRN: orderLinesAsset()}
	g := &governed{svc: a.svc, runAs: RunAs{Type: RunAsUser, ID: a.aliceU.ID}}
	got, err := g.GetAsset(t.Context(), orderLinesMRN)
	require.NoError(t, err)
	assert.Equal(t, orderLinesKey, got.Key)
	assert.Equal(t, []agent.AssetColumn{{Name: "order_id", Type: "integer", PointsTo: "shop.orders.id"}, {Name: "line_no", Type: "integer"}, {Name: "qty", Type: "integer", Description: "Pieces, not boxes."}}, got.Columns)

	var wide []string
	for i := range 500 {
		wide = append(wide, fmt.Sprintf(`{"column_name":"c%03d","data_type":"text","comment":%q}`, i, strings.Repeat("long ", 200)))
	}
	table := orderLinesAsset()
	table.Schema = map[string]string{"columns": "[" + strings.Join(wide, ",") + "]"}
	a.catalog.assets[orderLinesMRN] = table
	got, err = g.GetAsset(t.Context(), orderLinesMRN)
	require.NoError(t, err)
	assert.Len(t, got.Columns, maxAssetColumns)
	assert.Equal(t, 420, got.MoreColumns)
	assert.Len(t, got.Columns[0].Description, maxColumnWords)
}

func TestAnAgentsQueryResultSaysWhatItsTablesHold(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	a.catalog.assets = map[string]*asset.Asset{orderLinesMRN: orderLinesAsset()}
	a.queries.result = &dataquery.QueryResult{Columns: []dataquery.QueryColumn{{Name: "n"}}, Rows: [][]any{{int64(4)}}, ReferencedMRNs: []string{orderLinesMRN}, Context: []dataquery.AssetContext{{MRN: orderLinesMRN, Name: "order_lines"}}}
	a.model.replies = []func(llm.Turn) *llm.Reply{
		reply(toolCall("c1", "run_query", map[string]any{"source": "warehouse", "statement": "SELECT count(order_id) AS n FROM shop.order_lines"})),
		reply(toolCall("c2", "submit_result", map[string]any{"outcome": "completed", "summary": "Orders came in."})),
	}
	task, err := a.svc.Create(ctx, a.alice, ordersTask())
	require.NoError(t, err)
	_, err = a.svc.RunNow(ctx, a.alice, task.ID)
	require.NoError(t, err)
	a.runOne(t)
	require.Len(t, a.model.turns, 2)
	told := a.model.turns[1].Results[0].Content
	want := "what the catalog says of the tables read:\n- shop.order_lines: " + orderLinesKey + "\n- shop.order_lines: order_id points to shop.orders.id.\n"
	assert.Contains(t, told, want)
	assert.Less(t, strings.Index(told, want), strings.LastIndex(told, "</"), "it stays inside the data tag")
}

type noMarks struct{}

func (noMarks) ListFieldAnnotations(context.Context, string) ([]assetdetail.FieldAnnotation, error) {
	return nil, nil
}

// A principal may query a table through a view, or one it may no longer see: it hears nothing of it that it could not read itself.
func TestAnAgentHearsNothingOfATableItMayNotSee(t *testing.T) {
	s := &Service{marks: noMarks{}, catalog: &fakeCatalog{assets: map[string]*asset.Asset{orderLinesMRN: orderLinesAsset()}}}
	res := &dataquery.QueryResult{Context: []dataquery.AssetContext{{MRN: orderLinesMRN, Name: "order_lines"}}}
	for visible, want := range map[bool]int{true: 1, false: 0} {
		id := scopedIdentity{visible: map[string]bool{orderLinesMRN: visible}}
		if got, _ := (&governed{svc: s}).tableNotes(t.Context(), id, "SELECT qty FROM order_lines", res, sensitivity.Origin{}); len(got) != want {
			t.Errorf("visible %v: %q", visible, got)
		}
	}
}

// What people wrote of a column goes to an agent with the origin of the rows it stands beside, so a mark holds it back, at once and also when it comes later.
func TestWhatPeopleWroteOfAColumnKeepsToItsMarks(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	a.exec(t, `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('lines', 'order_lines', $1, 'Table', '{postgresql}', 't')`, orderLinesMRN)
	a.exec(t, `INSERT INTO glossary_terms (id, name, definition) VALUES ('11111111-1111-1111-1111-111111111111', 'Pieces sold', 'x')`)
	table := orderLinesAsset()
	table.Schema["columns"] = strings.TrimSuffix(table.Schema["columns"], "]") + `,{"column_name":"gift_note","data_type":"text"}]`
	a.catalog.assets = map[string]*asset.Asset{orderLinesMRN: table}
	yes, terms := true, []string{"11111111-1111-1111-1111-111111111111"}
	require.NoError(t, a.svc.marks.(*assetdetail.Store).SetFieldAnnotation(ctx, "lines", assetdetail.FieldAnnotationInput{Schema: "columns", Path: "qty", Description: new("Counts returns as negative. Ask ann@example.com."), TermIDs: &terms}, "alice"))
	require.NoError(t, a.svc.marks.(*assetdetail.Store).SetFieldAnnotation(ctx, "lines", assetdetail.FieldAnnotationInput{Schema: "columns", Path: "gift_note", Description: new("Often reads: from Ada Marsh, with love."), PII: &yes}, "alice"))

	g := &governed{svc: a.svc, runAs: RunAs{Type: RunAsUser, ID: a.aliceU.ID}}
	got, err := g.GetAsset(ctx, orderLinesMRN)
	require.NoError(t, err)
	assert.Equal(t, `described as "Counts returns as negative. Ask ann." and linked to the glossary term "Pieces sold"`, got.Columns[2].PeopleSay)
	assert.Equal(t, agent.AssetColumn{Name: "gift_note", Type: "text"}, got.Columns[3], "a marked column's words may quote what it holds")

	a.queries.result = &dataquery.QueryResult{Columns: []dataquery.QueryColumn{{Name: "n"}}, ReferencedMRNs: []string{orderLinesMRN}, Context: []dataquery.AssetContext{{MRN: orderLinesMRN, Name: "order_lines"}}}
	data, err := g.Query(ctx, "warehouse", "SELECT sum(qty) AS n FROM order_lines WHERE gift_note IS NULL", 10)
	require.NoError(t, err)
	told := strings.Join(data.Notes, "\n")
	assert.NotContains(t, told, "Ada")
	assert.Equal(t, sensitivity.Clean, a.svc.sensitive.Classify(ctx, data.From).Class)

	data, err = g.Query(ctx, "warehouse", "SELECT sum(qty) AS n FROM order_lines", 10)
	require.NoError(t, err)
	assert.Contains(t, strings.Join(data.Notes, "\n"), `shop.order_lines: qty is described as "Counts returns as negative. Ask ann.`, "without the address")
	assert.Equal(t, sensitivity.Clean, a.svc.sensitive.Classify(ctx, data.From).Class)
	assert.Empty(t, g.sensitiveReason(ctx, false))
	require.NoError(t, a.svc.marks.(*assetdetail.Store).SetFieldAnnotation(ctx, "lines", assetdetail.FieldAnnotationInput{Schema: "columns", Path: "qty", PII: &yes}, "alice"))
	assert.Equal(t, sensitivity.Sensitive, a.svc.sensitive.Classify(ctx, data.From).Class, "marked since")
}

func TestAnAgentReadsAKeyThatATestShowed(t *testing.T) {
	a := newActionHarness(t)
	table := orderLinesAsset()
	table.Schema = map[string]string{"columns": `[{"column_name":"order_id","data_type":"integer"},{"column_name":"line_no","data_type":"integer"}]`}
	table.Metadata = map[string]any{"unique_keys": []any{map[string]any{"columns": []any{"order_id", "line_no"}, "source": "dbt", "tested": "2026-12-03"}}}
	a.catalog.assets = map[string]*asset.Asset{orderLinesMRN: table}
	got, err := (&governed{svc: a.svc, runAs: RunAs{Type: RunAsUser, ID: a.aliceU.ID}}).GetAsset(t.Context(), orderLinesMRN)
	require.NoError(t, err)
	assert.Equal(t, "dbt tested on 3 December 2026 that order_id and line_no together have one row for each combination.", got.Key)
}

func TestAnAgentIsNotToldAForeignKeyTestThatWasTurnedOff(t *testing.T) {
	a := newActionHarness(t)
	table := orderLinesAsset()
	table.Schema = map[string]string{"columns": `[{"column_name":"customer_id","data_type":"integer"}]`}
	table.Metadata = map[string]any{"foreign_keys": []any{map[string]any{"columns": []any{"customer_id"}, "referenced_table": "shop.clients", "referenced_columns": []any{"id"}, "source": "dbt", "tested": "2026-12-03"}}}
	a.catalog.assets = map[string]*asset.Asset{orderLinesMRN: table}
	a.exec(t, `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1, 'order_lines', $2, 'Table', '{postgresql}', 't')`, table.ID, orderLinesMRN)
	a.queries.result = &dataquery.QueryResult{Columns: []dataquery.QueryColumn{{Name: "n"}}, ReferencedMRNs: []string{orderLinesMRN}, Context: []dataquery.AssetContext{{MRN: orderLinesMRN, Name: "order_lines"}}}
	g := &governed{svc: a.svc, runAs: RunAs{Type: RunAsUser, ID: a.aliceU.ID}}
	told := func() (column, notes string) {
		got, err := g.GetAsset(t.Context(), orderLinesMRN)
		require.NoError(t, err)
		data, err := g.Query(t.Context(), "warehouse", "SELECT count(customer_id) AS n FROM order_lines", 10)
		require.NoError(t, err)
		return got.Columns[0].PointsTo, strings.Join(data.Notes, "\n")
	}
	column, notes := told()
	assert.Equal(t, "shop.clients.id", column)
	assert.NotContains(t, notes, "Ran in")
	a.queries.result.Database, a.queries.result.Elsewhere = "shop", "order_lines is also in billing."
	_, notes = told()
	assert.Contains(t, notes, "Ran in the database shop. order_lines is also in billing.")
	assert.Contains(t, notes, "customer_id points to shop.clients.id.")
	page, err := a.svc.measured.Page(t.Context(), table, tablefacts.SeesAll(true), false)
	require.NoError(t, err)
	require.NoError(t, a.svc.measured.TurnOff(t.Context(), table, tablefacts.SeesAll(true), page.References[0].ID, "Ana"))
	column, notes = told()
	assert.Empty(t, column)
	assert.NotContains(t, notes, "clients")
}

// An agent's failed query is answered as one is in Ask Marmot and over MCP, with what the principal it runs as may see.
func TestAnAgentsFailedQueryIsAnsweredWithTheColumnsOfItsTables(t *testing.T) {
	a := newActionHarness(t)
	table := orderLinesAsset()
	table.UserDescription = new("Every line. Ask bob@example.com")
	table.Schema["columns"] = strings.TrimSuffix(table.Schema["columns"], "]") + `,{"column_name":"state","data_type":"Enum8('open' = 1)"},{"column_name":"diagnosis","data_type":"Enum8('flu' = 1)"}]`
	a.catalog.assets = map[string]*asset.Asset{orderLinesMRN: table}
	a.queries.tables = []dataquery.SourceTable{{MRN: orderLinesMRN, Schema: "shop", Name: "order_lines"}}
	const statement, columns = "SELECT totl FROM shop.order_lines", "- The columns of order_lines: order_id integer -> shop.orders.id, line_no integer, qty integer, state Enum8('open' = 1), diagnosis Enum8"
	g := &governed{svc: a.svc, runAs: RunAs{Type: RunAsUser, ID: a.aliceU.ID}}
	for _, err := range []error{
		&dataquery.FailedError{Message: `column "totl" does not exist`, ReferencedMRNs: []string{orderLinesMRN}},
		dataquery.ErrInvalidInput,
		&dataquery.DeniedError{Refusal: dataquery.Refusal{Reason: "assets:query is needed"}},
	} {
		a.queries.err = err
		_, got := g.Query(t.Context(), "warehouse", statement, 10)
		var failed *agent.ToolError
		require.ErrorAs(t, got, &failed)
		assert.Contains(t, failed.Note, columns)
		assert.Contains(t, failed.Note, orderLinesKey)
		assert.Contains(t, failed.Note, "Every line.")
		assert.NotContains(t, failed.Note, "example.com")
		assert.NotContains(t, failed.Note, "flu", "a column about somebody's health is told without its values")
		assert.NotContains(t, failed.Message, "The columns of")
	}
	for _, p := range a.queries.principals {
		assert.Equal(t, a.aliceU.ID, p.ID())
	}
	seen := func(visible bool, statement string) string {
		return g.failedNote(t.Context(), scopedIdentity{Identity: identityWith(asUser(person("alice"))), visible: map[string]bool{orderLinesMRN: visible}}, "warehouse", statement)
	}
	assert.Contains(t, seen(true, "SELECT 1 FROM order_line"), "- There is no order_line in this source. Tables with a like name: shop.order_lines")
	assert.Empty(t, seen(false, "SELECT 1 FROM order_line"), "nor the name of a table it may not see")
	assert.Empty(t, seen(false, statement))

	const salesMRN = "mrn://table/postgresql/sales.order_lines"
	other := orderLinesAsset()
	other.ID, other.MRN, other.Schema = "sales", new(salesMRN), map[string]string{"columns": `[{"column_name":"region","data_type":"text"}]`}
	a.catalog.assets[salesMRN] = other
	a.queries.tables = []dataquery.SourceTable{{MRN: salesMRN, Schema: "sales", Name: "order_lines"}, {MRN: orderLinesMRN, Schema: "shop", Name: "order_lines"}}
	both := g.failedNote(t.Context(), identityWith(asUser(person("alice")), "assets:view"), "warehouse", "SELECT totl FROM order_lines")
	assert.Contains(t, both, "- The columns of sales.order_lines: region text")
	assert.Contains(t, both, "- The columns of shop.order_lines: order_id integer")
	assert.NotContains(t, seen(true, "SELECT totl FROM order_lines"), "sales", "one they may not see is not named beside the other")
	a.queries.tables = a.queries.tables[1:]

	// The run tells the model, whole and inside the data tag
	a.queries.err = &dataquery.FailedError{Message: strings.Repeat("no such column ", 200), ReferencedMRNs: []string{orderLinesMRN}}
	a.model.replies = []func(llm.Turn) *llm.Reply{
		reply(toolCall("c1", "run_query", map[string]any{"source": "warehouse", "statement": statement})),
		reply(toolCall("c2", "submit_result", map[string]any{"outcome": "completed", "summary": "Orders came in."})),
	}
	task, err := a.svc.Create(t.Context(), a.alice, ordersTask())
	require.NoError(t, err)
	_, err = a.svc.RunNow(t.Context(), a.alice, task.ID)
	require.NoError(t, err)
	a.runOne(t)
	require.GreaterOrEqual(t, len(a.model.turns), 2)
	told := a.model.turns[1].Results[0].Content
	assert.Contains(t, told, columns)
	assert.Less(t, strings.Index(told, columns), strings.LastIndex(told, "</"))
}

// What a source said of a refused sign-in reaches an agent only when it runs as someone who may manage pipelines.
func TestAnAgentHearsOfARefusedSignInAsWhoItRunsAs(t *testing.T) {
	a := newActionHarness(t)
	g := &governed{svc: a.svc, runAs: RunAs{Type: RunAsUser, ID: a.aliceU.ID}}
	refused := pipelinetools.SignIn("warehouse", "7", false, &dataquery.FailedError{Message: "password authentication failed for user reader at 10.0.0.1"})
	for may, by := range map[bool]auth.Principal{false: auth.NewServiceAccountPrincipal("1", "x", nil, []string{"assets:query", "ingestion:view"}), true: auth.NewServiceAccountPrincipal("1", "x", nil, []string{"ingestion:view", "ingestion:manage"})} {
		a.queries.err = refused.For(by)
		_, got := g.Query(t.Context(), "warehouse", "SELECT 1", 10)
		var failed *agent.ToolError
		require.ErrorAs(t, got, &failed)
		assert.Equal(t, may, strings.Contains(failed.Message+failed.Note, "10.0.0.1"), failed.Message)
		assert.Contains(t, failed.Message, "check the sign-in")
	}
}

func TestAnAgentIsToldWhichTableReplacesOne(t *testing.T) {
	a := newActionHarness(t)
	old, next := orderLinesAsset(), &asset.Asset{ID: "v2", MRN: new("mrn://asset/table/postgresql/shop.order_lines_v2"), Name: new("order_lines_v2"), Type: "Table", Providers: []string{"PostgreSQL"}}
	for _, one := range []*asset.Asset{old, next} {
		a.exec(t, `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1, $2, $3, 'Table', '{PostgreSQL}', 't')`, one.ID, *one.Name, *one.MRN)
	}
	a.catalog.assets = map[string]*asset.Asset{*old.MRN: old, *next.MRN: next}
	a.svc.measured = tablefacts.NewReader(a.svc.store.db, nil, assetdetail.NewStore(a.svc.store.db), nil)
	for _, who := range []string{"Ana", "Bob"} {
		_, err := a.svc.measured.SayReplaced(t.Context(), old, next, who, who)
		require.NoError(t, err)
	}
	g := &governed{svc: a.svc, runAs: RunAs{Type: RunAsUser, ID: a.aliceU.ID}}
	got, err := g.GetAsset(t.Context(), *old.MRN)
	require.NoError(t, err)
	assert.Contains(t, got.Replaced, "and Bob confirmed. Use the new one and say why, unless this one was asked for.")
	res := &dataquery.QueryResult{Context: []dataquery.AssetContext{{MRN: *old.MRN, Name: "order_lines"}}}
	for visible, want := range map[bool]bool{true: true, false: false} {
		id := scopedIdentity{visible: map[string]bool{*old.MRN: true, *next.MRN: visible}}
		notes, _ := g.tableNotes(t.Context(), id, "SELECT qty FROM order_lines", res, sensitivity.Origin{})
		assert.Equal(t, want, strings.Contains(strings.Join(notes, "\n"), "Replaced by order_lines_v2"), "may view the new one: %v", visible)
	}
}

func TestADraftIsToldWhichTableIsReplaced(t *testing.T) {
	s := &Service{queries: replacedLister{}, catalog: columnReader{}}
	cat := &draftCatalogue{CanQuery: []string{"warehouse"}}
	s.draftTables(t.Context(), identityWith(asUser(person("alice")), "assets:view"), cat, "count the parcels")
	require.Len(t, cat.Tables, 2)
	assert.Equal(t, []string{"stock", "parcels"}, []string{cat.Tables[0].Name, cat.Tables[1].Name}, "the new one goes first, though the task speaks of the old one")
	assert.Equal(t, "stock", cat.Tables[1].ReplacedBy)
}

type replacedLister struct{ dataquery.Service }

func (replacedLister) ListSourceTables(context.Context, auth.Principal, string, string, int) ([]dataquery.SourceTable, error) {
	return []dataquery.SourceTable{
		{AssetID: "a", Name: "parcels", MRN: "mrn://parcels", Replaced: &asset.Replaced{ReplacedBy: asset.ReplacedBy{ID: "b", Name: "stock", Confirmed: true}, Newer: []string{"b"}}},
		{AssetID: "b", Name: "stock", MRN: "mrn://stock"},
	}, nil
}
