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
	assert.Nil(t, b.page(part).People, "it is taken back where it was said")
	said, err := b.marks.SaidNotPeople(context.Background(), []string{whole.ID, part.ID})
	require.NoError(t, err)
	assert.False(t, said[whole.ID].OfTable)
	assert.True(t, said[part.ID].OfTable)
	assert.Equal(t, assetdetail.NotPeople{Name: "user_agents", Signs: []string{}, By: "Ana", At: said[whole.ID].At}, said[whole.ID])
}
