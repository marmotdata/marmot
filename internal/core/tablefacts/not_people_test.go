package tablefacts

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

func (b *bench) notPeople(a *asset.Asset) {
	b.Helper()
	a, err := b.assets.Get(context.Background(), a.ID)
	require.NoError(b, err)
	said, thought, err := b.reader.NotPeople(context.Background(), a, "Ana")
	require.NoError(b, err)
	require.True(b, thought)
	require.NoError(b, b.marks.SayNotPeople(context.Background(), a.ID, said))
}

// open reports whether a model may have what a query read of a table.
func (b *bench) open(a *asset.Asset, statement string, columns ...string) bool {
	judge := sensitivity.NewClassifier(sensitivity.NewLookup(b.assets, b.marks, nil))
	return judge.Classify(context.Background(), sensitivity.Origin{Kind: sensitivity.Rows, MRNs: []string{*a.MRN}, Statement: statement, Columns: columns}).Class == sensitivity.Clean
}

func TestATableSaidNotToBeAboutPeopleIsLikeAnyOther(t *testing.T) {
	b := newBench(t)
	agents := b.table("user_agents", "id integer!", "family text", "status text", "email text", "seen_at timestamp")
	b.exec(`INSERT INTO shop.user_agents SELECT n, 'Firefox', 'live', 'a@b.example', CASE WHEN n > 90 THEN now() END FROM generate_series(1, 200) n`)
	b.check()
	require.Contains(t, b.facts(agents), "status")
	require.NotContains(t, b.facts(agents), "seen_at")
	assert.False(t, b.open(agents, "SELECT family FROM shop.user_agents", "family"))
	left := b.page(agents).People
	require.NotNil(t, left)
	assert.Contains(t, left.Columns, "seen_at")
	assert.NotContains(t, left.Columns, "status", "it is counted")
	assert.NotContains(t, left.Columns, "email", "its own name holds it")
	assert.Equal(t, []string{"email"}, left.Signs)
	assert.True(t, left.RowsHeld)

	b.notPeople(agents)
	assert.True(t, b.open(agents, "SELECT family FROM shop.user_agents", "family"))
	assert.False(t, b.open(agents, "SELECT email FROM shop.user_agents", "email"))
	assert.False(t, b.open(agents, "SELECT * FROM shop.user_agents", "id", "family", "status", "email", "seen_at"))
	b.now = b.now.Add(time.Minute)
	b.check()
	assert.Contains(t, b.facts(agents), "seen_at", "the next run counts it, however soon")
	assert.NotContains(t, b.facts(agents), "email")
	said := b.page(agents)
	require.NotNil(t, said.People)
	assert.Equal(t, "Ana", said.People.NotBy)
	assert.Empty(t, said.People.Columns)
	assert.Empty(t, said.TurnedOff, "it is no line")
	assert.ErrorIs(t, b.reader.TurnOn(context.Background(), agents, allBut(), "not about people"), ErrNoLine, "whoever may turn a line on may not take this back")
	assert.NotNil(t, b.page(agents).People)

	// A mark somebody sets goes first
	b.exec(`UPDATE assets SET tags = '{pii}' WHERE id = $1`, agents.ID)
	assert.False(t, b.open(agents, "SELECT family FROM shop.user_agents", "family"))
	assert.Empty(t, b.facts(agents))
	b.exec(`UPDATE assets SET tags = '{}' WHERE id = $1`, agents.ID)
	assert.True(t, b.open(agents, "SELECT family FROM shop.user_agents", "family"))

	require.NoError(t, b.marks.TakeBackNotPeople(context.Background(), agents.ID))
	assert.False(t, b.open(agents, "SELECT family FROM shop.user_agents", "family"))
	assert.NotContains(t, b.facts(agents), "seen_at")
}

func TestThatATableIsNotAboutPeopleEndsWithItsReason(t *testing.T) {
	b := newBench(t)
	for name, change := range map[string]string{
		"a new column that speaks of people": `UPDATE assets SET schema = jsonb_build_object('columns', '[{"column_name":"family","data_type":"text"},{"column_name":"first_name","data_type":"text"}]'::text) WHERE id = $1`,
		"another name":                       `UPDATE assets SET name = 'customers' WHERE id = $1`,
	} {
		t.Run(name, func(t *testing.T) {
			table := map[string]string{"another name": "user_agents"}[name]
			if table == "" {
				table = "user_devices"
			}
			a := b.table(table, "family text")
			b.notPeople(a)
			read := "SELECT family FROM shop." + table
			require.True(t, b.open(a, read, "family"))
			b.exec(`UPDATE assets SET schema = jsonb_build_object('columns', '[{"column_name":"family","data_type":"text"},{"column_name":"version","data_type":"text"}]'::text) WHERE id = $1`, a.ID)
			assert.True(t, b.open(a, read, "family"), "a column that says nothing of people changes nothing")
			b.exec(change, a.ID)
			assert.False(t, b.open(a, read, "family"))
		})
	}
}

func TestWhatIsSaidOfATableHoldsForItsPartitions(t *testing.T) {
	b := newBench(t)
	whole := b.table("user_agents", "family text")
	part := b.table("user_agents_2026", "family text")
	b.exec(`UPDATE assets SET metadata = '{"partition_key":"family"}' WHERE id = $1`, whole.ID)
	b.exec(`INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES ('11111111-1111-4111-8111-111111111111', now(), 'T', '{}')`)
	b.exec(`INSERT INTO lineage_edges (source_mrn, target_mrn, type, event_id) VALUES ($1, $2, 'CONTAINS', '11111111-1111-4111-8111-111111111111')`, *whole.MRN, *part.MRN)
	read := "SELECT family FROM shop.user_agents_2026"
	require.False(t, b.open(part, read, "family"))
	b.notPeople(whole)
	assert.True(t, b.open(part, read, "family"))
	from := b.page(part).People
	require.NotNil(t, from)
	assert.Equal(t, "user_agents", from.Table, "it is taken back where it was said")
	assert.Equal(t, "Ana", from.NotBy)
	// Whoever may edit assets can put another table there
	b.exec(`UPDATE assets SET schema = jsonb_build_object('columns', '[{"column_name":"family","data_type":"text"},{"column_name":"ward","data_type":"text"}]'::text) WHERE id = $1`, part.ID)
	assert.False(t, b.open(part, read, "family"), "a partition has the columns of its table")
	said, err := b.marks.SaidNotPeople(context.Background(), []string{whole.ID, part.ID})
	require.NoError(t, err)
	assert.False(t, said[whole.ID].OfTable)
	assert.True(t, said[part.ID].OfTable)
	assert.Equal(t, assetdetail.NotPeople{Name: "user_agents", Signs: []string{}, By: "Ana", At: said[whole.ID].At}, said[whole.ID])
}

// Whoever may make pipelines may give one any name, that of what presses are kept under too.
func TestWhatIsSaidOfATableIsNoPipelinesToDelete(t *testing.T) {
	b := newBench(t)
	a := b.table("user_agents", "family text")
	b.notPeople(a)
	require.NoError(t, b.reader.store.forgetSource(context.Background(), "not about people"))
	require.NoError(t, b.reader.store.save(context.Background(), "not about people", a.ID, true))
	assert.True(t, b.open(a, "SELECT family FROM shop.user_agents", "family"))
}

// What closes a table after it was counted is told as before it ever was.
func TestATableThatIsHeldAfterItWasCountedSaysSo(t *testing.T) {
	b := newBench(t)
	columns := func(later string) string {
		return `UPDATE assets SET tags = '{}', schema = jsonb_build_object('columns', '[{"column_name":"ward","data_type":"text"},{"column_name":"status","data_type":"text"}` + later + `]'::text) WHERE id = $1`
	}
	a := b.table("patients", "ward text", "status text")
	b.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT $1, id FROM ingestion_schedules WHERE name = 'shop'`, a.ID)
	b.exec(`INSERT INTO shop.patients SELECT 'A', 'open' FROM generate_series(1, 100)`)
	b.exec(columns(""), a.ID)
	held := func(why string) *People {
		t.Helper()
		k := b.page(a)
		require.NotNil(t, k.Uncounted, why)
		assert.Equal(t, whySensitive, k.Uncounted.Why, why)
		return k.People
	}
	for why, c := range map[string]struct {
		change func()
		button bool
	}{
		"taken back":        {func() { require.NoError(t, b.marks.TakeBackNotPeople(context.Background(), a.ID)) }, true},
		"a column of names": {func() { b.exec(columns(`,{"column_name":"first_name","data_type":"text"}`), a.ID) }, true},
		"a tag":             {func() { b.exec(`UPDATE assets SET tags = '{pii}' WHERE id = $1`, a.ID) }, false},
	} {
		require.NotNil(t, held("before"))
		b.notPeople(a)
		b.now = b.now.Add(time.Minute)
		b.check()
		require.Contains(t, b.facts(a), "status")
		require.Nil(t, b.page(a).Uncounted)
		c.change()
		left := held(why)
		assert.Equal(t, c.button, left != nil && len(left.Columns) > 0, why)
		b.exec(columns(""), a.ID)
		require.NoError(t, b.marks.TakeBackNotPeople(context.Background(), a.ID))
	}
}

// Models may read the rows of a table whose name only closes its counts, and the page may not say otherwise.
func TestThePageKnowsWhetherRowsAreHeld(t *testing.T) {
	b := newBench(t)
	a := b.table("medical_records", "ward text", "status text", "amount numeric")
	b.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT $1, id FROM ingestion_schedules WHERE name = 'shop'`, a.ID)
	b.exec(`INSERT INTO shop.medical_records SELECT 'A', 'open', 1 FROM generate_series(1, 100)`)
	b.check()
	assert.True(t, b.open(a, "SELECT ward FROM shop.medical_records", "ward"))
	left := b.page(a).People
	require.NotNil(t, left)
	assert.False(t, left.RowsHeld)
}

func TestANameThatComesLaterEndsIt(t *testing.T) {
	b := newBench(t)
	a := b.table("user_devices", "username text", "kind text")
	b.notPeople(a)
	require.Equal(t, "Ana", b.page(a).People.NotBy)
	for _, later := range []string{"name", "display_name", "nickname", "gender", "contact", "birthplace"} {
		b.exec(`UPDATE assets SET schema = jsonb_build_object('columns', $2::text) WHERE id = $1`, a.ID, `[{"column_name":"username","data_type":"text"},{"column_name":"`+later+`","data_type":"text"}]`)
		assert.Nil(t, b.page(a).People, later)
	}
}

// Plugins repeat the name of a table in the description they make up for one that has none.
func TestATableHeldForItsNameAloneIsLiftedToo(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"medical_devices", "password_rules"} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			a, part := b.table(name, "maker text", "status text"), b.table(name+"_2026", "maker text", "status text")
			b.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT $1, id FROM ingestion_schedules WHERE name = 'shop'`, a.ID)
			b.exec(`INSERT INTO shop.` + name + ` SELECT 'Acme', 'open' FROM generate_series(1, 100)`)
			b.exec(`UPDATE assets SET description = 'PostgreSQL table shop.' || name || ' in database shop' WHERE id = ANY($1)`, []string{a.ID, part.ID})
			b.exec(`UPDATE assets SET metadata = '{"partition_key":"maker"}' WHERE id = $1`, a.ID)
			b.exec(`INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES ('11111111-1111-4111-8111-111111111111', now(), 'T', '{}')`)
			b.exec(`INSERT INTO lineage_edges (source_mrn, target_mrn, type, event_id) VALUES ($1, $2, 'CONTAINS', '11111111-1111-4111-8111-111111111111')`, *a.MRN, *part.MRN)
			read := "SELECT maker FROM shop." + name
			b.check()
			assert.Empty(t, b.facts(a))
			assert.False(t, b.open(a, read, "maker"))
			left := b.page(a).People
			require.NotNil(t, left)
			assert.Equal(t, []string{"maker", "status"}, left.Columns)
			assert.True(t, left.RowsHeld)

			b.notPeople(a)
			assert.True(t, b.open(a, read, "maker"))
			assert.True(t, b.open(part, read+"_2026", "maker"))
			b.now = b.now.Add(time.Minute)
			b.check()
			assert.Contains(t, b.facts(a), "status")

			// A partition that comes later, or is put there by hand, has a name nobody was shown
			b.exec(`UPDATE assets SET name = 'salaries', description = 'PostgreSQL table shop.salaries in database shop' WHERE id = $1`, part.ID)
			assert.False(t, b.open(part, read+"_2026", "maker"))
			assert.Empty(t, b.facts(a))
			b.exec(`UPDATE assets SET name = $2, description = 'PostgreSQL table shop.' || $2 || ' in database shop' WHERE id = $1`, part.ID, name+"_2026")
			assert.True(t, b.open(part, read+"_2026", "maker"))

			b.exec(`UPDATE assets SET user_description = 'Confidential' WHERE id = $1`, part.ID)
			assert.False(t, b.open(part, read+"_2026", "maker"))
			assert.Empty(t, b.facts(a), "what is said of a partition holds its table")
			b.exec(`UPDATE assets SET user_description = NULL WHERE id = $1`, part.ID)
			b.exec(`UPDATE assets SET user_description = 'The medical history of patients' WHERE id = $1`, a.ID)
			assert.False(t, b.open(a, read, "maker"))
			b.exec(`UPDATE assets SET user_description = NULL WHERE id = $1`, a.ID)
			assert.True(t, b.open(a, read, "maker"))

			require.NoError(t, b.marks.TakeBackNotPeople(ctx, a.ID))
			assert.False(t, b.open(a, read, "maker"))
			assert.Empty(t, b.facts(a))
		})
	}
}
