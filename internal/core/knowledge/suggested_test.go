package knowledge

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var said = Origin{Via: "assistant", Reason: "corrected", SaidBy: "u1", SaidByName: "Alice", ConversationID: "c1", TurnID: "3", Evidence: "total is in pence, not pounds"}

func exec(t *testing.T, db *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	_, err := db.Exec(context.Background(), sql, args...)
	require.NoError(t, err)
}

func text(t *testing.T, db *pgxpool.Pool, sql string, args ...any) string {
	t.Helper()
	var s string
	require.NoError(t, db.QueryRow(context.Background(), sql, args...).Scan(&s))
	return s
}

func addFact(t *testing.T, db *pgxpool.Pool, id, title string, stub bool) {
	t.Helper()
	exec(t, db, `INSERT INTO assets (id, name, mrn, type, providers, tags, created_by, is_stub) VALUES ($1::text, $2, 'mrn://asset/fact/marmot/' || $1::text, 'Fact', '{Marmot}', '{}', 'test', $3)`, id, title, stub)
}

// suggest has Marmot suggest a fact about orders, which nobody has confirmed.
func suggest(t *testing.T, svc Service, db *pgxpool.Pool, id, title string, about ...LinkInput) *Entry {
	t.Helper()
	addFact(t, db, id, title, true)
	if about == nil {
		about = []LinkInput{{TargetID: "t1"}}
	}
	from := said
	from.Statement = title
	e, err := svc.Suggest(context.Background(), id, SaveInput{Status: "in_review", Links: &about}, from, time.Now().AddDate(0, 0, 14))
	require.NoError(t, err)
	return e
}

func fact(t *testing.T, svc Service, db *pgxpool.Pool, id, title string, about ...LinkInput) *Entry {
	t.Helper()
	addFact(t, db, id, title, false)
	e, err := svc.Save(context.Background(), id, SaveInput{Status: "active", Links: &about}, "Alice")
	require.NoError(t, err)
	return e
}

func TestASuggestionIsFoundOnlyByWhoAsksForThem(t *testing.T) {
	svc, ctx, db := seed(t)
	fact(t, svc, db, "f0", "Orders are loaded at noon", LinkInput{TargetID: "t1"})
	e := suggest(t, svc, db, "f1", "total is in pence")
	assert.Equal(t, said.Evidence, e.Origin.Evidence)
	assert.Equal(t, time.Now().AddDate(0, 0, 14).Format(dateLayout), *e.ConfirmBy)
	assert.Equal(t, StatePending, e.State)

	_, err := svc.Get(ctx, "f1")
	assert.ErrorIs(t, err, ErrNotFound)
	for name, f := range map[string]ListFilter{
		"everything": {}, "its kind": {Kinds: []string{"fact"}}, "its status": {Statuses: []string{"in_review"}}, "its words": {Query: "total pence"}, "any of its words": {Query: "pence noon", AnyWord: true}, "readable": {Readable: true},
	} {
		found, _, err := svc.List(ctx, f)
		require.NoError(t, err)
		for _, s := range found {
			assert.NotEqual(t, "f1", s.AssetID, name)
		}
	}
	for name, f := range map[string]AboutFilter{
		"everything": {}, "waiting": {States: []State{StatePending}}, "every state": {States: []State{StateCurrent, StatePending, StateHistorical}}, "readable": {Readable: true},
	} {
		for _, asset := range []string{"t1", "db1"} {
			page, err := svc.About(ctx, asset, f)
			require.NoError(t, err)
			assert.NotContains(t, names(page.Entries), "total is in pence", name)
			assert.Equal(t, len(page.Entries), page.Total, "%s: the count does not give it away", name)
		}
	}
	counts, err := svc.Counts(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, counts.ByKind["fact"])

	list, total, err := svc.List(ctx, ListFilter{Suggested: true})
	require.NoError(t, err)
	require.Equal(t, 1, total)
	assert.Equal(t, "f1", list[0].AssetID)
	assert.True(t, list[0].Suggested)
	page, err := svc.About(ctx, "t1", AboutFilter{Suggested: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"total is in pence"}, names(page.Entries))
	assert.Equal(t, 1, page.Total)
}

// A suggestion that would replace a fact says nothing about it to whoever reads that fact.
func TestAFactDoesNotNameTheSuggestionThatWouldReplaceIt(t *testing.T) {
	svc, ctx, db := seed(t)
	fact(t, svc, db, "f0", "total is in pounds", LinkInput{TargetID: "t1"})
	addFact(t, db, "f1", "total is in pence", true)
	old, from := "f0", said
	from.Statement = "total is in pence"
	_, err := svc.Suggest(ctx, "f1", SaveInput{Status: "in_review", Supersedes: &old}, from, time.Now())
	require.NoError(t, err)
	e, err := svc.Get(ctx, "f0")
	require.NoError(t, err)
	assert.Equal(t, "active", e.Status)
	assert.Empty(t, e.SupersededBy)
}

func TestASuggestionHasToWait(t *testing.T) {
	svc, ctx, db := seed(t)
	addFact(t, db, "f1", "total is in pence", true)
	_, err := svc.Suggest(ctx, "f1", SaveInput{Status: "active"}, said, time.Now())
	assert.ErrorIs(t, err, ErrInvalid)
}

// The release before this one reads with these conditions, and finds no suggestion by them.
func TestTheReleaseBeforeFindsNoSuggestion(t *testing.T) {
	svc, _, db := seed(t)
	suggest(t, svc, db, "f1", "total is in pence")
	exec(t, db, `UPDATE assets SET is_stub = FALSE, tags = '{finance}' WHERE id = 'f1'`)
	assert.Equal(t, "0", text(t, db, `SELECT COUNT(*)::text FROM assets a LEFT JOIN knowledge_entries k ON k.asset_id = a.id WHERE lower(a.type) = 'fact' AND NOT a.is_stub`), "whatever is written to its asset")
	assert.Equal(t, "0", text(t, db, `SELECT COUNT(*)::text FROM knowledge_links l WHERE l.target_id = 't1' AND l.state_rank = ANY('{0,1,2}'::smallint[])`))
	assert.Equal(t, "0", text(t, db, `SELECT COUNT(*)::text FROM search_index WHERE entity_id = 'f1'`))
	assert.Equal(t, "0", text(t, db, `SELECT COUNT(*)::text FROM asset_tags WHERE asset_id = 'f1'`))
}

func TestAStubNobodySuggestedCanBecomeReal(t *testing.T) {
	_, _, db := seed(t)
	exec(t, db, `UPDATE assets SET is_stub = TRUE WHERE id = 't1'`)
	exec(t, db, `UPDATE assets SET is_stub = FALSE WHERE id = 't1'`)
	assert.Equal(t, "false", text(t, db, `SELECT is_stub::text FROM assets WHERE id = 't1'`))
}

func TestReadableLeavesOutWhatHasToBeLookedAt(t *testing.T) {
	svc, ctx, db := seed(t)
	for _, id := range []string{"good", "flagged", "failing", "ahead", "draft"} {
		fact(t, svc, db, id, id, LinkInput{TargetID: "t1"})
	}
	exec(t, db, `UPDATE knowledge_entries SET review_reason = 'orders changed' WHERE asset_id = 'flagged'`)
	exec(t, db, `INSERT INTO knowledge_checks (entry_id, statement, condition, selector_type, selector_value, state) VALUES
		('failing', 'x', 'matches_some', 'tag', 'x', 'false'), ('good', 'x', 'matches_some', 'tag', 'x', 'true'), ('good', 'x', 'matches_some', 'tag', 'x', 'unknown')`)
	exec(t, db, `UPDATE knowledge_entries SET effective_from = CURRENT_DATE + 1 WHERE asset_id = 'ahead'`)
	exec(t, db, `UPDATE knowledge_entries SET status = 'draft' WHERE asset_id = 'draft'`)

	found, total, err := svc.List(ctx, ListFilter{Readable: true})
	require.NoError(t, err)
	require.Equal(t, 1, total)
	assert.Equal(t, "good", found[0].AssetID)
	page, err := svc.About(ctx, "t1", AboutFilter{Readable: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"good"}, names(page.Entries))
	assert.Equal(t, 1, page.Total)

	due, _, err := svc.List(ctx, ListFilter{ReviewDue: true, Sort: "name"})
	require.NoError(t, err)
	require.Len(t, due, 2, "people find both among what is due a review")
	for _, d := range due {
		assert.True(t, d.ReviewDue)
		assert.Equal(t, d.AssetID == "failing", d.CheckFailing)
		assert.Equal(t, d.AssetID == "flagged", d.ReviewReason != "")
	}
	counts, err := svc.Counts(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, counts.ReviewDue)
}

func TestALinkMayNameOneColumn(t *testing.T) {
	svc, ctx, db := seed(t)
	exec(t, db, `UPDATE assets SET schema = '{"columns": "[{\"column_name\":\"total\",\"data_type\":\"integer\"},{\"column_name\":\"Status\",\"data_type\":\"text\"}]"}' WHERE id = 't1'`)
	column := func(name string) LinkInput { return LinkInput{TargetID: "t1", Field: &name} }
	e := fact(t, svc, db, "f1", "X means cancelled", column("status"))
	assert.Equal(t, "Status", e.Links[0].Field, "as the schema writes it")
	page, err := svc.About(ctx, "t1", AboutFilter{})
	require.NoError(t, err)
	assert.Equal(t, "Status", page.Entries[0].Field)

	save := func(l LinkInput) (*Entry, error) {
		return svc.Save(ctx, "f1", SaveInput{Status: "active", Links: &[]LinkInput{l}}, "Alice")
	}
	e, err = save(LinkInput{TargetID: "t1"})
	require.NoError(t, err)
	assert.Equal(t, "Status", e.Links[0].Field, "a caller that knows of no columns loses none")
	e, err = save(column("total"))
	require.NoError(t, err)
	assert.Equal(t, "total", e.Links[0].Field)
	links, err := svc.Links(ctx, "f1", "", "", 10)
	require.NoError(t, err)
	assert.Equal(t, "total", links.Links[0].Field)
	e, err = save(column(" "))
	require.NoError(t, err)
	assert.Empty(t, e.Links[0].Field)
	_, err = save(column("totals"))
	assert.ErrorIs(t, err, ErrInvalid)
}

func TestColumnNamed(t *testing.T) {
	schema := map[string]string{"columns": `[{"name":"Customer","type":"json"},{"name":"shipping.city","type":"text"}]`, "K": "TEXT"}
	for given, want := range map[string]string{"customer": "Customer", "customer.email": "Customer.email", "city": "shipping.city", "shipping.city": "shipping.city", "k": "K", "kk": "", "": "", "custom": ""} {
		got, ok := ColumnNamed(schema, given)
		assert.Equal(t, want, got, given)
		assert.Equal(t, want != "", ok, given)
	}
}
