package tasks

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/llm"
)

// Nothing but a person's own mark says that these columns hold sensitive data, and every question about what a run read has to hear of it.
func TestAColumnMarkedByHandIsSensitiveEverywhere(t *testing.T) {
	const orders = "mrn://table/postgresql/shop.orders"
	a := newActionHarness(t)
	ctx := t.Context()
	a.exec(t, `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('orders', 'orders', $1, 'Table', '{postgresql}', 't')`, orders)
	a.exec(t, `INSERT INTO glossary_terms (id, name, definition) VALUES ('11111111-1111-1111-1111-111111111111', 'Personal data', 'x')`)
	marks := assetdetail.NewStore(a.svc.store.db)
	yes, terms := true, []string{"11111111-1111-1111-1111-111111111111"}
	require.NoError(t, marks.SetFieldAnnotation(ctx, "orders", assetdetail.FieldAnnotationInput{Schema: "columns", Path: "note", PII: &yes}, "alice"))
	require.NoError(t, marks.SetFieldAnnotation(ctx, "orders", assetdetail.FieldAnnotationInput{Schema: "columns", Path: "buyer.ref", TermIDs: &terms}, "alice"))
	a.catalog.assets = map[string]*asset.Asset{orders: {ID: "orders", Name: new("orders"), Schema: map[string]string{"columns": `[{"column_name":"id"},{"column_name":"note"},{"column_name":"buyer.ref"}]`}}}
	reads := func(statement, column string) {
		a.queries.result = &dataquery.QueryResult{ReferencedMRNs: []string{orders}, Columns: []dataquery.QueryColumn{{Name: column}}, Rows: [][]any{{"x"}}}
		a.model.turns, a.model.replies = nil, []func(llm.Turn) *llm.Reply{
			reply(toolCall("c1", "run_query", map[string]any{"source": "warehouse", "statement": statement})),
			reply(toolCall("c2", "submit_result", map[string]any{"outcome": "completed", "summary": "Orders came in."})),
		}
	}
	cases := []struct{ name, statement, column, why string }{
		{"marked as personal data", "SELECT note FROM orders", "note", "Read orders.note, tagged sensitive"},
		{"linked to a glossary term", "SELECT buyer.ref AS x FROM orders", "x", "Read orders.buyer.ref, tagged sensitive"},
		{"under another name", "SELECT o.note AS x FROM orders o", "x", "Read orders.note, tagged sensitive"},
		{"no mark", "SELECT id FROM orders", "id", ""},
	}

	a.servePost(0)
	for _, w := range []struct {
		what     string
		channels []string
	}{{"a post to one channel", []string{"#ops"}}, {"any other change", []string{"#ops", "#alerts"}}} {
		b := postBinding(w.channels...)
		b.Approvals, b.Approvers = 0, only(a.bob.ID)
		in := writeTask(b)
		in.Name = w.what
		task, err := a.svc.Create(ctx, a.alice, in)
		require.NoError(t, err, w.what)
		for _, tc := range cases {
			reads(tc.statement, tc.column)
			g := a.gov(t, task, nil)
			_, err := g.Query(ctx, "warehouse", tc.statement, 10)
			require.NoError(t, err)
			assert.Equal(t, tc.why, g.sensitiveReason(ctx, len(w.channels) == 1), "%s, %s", w.what, tc.name)
			call := postCall("#ops")
			call.Params["title"] = w.what + ", " + tc.name
			ack, err := g.ProposeAction(ctx, call)
			require.NoError(t, err)
			assert.Equal(t, tc.why, a.change(t, ack.ID).ApprovalReason, "%s, %s", w.what, tc.name)
		}
	}

	team, channel := a.addChannel(t, "sales")
	a.join(t, team, a.alice.Principal.ID())
	for _, tc := range cases {
		in := ordersTask()
		in.Name = tc.name
		in.ReportsTo = &ReportsTo{Type: ReportsToChannel, ID: channel}
		task, err := a.svc.Create(ctx, a.alice, in)
		require.NoError(t, err)
		run := func() *Run {
			_, err := a.svc.RunNow(ctx, a.alice, task.ID)
			require.NoError(t, err)
			r := a.runOne(t)
			require.Equal(t, StatusSucceeded, r.Status, "%+v", r)
			return r
		}
		reads(tc.statement, tc.column)
		first := run()
		sensitive, err := a.svc.ReadSensitive(ctx, first.ID)
		require.NoError(t, err)
		assert.Equal(t, tc.why != "", sensitive, "whether its channel may have the result, %s", tc.name)
		a.model.turns, a.model.replies = nil, []func(llm.Turn) *llm.Reply{reply(toolCall("c1", "submit_result", map[string]any{"outcome": "completed", "summary": "All is well."}))}
		sensitive, err = a.svc.ReadSensitive(ctx, run().ID)
		require.NoError(t, err)
		assert.Equal(t, tc.why != "", sensitive, "the run that was shown that result, %s", tc.name)
	}
}

// A knowledge entry marked confidential counts like the rows of a tagged table: a channel does not get what was written from it, and a change waits for someone.
func TestAConfidentialKnowledgeEntryCountsAsReadingSensitiveData(t *testing.T) {
	const plans, rule = "mrn://policy/marmot/plans", "mrn://policy/marmot/rule"
	a := newActionHarness(t)
	ctx := t.Context()
	a.svc.know = &fakeKnowledge{entry: &knowledge.Entry{Status: "active", Fields: map[string]any{"audience": "Everyone"}}}
	a.catalog.assets = map[string]*asset.Asset{
		plans: {ID: "plans", Name: new("Plans"), Type: "Policy", Tags: []string{"confidential"}},
		rule:  {ID: "rule", Name: new("Rule"), Type: "Policy"},
	}
	team, channel := a.addChannel(t, "sales")
	a.join(t, team, a.alice.Principal.ID())
	in := ordersTask()
	in.ReportsTo = &ReportsTo{Type: ReportsToChannel, ID: channel}
	for mrn, why := range map[string]string{plans: "Read Plans, tagged confidential", rule: ""} {
		in.Name = mrn
		task, err := a.svc.Create(ctx, a.alice, in)
		require.NoError(t, err)
		g := a.gov(t, task, nil)
		_, err = g.ReadKnowledge(ctx, mrn)
		require.NoError(t, err)
		assert.Equal(t, why, g.sensitiveReason(ctx, false), mrn)

		a.model.turns, a.model.replies = nil, []func(llm.Turn) *llm.Reply{reply(toolCall("c1", "read_knowledge", map[string]any{"mrn": mrn})), done("Done.")}
		_, err = a.svc.RunNow(ctx, a.alice, task.ID)
		require.NoError(t, err)
		run := a.runOne(t)
		require.Equal(t, StatusSucceeded, run.Status, run.Error)
		sensitive, err := a.svc.ReadSensitive(ctx, run.ID)
		require.NoError(t, err)
		assert.Equal(t, why != "", sensitive, mrn)
	}
}
