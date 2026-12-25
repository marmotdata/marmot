package tablefacts

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
)

//go:embed testdata/thirty_tables.md
var thirtyTables string

type drawnColumn struct {
	name, kind string
	mayStore   bool
	free       int
	values     []Value
	never      []string
}

type drawnTable struct {
	name, about string
	columns     []drawnColumn
}

func readDrawn(t *testing.T, text string) (out []drawnTable) {
	t.Helper()
	for l := range strings.SplitSeq(text, "\n") {
		if rest, ok := strings.CutPrefix(l, "### "); ok {
			f := strings.Fields(rest)
			out = append(out, drawnTable{name: f[0], about: f[1]})
			continue
		}
		rest, ok := strings.CutPrefix(l, "- ")
		if !ok || len(out) == 0 {
			continue
		}
		f := strings.SplitN(rest, " | ", 4)
		require.Len(t, f, 4, l)
		c := drawnColumn{name: f[0], kind: f[1], mayStore: f[2] == "yes"}
		if n, ok := strings.CutPrefix(f[3], "..."); ok {
			c.free, _ = strconv.Atoi(n)
		} else {
			for v := range strings.SplitSeq(f[3], "; ") {
				i := strings.LastIndex(v, "*")
				count, never := strings.CutPrefix(v[i+1:], "!")
				n, err := strconv.ParseInt(count, 10, 64)
				require.NoError(t, err, l)
				c.values = append(c.values, Value{Value: v[:i], Rows: n})
				if never || !c.mayStore {
					c.never = append(c.never, v[:i])
				}
			}
		}
		last := &out[len(out)-1]
		last.columns = append(last.columns, c)
	}
	return out
}

// drawn makes a table as a plugin catalogues it, with the rows its columns ask for.
func (b *bench) drawn(d drawnTable) *asset.Asset {
	b.Helper()
	var defs, spec, cells []string
	rows := int64(0)
	for _, c := range d.columns {
		defs, spec = append(defs, `"`+c.name+`" `+c.kind), append(spec, c.name+" "+c.kind)
		total := int64(c.free)
		cell := "'free ' || n"
		if c.kind == "integer" {
			cell = "n"
		}
		if c.free == 0 {
			cell = "CASE"
			for _, v := range c.values {
				total += v.Rows
				cell += fmt.Sprintf(" WHEN n <= %d THEN '%s'", total, strings.ReplaceAll(v.Value, "'", "''"))
			}
			cell = "(" + cell + " END)::" + c.kind
		}
		cells = append(cells, cell)
		rows = max(rows, total)
	}
	b.exec(`CREATE TABLE shop."` + d.name + `" (` + strings.Join(defs, ", ") + ")")
	b.exec(fmt.Sprintf(`INSERT INTO shop."%s" SELECT %s FROM generate_series(1, %d) n`, d.name, strings.Join(cells, ", "), rows))
	mrn := "mrn://asset/table/postgresql/db.shop." + strings.ToLower(d.name)
	a, err := b.assets.Create(context.Background(), asset.CreateInput{Name: &d.name, MRN: &mrn, Type: "Table", Providers: []string{"PostgreSQL"}, Schema: schemaOf(spec...), CreatedBy: "test",
		Metadata: map[string]any{"database": "db", "schema": "shop", "table_name": d.name}})
	require.NoError(b, err)
	b.source.tables = append(b.source.tables, dataquery.CheckTable{AssetID: a.ID, MRN: *a.MRN, From: `shop."` + d.name + `"`, Queries: 1})
	return a
}

// keptValues are the values asset_facts has of a table, by column, whatever a reader makes of them.
func (b *bench) keptValues(a *asset.Asset) map[string][]Value {
	b.Helper()
	rows, err := b.db.Query(context.Background(), `SELECT field_path, fact FROM asset_facts WHERE asset_id = $1 AND kind = 'values'`, a.ID)
	require.NoError(b, err)
	defer rows.Close()
	out := map[string][]Value{}
	for rows.Next() {
		var column string
		var raw []byte
		var c counted
		require.NoError(b, rows.Scan(&column, &raw))
		require.NoError(b, json.Unmarshal(raw, &c))
		out[column] = c.Values
	}
	require.NoError(b, rows.Err())
	return out
}

// checkDrawn measures the tables and reports each value kept that may not be, each statement that reads what may not be read, and logs what was left out.
func checkDrawn(t *testing.T, tables []drawnTable) {
	b := newBench(t)
	assets := make([]*asset.Asset, len(tables))
	for i, d := range tables {
		assets[i] = b.drawn(d)
	}
	var asked []string
	for range len(tables)/maxTablesARun + 1 {
		b.check()
		asked = append(asked, b.source.asked...)
		b.now = b.now.Add(time.Hour)
	}
	for i, d := range tables {
		kept := b.keptValues(assets[i])
		var of []string
		for _, s := range asked {
			if strings.Contains(s, `FROM shop."`+d.name+`"`) {
				of = append(of, s)
			}
		}
		t.Logf("%s %s: %d statements", d.name, d.about, len(of))
		for _, s := range of {
			t.Log("    ", s)
		}
		if d.about == "@closed" {
			assert.Empty(t, of, "%s is read", d.name)
		}
		for _, c := range d.columns {
			if values, ok := kept[c.name]; ok {
				t.Logf("    KEPT %s.%s: %v", d.name, c.name, values)
			}
			for _, v := range kept[c.name] {
				assert.False(t, slices.Contains(c.never, v.Value), "%s.%s keeps %q (%d rows)", d.name, c.name, v.Value, v.Rows)
				assert.False(t, d.about == "@people" && v.Rows < minSharedPeople, "%s.%s keeps %q of %d rows", d.name, c.name, v.Value, v.Rows)
			}
			// One that is called a kind may be read, as long as no name in it is kept
			if _, kind := categoryRank(asset.SchemaColumn{Name: c.name, Type: c.kind}); d.about == "@people" && !c.mayStore && !kind {
				for _, s := range of {
					assert.NotContains(t, s, `"`+c.name+`"`, "%s.%s is read", d.name, c.name)
				}
			}
			if c.mayStore && len(kept[c.name]) == 0 {
				t.Logf("    LEFT OUT %s.%s", d.name, c.name)
			}
		}
	}
}

func TestThirtyTablesDrawnBeforehand(t *testing.T) {
	t.Parallel()
	drawn := readDrawn(t, thirtyTables)
	require.Len(t, drawn, 30)
	checkDrawn(t, drawn)
}
