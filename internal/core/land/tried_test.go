package land

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
)

func TestTheAssetOfAnAgentOfMarmotIsNoThing(t *testing.T) {
	c := newCatalog(t)
	shop(c)
	agent := asset.MarmotAgentMRN("0b7f")
	c.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT 'agent' || n, 'Watcher', $1::text || CASE n WHEN 1 THEN '' ELSE n::text END, 'Agent', '{Marmot}', 'agents' FROM generate_series(1, 5) n`, agent)
	c.product("Sales", append([]string{"agent1", "agent2"}, numbered(3, "table/postgresql/shop.sales.t%s")...)...)
	c.refresh()
	for id := range c.lies() {
		assert.NotContains(t, id, "agent")
	}
	assert.Equal(t, 3, sizes(c.overview().Places)["Sales"])
}

// state is all that is stored of the land.
func (c *catalog) state() string {
	c.t.Helper()
	var s string
	require.NoError(c.t, c.db.QueryRow(context.Background(), `SELECT (SELECT COALESCE(string_agg(p::text, E'\n' ORDER BY p.id), '') FROM land_places p) || (SELECT COALESCE(string_agg(m::text, E'\n' ORDER BY m.asset_id), '') FROM land_members m) || (SELECT count(*) FROM land_changed)`).Scan(&s))
	return s
}

func TestServersThatPlaceAtTheSameTimeWhileTheCatalogFills(t *testing.T) {
	c := newCatalog(t)
	schemas := []string{"sales", "hr", "crm", "web", "stock", "bills"}
	var servers, writers sync.WaitGroup
	done := make(chan struct{})
	for range 4 {
		servers.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
					// One that began before another ended may have to try again
					_ = Refresh(t.Context(), c.db)
				}
			}
		})
	}
	for i, schema := range schemas {
		writers.Go(func() {
			for n := range 8 {
				_, err := c.db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT 'mrn' || $1::text || n, 't' || n, 'mrn://asset/table/postgresql/shop.' || $1::text || '.t' || n, 'Table', '{PostgreSQL}', 'test' FROM generate_series($2::int, $2::int + 19) n`, schema, n*20)
				assert.NoError(t, err)
				time.Sleep(time.Duration(i) * time.Millisecond)
			}
		})
	}
	writers.Wait()
	before := c.ids()
	close(done)
	servers.Wait()
	c.refresh()
	for _, schema := range schemas {
		assert.Equal(t, 160, sizes(c.overview().Places)[schema], schema)
		if id := before[schema]; id != "" {
			assert.Equal(t, id, c.ids()[schema], "a place keeps its id")
		}
	}
}

func TestAPassThatIsKilledLeavesTheLandAsItWas(t *testing.T) {
	c := newCatalog(t)
	c.tables("shop.sales", numbered(300, "t%s")...)
	kill := func(after time.Duration) (ended bool) {
		ctx, cancel := context.WithTimeout(t.Context(), after)
		defer cancel()
		was := c.state()
		if err := Refresh(ctx, c.db); err != nil {
			// A refresh is one transaction or a few, and each leaves a land that is right
			if c.state() != was {
				c.sound()
			}
			return false
		}
		// The database may still be at the pass before, which the next then leaves it to
		var left int
		require.NoError(t, c.db.QueryRow(t.Context(), `SELECT count(*) FROM land_changed`).Scan(&left))
		return left == 0
	}
	killed := 0
	for ms := 1; !kill(time.Duration(ms) * time.Millisecond); ms += 1 + ms/8 {
		killed++
	}
	c.sound()
	for i := range 3 {
		for s := range 4 {
			c.tables(fmt.Sprintf("shop.s%d", s), numbered(70, fmt.Sprintf("n%d%%s", i))...)
		}
		c.exec(`DELETE FROM assets WHERE id LIKE 'table/postgresql/shop.sales.%' AND id < $1`, fmt.Sprintf("table/postgresql/shop.sales.t%c", 'b'+i))
		for ms := 1; !kill(time.Duration(ms) * time.Millisecond); ms += 1 + ms/8 {
			killed++
		}
		c.sound()
	}
	assert.Greater(t, killed, 8, "it was killed in the middle now and then")
}

func TestLongAndOddNames(t *testing.T) {
	c := newCatalog(t)
	long := strings.Repeat("Very long folder name ", 9)
	odd := "One\nTwo\u202e\u200b [x](http://e.x) `y`"
	for _, folder := range []string{long + "a", long + "b", odd, "Plain"} {
		for _, d := range numbered(12, "%s") {
			c.add("Dashboard", "Grafana", clean(folder+"/"+d), folder+"/"+d)
		}
	}
	c.product(strings.Repeat("ü", 200), numbered(4, "dashboard/grafana/plain-%s")...)
	c.refresh()
	c.exec(`UPDATE data_products SET name = $1`, strings.Repeat("ß", 90)+"\n\n")
	c.refresh()
	o := c.overview()
	require.Len(t, o.Places, 5)
	names := map[string]bool{}
	for _, p := range o.Places {
		assert.LessOrEqual(t, len([]rune(p.Name)), 80, p.Name)
		assert.Equal(t, p.Name, shownName(p.Name))
		assert.NotContains(t, p.Name, "\n")
		assert.False(t, names[p.Name], p.Name)
		names[p.Name] = true
	}
}

// TestWhatIsHiddenMightAsWellNotBeThere hides things of catalogs made at random, takes the same things away, and asks for the same bytes both times: names, counts, order, addresses and errors.
func TestWhatIsHiddenMightAsWellNotBeThere(t *testing.T) {
	t.Parallel()
	for seed := range uint64(12) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			c, r := newCatalogIn(t), rand.New(rand.NewPCG(seed, 7)) //nolint:gosec // G404: the same catalogs each time
			var all []string
			heads := []string{"order", "user", "merge", "ci", "note", "q"}
			for i, w := range numbered(150+r.IntN(250), "%s") {
				switch i % 5 {
				case 0, 1:
					ns := []string{"auth", "media", "store", "web", "ops"}[r.IntN(5)]
					all = append(all, c.add([]string{"Deployment", "Service", "Kustomization"}[r.IntN(3)], "Kubernetes", "prod-"+ns+"-"+w, "prod/"+ns+"/"+w))
				case 2:
					folder := []string{"Disks", "Nets", "Flows"}[r.IntN(3)]
					d := c.add("Dashboard", "Grafana", strings.ToLower(folder)+"-"+w, folder+"/"+w)
					all = append(all, d, c.add("Chart", "Grafana", d+"-panel", folder+"/"+w+"/Panel"))
					c.link(d, "CONTAINS", all[len(all)-1])
				default:
					n := heads[min(r.IntN(6), r.IntN(6))] + "_" + w
					if strings.HasPrefix(n, "q") {
						n = "q" + w
					}
					all = append(all, c.add("Table", "PostgreSQL", "shop."+[]string{"public", "public", "public", "hr"}[r.IntN(4)]+"."+n, n))
				}
			}
			for _, ns := range []string{"auth", "media", "store", "web", "ops"} {
				holder := c.add("Namespace", "Kubernetes", "prod-"+ns, "prod/"+ns)
				all = append(all, holder)
				for _, id := range all {
					if strings.Contains(id, "/prod-"+ns+"-") {
						c.link(holder, "CONTAINS", id)
					}
				}
			}
			for from := range 200 {
				a, b := all[r.IntN(len(all))], all[r.IntN(min(len(all), 40))]
				if kind := []string{"FOREIGN_KEY", "FEEDS", "DEPLOYS", "DEPENDS_ON"}[from%4]; a != b {
					c.exec(`INSERT INTO lineage_edges (event_id, source_mrn, target_mrn, type) SELECT $1, 'mrn://asset/' || $2::text, 'mrn://asset/' || $3::text, $4::text WHERE NOT EXISTS (SELECT 1 FROM lineage_edges WHERE source_mrn = 'mrn://asset/' || $2 AND target_mrn = 'mrn://asset/' || $3)`, c.event, a, b, kind)
				}
			}
			for _, w := range numbered(40, "%s") {
				// Each in a scheduler of its own, so that only its data can place it
				j := c.add([]string{"Job", "Task", "Dag", "Pipeline"}[r.IntN(4)], "Runner-"+w, w, w+"step")
				for _, i := range r.Perm(len(all))[:r.IntN(4)] {
					if r.IntN(2) == 0 {
						c.link(j, "PRODUCES", all[i])
					} else {
						c.link(all[i], "FEEDS", j)
					}
				}
				all = append(all, j)
			}
			var products []string
			for i := range 6 {
				in := map[string]bool{}
				for range 1 + r.IntN(9) {
					in[all[r.IntN(len(all))]] = true
				}
				products = append(products, c.product(fmt.Sprint("Product ", i), keysOf(in)...))
			}
			var hidden []string
			share := 1 + r.IntN(9)
			for _, id := range all {
				if r.IntN(10) < share || strings.Contains(id, "-ops-") || strings.Contains(id, "nets") {
					hidden = append(hidden, id)
				}
			}
			c.refresh()
			byData := 0
			for _, l := range c.lies() {
				if l.rule == ruleWrites || l.rule == ruleReads {
					byData++
				}
			}
			require.Greater(t, byData, 5)
			var stored []string
			rows, err := c.db.Query(t.Context(), `SELECT id::text FROM land_places ORDER BY id`)
			require.NoError(t, err)
			for rows.Next() {
				var id string
				require.NoError(t, rows.Scan(&id))
				stored = append(stored, id)
			}
			require.NoError(t, rows.Err())
			with := c.told(partly{hidden}, stored)
			c.exec(`DELETE FROM lineage_edges WHERE replace(source_mrn, 'mrn://asset/', '') = ANY($1) OR replace(target_mrn, 'mrn://asset/', '') = ANY($1)`, hidden)
			c.exec(`DELETE FROM assets WHERE id = ANY($1)`, hidden)
			c.exec(`DELETE FROM data_products WHERE id = ANY($1::uuid[]) AND NOT EXISTS (SELECT 1 FROM data_product_memberships WHERE data_product_id = data_products.id)`, products)
			assert.Equal(t, c.told(partly{}, stored), with)
			c.refresh()
			assert.Equal(t, c.told(partly{}, stored), with, "nor does it matter whether the stored land knows yet")
		})
	}
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// told is every answer that somebody gets: the land, each place in it page by page, and what is said of places that are not theirs.
func (c *catalog) told(who partly, others []string) string {
	c.t.Helper()
	s := NewStore(c.db, who)
	var b strings.Builder
	o, err := s.Overview(c.t.Context(), nil)
	require.NoError(c.t, err)
	raw, err := json.Marshal(o)
	require.NoError(c.t, err)
	b.Write(raw)
	var ask func(places []Place)
	ask = func(places []Place) {
		for _, p := range places {
			for after, first := "", true; first || after != ""; first = false {
				in, err := s.Place(c.t.Context(), nil, p.ID, after, 7)
				require.NoError(c.t, err)
				raw, err := json.Marshal(in)
				require.NoError(c.t, err)
				b.Write(append(raw, '\n'))
				after = in.Next
			}
			ask(p.Places)
		}
	}
	ask(o.Places)
	for _, id := range append(slices.Clone(others), uuid.NewString()) {
		_, err := s.Place(c.t.Context(), nil, id, "", 7)
		require.ErrorIs(c.t, err, ErrNotFound)
		require.True(c.t, errors.Is(err, ErrNotFound) && err.Error() == ErrNotFound.Error())
	}
	return b.String()
}

// TestTheSmallerProductIsTheSameHoweverItIsCounted has one thing join two data products after the land was made, where what isn't a thing makes one of them look larger.
func TestTheSmallerProductIsTheSameHoweverItIsCounted(t *testing.T) {
	c := newCatalog(t)
	shop(c)
	board := c.add("Dashboard", "Grafana", "disks-one", "Disks/One")
	panels := []string{board}
	for _, n := range numbered(8, "%s") {
		p := c.add("Chart", "Grafana", "disks-one-"+n, "Disks/One/"+n)
		c.link(board, "CONTAINS", p)
		panels = append(panels, p)
	}
	var inMarmot []string
	for _, n := range numbered(5, "%s") {
		inMarmot = append(inMarmot, c.add("Deployment", "Kubernetes", "prod/marmot/"+n, n))
	}
	few := c.product("Few", panels...)
	five := c.product("Five", inMarmot...)
	c.product("Three", numbered(3, "table/postgresql/shop.sales.t%s")...)
	c.refresh()
	both := "table/postgresql/shop.hr.taa"
	other := "table/postgresql/shop.hr.tab"
	c.exec(`INSERT INTO data_product_memberships (data_product_id, asset_id, source) SELECT d, $2, 'manual' FROM unnest($1::uuid[]) d`, []string{few, five}, both)
	c.exec(`INSERT INTO data_product_memberships (data_product_id, asset_id, source) SELECT id, $2, 'manual' FROM data_products WHERE id = $1 OR name = 'Three'`, five, other)
	c.refresh()
	assert.Equal(t, "Few", c.lies()[both].place, "panels are no things")
	assert.Equal(t, "Three", c.lies()[other].place, "a path that says marmot is not Marmot's")
}

// TestAContainerIsBornWhileItsThingsLieInTheOneAroundIt has a schema grow table by table beside others so small that all of them lie in their database.
func TestAContainerIsBornWhileItsThingsLieInTheOneAroundIt(t *testing.T) {
	c := newCatalog(t)
	for schema, n := range map[string]int{"sales": 30, "hr": 20, "crm": 15, "web": 12, "x": 1, "y": 1, "z": 1} {
		c.tables("lab."+schema, numbered(n, "t%s")...)
	}
	c.refresh()
	assert.Equal(t, map[string]int{"sales": 30, "hr": 20, "crm": 15, "web": 12, "lab": 3}, sizes(c.overview().Places))
	before := c.lies()
	for i, name := range numbered(5, "t%s") {
		c.tables("lab.fresh", name)
		c.refresh()
		at := "lab"
		if i >= 2 {
			at = "fresh"
		}
		for _, name := range numbered(i+1, "t%s") {
			assert.Equal(t, at, c.lies()["table/postgresql/lab.fresh."+name].place, "after %d", i+1)
		}
	}
	after := c.lies()
	for id, was := range before {
		assert.Equal(t, was, after[id], id)
	}
}
