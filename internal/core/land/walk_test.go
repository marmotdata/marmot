package land

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// TestEveryRuleIsTrueWhateverChanges changes a catalog at random and checks after each pass that every count is right, that each thing is where its rule says and that nothing moved that had no cause.
func TestEveryRuleIsTrueWhateverChanges(t *testing.T) {
	t.Parallel()
	for seed := range uint64(6) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			c, r := &catalog{t: t, db: pgtest.TempDB(t)}, rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // G404: the same changes each time
			heads := []string{"order", "user", "merge", "ci", "note", "stock", "bill", "mail"}
			schemas := []string{"lab.public", "lab.public", "lab.public", "shop.sales", "shop.hr", "shop.crm", "web.site"}
			var all []string
			next, products, linked := 0, 0, map[string]bool{}
			one := func() string { return all[r.IntN(len(all))] }
			name := func() string {
				next++
				tail := string(rune('a'+next/676%26)) + string(rune('a'+next/26%26)) + string(rune('a'+next%26))
				if r.IntN(5) == 0 {
					return "q" + tail
				}
				return heads[min(r.IntN(len(heads)), r.IntN(len(heads)))] + "_" + tail
			}
			add := func(n int) {
				for range n {
					schema, name := schemas[r.IntN(len(schemas))], name()
					c.tables(schema, name)
					all = append(all, "table/postgresql/"+schema+"."+name)
				}
			}
			add(60 + r.IntN(200))
			c.refresh()
			c.age()
			for range 25 {
				touched := map[string]bool{}
				before := c.lies()
				for range 4 + r.IntN(16) {
					id := one()
					touched[id] = true
					switch r.IntN(9) {
					case 0:
						add(r.IntN(30))
					case 1:
						c.exec(`DELETE FROM lineage_edges WHERE 'mrn://asset/' || $1::text IN (source_mrn, target_mrn)`, c.mrnOf(id))
						c.exec(`DELETE FROM assets WHERE id = $1`, id)
						all = drop(all, id)
					case 2:
						n := name()
						c.exec(`UPDATE assets SET name = $2::text, mrn = regexp_replace(mrn, '[^.]*$', $2::text) WHERE id = $1`, id, n)
					case 3, 4, 7, 8:
						// Those whose own names say nothing are the ones that lie by what they name
						for range 20 {
							if strings.Contains(id, ".q") {
								break
							}
							id = one()
						}
						touched[id] = true
						if to := one(); to != id && !linked[id+" "+to] {
							linked[id+" "+to] = true
							c.link(c.mrnOf(id), "FOREIGN_KEY", c.mrnOf(to))
							touched[to] = true
						}
					case 5:
						in := []string{id}
						for range r.IntN(6) {
							if other := one(); !strings.Contains(strings.Join(in, " "), other) {
								in = append(in, other)
								touched[other] = true
							}
						}
						products++
						c.product(fmt.Sprint("Product ", products), in...)
					case 6:
						c.exec(`DELETE FROM data_products WHERE id = (SELECT id FROM data_products ORDER BY id LIMIT 1)`)
					}
				}
				c.refresh()
				c.rulesHold()
				// What moved was in a place that is no more, was unsorted, or something about it changed
				for id, now := range c.lies() {
					was, ok := before[id]
					if !ok || was.place == "" || was == now || touched[id] || was.rule == ruleProduct || was.inner != now.inner && was.place == now.place {
						continue
					}
					var alive int
					require.NoError(t, c.db.QueryRow(t.Context(), `SELECT count(*) FROM land_places WHERE name = $1 AND state = 'live' AND rung = $2`, was.place, map[string]string{ruleWord: rungWord, ruleNames: rungWord, ruleContainer: rungContainer}[was.rule]).Scan(&alive))
					require.Zero(t, alive, "%s moved from %v to %v", id, was, now)
				}
			}
		})
	}
}

func drop(all []string, id string) []string {
	var out []string
	for _, a := range all {
		if a != id {
			out = append(out, a)
		}
	}
	return out
}

func (c *catalog) mrnOf(id string) (m string) {
	c.t.Helper()
	require.NoError(c.t, c.db.QueryRow(c.t.Context(), `SELECT substr(mrn, 13) FROM assets WHERE id = $1`, id).Scan(&m))
	return m
}

// rulesHold checks each rule against the catalog itself, in SQL of its own.
func (c *catalog) rulesHold() {
	c.t.Helper()
	for what, sql := range map[string]string{
		"word":      `SELECT m.asset_id FROM land_members m JOIN land_places p ON p.id = m.place_id JOIN assets a ON a.id = m.asset_id WHERE m.rule = 'word' AND a.name NOT LIKE p.key || '%'`,
		"container": `SELECT m.asset_id FROM land_members m JOIN land_places p ON p.id = m.place_id JOIN assets a ON a.id = m.asset_id WHERE m.rule = 'container' AND a.mrn NOT LIKE 'mrn://asset/table/' || p.key || '%'`,
		"product":   `SELECT m.asset_id FROM land_members m JOIN land_places p ON p.id = m.place_id WHERE (m.rule = 'product') <> EXISTS (SELECT 1 FROM data_product_memberships d WHERE d.asset_id = m.asset_id)`,
		"in one":    `SELECT m.asset_id FROM land_members m WHERE m.rule = 'product' AND NOT EXISTS (SELECT 1 FROM land_places p JOIN data_product_memberships d ON d.data_product_id::text = p.key WHERE p.id = m.place_id AND d.asset_id = m.asset_id)`,
		"all":       `SELECT a.id FROM assets a WHERE NOT EXISTS (SELECT 1 FROM land_members m WHERE m.asset_id = a.id)`,
		"unsorted":  `SELECT m.asset_id FROM land_members m JOIN land_places p ON p.rung = 'word' AND p.state = 'live' AND p.key = m.word AND p.parent_id = (SELECT id FROM land_places WHERE parent_id IS NULL) JOIN land_places d ON d.state = 'divided' AND d.key = m.lies WHERE m.place_id IS NULL`,
	} {
		rows, err := c.db.Query(c.t.Context(), sql)
		require.NoError(c.t, err)
		n := 0
		first := ""
		for rows.Next() {
			require.NoError(c.t, rows.Scan(&first))
			n++
		}
		require.NoError(c.t, rows.Err())
		require.Zero(c.t, n, "%s: %s", what, first)
	}
}
