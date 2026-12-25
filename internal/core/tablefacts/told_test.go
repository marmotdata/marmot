package tablefacts

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
)

func wrongKey(to string, columns ...any) map[string]any {
	return map[string]any{"columns": columns, "referenced_table": to, "source": "dbt", "tested": "2026-12-01"}
}

func TestAJoinIsFoundWhereAWrongTestWasTurnedOff(t *testing.T) {
	b := newJoinBench(t)
	b.say(b.orders, map[string]any{"schema": "shop", "foreign_keys": []any{wrongKey("shop.shops", "customer_id")}})
	b.check()
	assert.Empty(t, b.told()["customer_id"].Table)
	require.NoError(t, b.turnOff(b.orders, b.page(b.orders).References[0].ID))
	for range 5 {
		b.next(24 * time.Hour)
	}
	assert.Equal(t, "shop.customers", b.told()["customer_id"].Table)

	b.say(b.orders, map[string]any{"schema": "shop", "foreign_keys": []any{wrongKey("shop.customers", "customer_id")}})
	require.NoError(t, b.turnOff(b.orders, b.page(b.orders).References[0].ID))
	b.next(24 * time.Hour)
	assert.Empty(t, b.told()["customer_id"].Table, "somebody said that this one is wrong")
}

func TestATestOfAColumnThatIsGoneIsNotTold(t *testing.T) {
	b := newBench(t)
	lines := b.table("lines", "customer_id integer", "region text")
	a := b.say(lines, map[string]any{"foreign_keys": []any{wrongKey("shop.clients", "customer_id", "region")}})
	require.NoError(t, b.turnOff(lines, b.page(lines).References[0].ID))
	a.Schema = map[string]string{"columns": `[{"column_name":"customer_id","data_type":"integer"}]`}
	told, err := b.reader.Told(t.Context(), a)
	require.NoError(t, err)
	assert.NotContains(t, told[0].Metadata, foreignList)
	assert.Same(t, a, b.reader.ForAssistant(t.Context(), a)[0])
	assert.NotContains(t, b.reader.ForAssistant(origin.WithAssistant(t.Context()), a)[0].Metadata, foreignList)

	upper, _ := foreignTest(nil, asset.ForeignKey{Columns: []string{"ID"}, ReferencedTable: "t", TestedBy: "dbt"})
	lower, _ := foreignTest(nil, asset.ForeignKey{Columns: []string{"id"}, ReferencedTable: "T", TestedBy: "dbt"})
	assert.Equal(t, lower.id, upper.id)
}

func TestTheRightTableIsFoundBesideACopyThatATestNamedWrongly(t *testing.T) {
	for _, old := range []string{"customers_old", "old_customers", "customer", "stg_customers"} {
		b := newJoinBench(t)
		b.joinTable(old, "id integer!", "town text")
		b.exec(`INSERT INTO shop.` + old + ` SELECT id, town FROM shop.customers ORDER BY id LIMIT 60`)
		b.say(b.orders, map[string]any{"schema": "shop", "foreign_keys": []any{wrongKey("shop."+old, "customer_id")}})
		b.check()
		require.NoError(t, b.turnOff(b.orders, b.page(b.orders).References[0].ID))
		for range 4 {
			b.next(24 * time.Hour)
		}
		assert.Equal(t, "shop.customers", b.told()["customer_id"].Table, old)
	}
}

func TestAJoinSaidWronglyIsKnownHoweverItsTableIsWritten(t *testing.T) {
	table := func(schema, name string) *known {
		mrn := "mrn://asset/table/postgresql/db." + schema + "." + strings.ReplaceAll(name, " ", "-")
		return &known{Asset: &asset.Asset{Name: &name, MRN: &mrn, Metadata: map[string]any{"schema": schema}}}
	}
	from := table("shop", "orders")
	for name, c := range map[string]struct {
		to   *known
		same bool
	}{
		"shop.customers":         {table("shop", "customers"), true},
		"db.Shop.CUSTOMERS":      {table("shop", "customers"), true},
		"customers":              {table("shop", "customers"), true},
		"shop.my customers":      {table("shop", "my customers"), true},
		"shop.my.customers":      {table("shop", "my.customers"), true},
		"db.shop.my customers":   {table("shop", "my customers"), true},
		"archive.shop.customers": {table("shop", "customers"), false},
		"archive.customers":      {table("shop", "customers"), false},
		"old_customers":          {table("shop", "customers"), false},
		"Customers":              {table("archive", "customers"), false},
	} {
		assert.Equal(t, c.same, from.names(name, c.to), name)
	}
}

func TestAUniqueTestThatWasTurnedOffStaysOffWithoutItsColumn(t *testing.T) {
	b := newBench(t)
	keys := func(columns ...any) map[string]any {
		return map[string]any{testedList: []any{map[string]any{"columns": columns, "source": "dbt", "tested": "2026-12-01"}}}
	}
	read := func(id string) map[string]any {
		a, err := b.assets.Get(t.Context(), id)
		require.NoError(t, err)
		gone, cancel := context.WithCancel(origin.WithAssistant(t.Context()))
		cancel()
		assert.NotContains(t, b.reader.ForAssistant(gone, a)[0].Metadata, testedList, "nobody knows what was turned off")
		return b.reader.ForAssistant(origin.WithAssistant(t.Context()), a)[0].Metadata
	}
	off := func(a *asset.Asset) {
		told, err := b.reader.Tested(t.Context(), a)
		require.NoError(t, err)
		require.NoError(t, b.turnOff(a, told[0].ID))
	}
	lines, bare := b.table("lines", "a integer", "b text"), b.table("bare", "a integer")
	off(b.say(lines, keys("a", "b")))
	b.exec(`UPDATE assets SET schema = $2 WHERE id = $1`, lines.ID, schemaOf("a integer"))
	assert.NotContains(t, read(lines.ID), testedList)
	b.exec(`UPDATE assets SET schema = '{}' WHERE id = $1`, bare.ID)
	off(b.say(bare, keys("a")))
	b.say(bare, keys("A"))
	assert.NotContains(t, read(bare.ID), testedList)
}

func (b *joinBench) refuse(to string) {
	b.say(b.orders, map[string]any{"schema": "shop", "foreign_keys": []any{wrongKey(to, "customer_id")}})
	require.NoError(b, b.turnOff(b.orders, b.page(b.orders).References[0].ID))
}

func TestATableThatWasTurnedDownStandsInNoOthersWay(t *testing.T) {
	const part = `INSERT INTO shop.customer SELECT id, town FROM shop.customers ORDER BY id LIMIT 60`
	for name, more := range map[string]string{"repeats": part, "a null": `INSERT INTO shop.customer VALUES (NULL, 'x')`, "empty": `TRUNCATE shop.customer`} {
		b := newJoinBench(t)
		b.joinTable("customer", "id integer", "town text")
		b.exec(part)
		b.exec(more)
		b.refuse("shop.customer")
		b.next(24 * time.Hour)
		assert.Equal(t, "shop.customers", b.told()["customer_id"].Table, name)
	}
	b := newJoinBench(t)
	b.refuse("archive.shop.customers")
	b.next(24 * time.Hour)
	assert.Equal(t, "shop.customers", b.told()["customer_id"].Table, "the one here is another")
}

func TestARefusalBetweenTwoRunsHelpsAtTheNext(t *testing.T) {
	b := newJoinBench(t)
	b.joinTable("customer", "id integer!", "town text")
	b.exec(`INSERT INTO shop.customer SELECT id, town FROM shop.customers`)
	for i := range b.source.tables {
		b.source.tables[i].Queries = 0
	}
	b.check()
	b.refuse("shop.customer")
	for range 2 {
		b.next(24 * time.Hour)
	}
	assert.Equal(t, "shop.customers", b.told()["customer_id"].Table)
}

func TestAJoinStaysOffOnceItsTestIsGone(t *testing.T) {
	b := newJoinBench(t)
	b.refuse("shop.customers")
	line := b.page(b.orders).TurnedOff[0].ID
	b.say(b.orders, map[string]any{"schema": "shop"})
	for range 2 {
		b.next(24 * time.Hour)
	}
	assert.Empty(t, b.told()["customer_id"].Table)
	a, err := b.assets.Get(t.Context(), b.orders.ID)
	require.NoError(t, err)
	require.NoError(t, b.reader.TurnOn(t.Context(), a, allBut(), line))
	assert.Equal(t, "shop.customers", b.told()["customer_id"].Table)
}

func TestARefusalSettlesNothingElsewhere(t *testing.T) {
	key := func(to string) map[string]any {
		k := wrongKey("shop."+to, "id")
		k["referenced_columns"] = []any{"id"}
		return k
	}
	for from, to := range map[string]string{"accounts": "members", "members": "accounts"} {
		b := newJoinBench(t)
		tables := map[string]*asset.Asset{"members": b.joinTable("members", "id uuid!"), "accounts": b.joinTable("accounts", "id uuid!")}
		files := b.joinTable("files", "id integer!", "uploader uuid")
		b.exec(`INSERT INTO shop.members SELECT gen_random_uuid() FROM generate_series(1, 200)`)
		b.exec(`INSERT INTO shop.accounts SELECT id FROM shop.members`)
		b.exec(`INSERT INTO shop.files SELECT row_number() OVER (), id FROM shop.accounts, generate_series(1, 3)`)
		b.say(tables[from], map[string]any{"schema": "shop", "foreign_keys": []any{key(to)}})
		require.NoError(t, b.turnOff(tables[from], b.page(tables[from]).References[0].ID))
		b.orders = files
		for range 2 {
			b.next(24 * time.Hour)
		}
		assert.Empty(t, b.told()["uploader"].Table, "both fit, whatever is said of the two")

		wrong := key(to)
		wrong["columns"] = []any{"uploader"}
		b.say(files, map[string]any{"schema": "shop", "foreign_keys": []any{wrong}})
		require.NoError(t, b.turnOff(files, b.page(files).References[0].ID))
		for range 2 {
			b.next(24 * time.Hour)
		}
		assert.Equal(t, "shop."+from, b.told()["uploader"].Table, "the other is all that is left")
	}
}
