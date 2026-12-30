package land

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func numbered(n int, format string) []string {
	out := make([]string, n)
	for i := range out {
		// Letters, as numbers are no words
		out[i] = fmt.Sprintf(format, string(rune('a'+i/26))+string(rune('a'+i%26)))
	}
	return out
}

// shop has five schemas in one database, as many warehouses do.
func shop(c *catalog) {
	c.add("Database", "PostgreSQL", "shop", "shop")
	for schema, n := range map[string]int{"sales": 19, "production": 25, "person": 13, "purchasing": 5, "hr": 6} {
		c.tables("shop."+schema, numbered(n, "t%s")...)
		// The database alone has links to its tables
		c.link("database/postgresql/shop", contains, "table/postgresql/shop."+schema+".taa")
	}
}

func TestATableLiesInItsSchema(t *testing.T) {
	c := newCatalog(t)
	shop(c)
	c.refresh()
	o := c.overview()
	assert.Equal(t, map[string]int{"sales": 19, "production": 25, "person": 13, "purchasing": 5, "hr": 6}, sizes(o.Places))
	assert.Equal(t, 68, o.Things)
	for _, p := range o.Places {
		assert.Equal(t, bySource, p.NamedBy)
		assert.Equal(t, rungContainer, p.Rule)
	}
}

func TestASchemaIsWrittenAsItsSourceWritesIt(t *testing.T) {
	c := newCatalog(t)
	shop(c)
	c.tables("shop.humanresources", "a", "b", "c")
	c.exec(`UPDATE assets SET metadata = '{"schema": "HumanResources"}' WHERE id LIKE '%humanresources%'`)
	c.refresh()
	assert.Equal(t, 3, sizes(c.overview().Places)["HumanResources"])
}

func TestOneSchemaIsDividedByWords(t *testing.T) {
	c := newCatalog(t)
	c.tables("lab.public", numbered(30, "merge_%s")...)
	c.tables("lab.public", numbered(25, "ci_%s")...)
	c.tables("lab.public", numbered(20, "Packages_%s")...)
	c.tables("lab.public", numbered(8, "user_%s")...)
	c.tables("lab.public", "zebra", "yak")
	c.refresh()
	o := c.overview()
	assert.Equal(t, map[string]int{"merge": 30, "ci": 25, "packages": 20, "user": 8}, sizes(o.Places))
	assert.Equal(t, 2, o.Unsorted)
	assert.Equal(t, at{"merge", "", ruleWord}, c.lies()["table/postgresql/lab.public.merge_aa"])
}

func TestAThingLiesWithTheMostParticularThingItNames(t *testing.T) {
	c := newCatalog(t)
	c.tables("lab.public", numbered(40, "merge_%s")...)
	c.tables("lab.public", numbered(40, "ci_%s")...)
	c.tables("lab.public", numbered(40, "user_%s")...)
	c.tables("lab.public", "zebra", "yak", "gnu", "emu")
	id := func(s string) string { return "table/postgresql/lab.public." + s }
	// Many name user_aa, two name ci_aa
	for _, n := range numbered(20, "merge_%s") {
		c.link(id(n), "FOREIGN_KEY", id("user_aa"))
	}
	c.link(id("zebra"), "FOREIGN_KEY", id("user_aa"))
	c.link(id("zebra"), "FOREIGN_KEY", id("ci_aa"))
	c.link(id("yak"), "FOREIGN_KEY", id("zebra"))
	c.link(id("gnu"), "FOREIGN_KEY", id("user_aa"))
	// Of two, the one that fewer name
	for _, n := range numbered(3, "merge_%s") {
		c.link(id(n), "FOREIGN_KEY", id("ci_ab"))
	}
	c.tables("lab.public", "lynx")
	c.link(id("lynx"), "FOREIGN_KEY", id("ci_ab"))
	c.link(id("lynx"), "FOREIGN_KEY", id("user_ab"))
	c.refresh()
	lies := c.lies()
	assert.Equal(t, at{"ci", "", ruleNames}, lies[id("zebra")])
	assert.Equal(t, at{"user", "", ruleNames}, lies[id("lynx")])
	assert.Equal(t, "", lies[id("gnu")].place, "what one in six name says nothing")
	assert.Equal(t, at{"ci", "", ruleNames}, lies[id("yak")], "zebra lies there")
	assert.Equal(t, "", lies[id("emu")].place)
	c.unlink(id("zebra"), id("ci_aa"))
	c.link(id("emu"), "FOREIGN_KEY", id("ci_aa"))
	c.exec(`INSERT INTO land_changed (asset_id) SELECT id FROM assets`)
	c.refresh()
	assert.Equal(t, lies, c.lies(), "a link that comes or goes moves nothing that was placed before")
}

func TestNamespacesAreKeptWholeAndSoAreFolders(t *testing.T) {
	c := newCatalog(t)
	for ns, n := range map[string]int{"apps": 30, "media": 25, "kube-system": 20, "backup": 10} {
		for _, name := range numbered(n, "d%s") {
			c.add("Deployment", "Kubernetes", "home-"+ns+"-"+name, "home/"+ns+"/"+name)
		}
	}
	// Thirty dashboards in six folders
	for i, name := range numbered(30, "Board %s") {
		folder := "Folder " + string(rune('A'+i%6))
		slug := func(s string) string { return strings.ReplaceAll(strings.ToLower(s), " ", "-") }
		c.add("Dashboard", "Grafana", slug(folder)+"-"+slug(name), folder+"/"+name)
	}
	c.refresh()
	assert.Equal(t, map[string]int{"apps": 30, "media": 25, "kube-system": 20, "backup": 10, "Grafana": 30}, sizes(c.overview().Places))
}

func TestWhatAnInstallerInstallsSaysWhereItLies(t *testing.T) {
	c := newCatalog(t)
	for _, ns := range []string{"apps", "media", "tools", "flux"} {
		for _, name := range numbered(14, "d%s") {
			c.add("Deployment", "Kubernetes", "home-"+ns+"-"+name, "home/"+ns+"/"+name)
		}
	}
	one := c.add("HelmRelease", "Flux", "home-flux-one", "home/flux/one")
	both := c.add("HelmRelease", "Flux", "home-flux-both", "home/flux/both")
	c.link(one, installs, "deployment/kubernetes/home-apps-daa")
	c.link(one, installs, "deployment/kubernetes/home-apps-dab")
	c.link(both, installs, "deployment/kubernetes/home-apps-daa")
	c.link(both, installs, "deployment/kubernetes/home-media-daa")
	// What is a part of a job is not looked at
	job, pod := c.add("Job", "Kubernetes", "home-media-job", "home/media/job"), c.add("Pod", "Kubernetes", "home-media-job-x", "home/media/job-x")
	c.link(job, contains, pod)
	c.link(one, installs, pod)
	c.refresh()
	assert.Equal(t, at{"apps", "", ruleInstalls}, c.lies()[one])
	assert.Equal(t, at{}, c.lies()[both], "it installs in two, and of its own source there are too few for a place")
	c.link(both, installs, "deployment/kubernetes/home-tools-daa")
	c.unlink(both, "deployment/kubernetes/home-apps-daa")
	c.unlink(both, "deployment/kubernetes/home-tools-daa")
	c.refresh()
	assert.Equal(t, at{"media", "", ruleInstalls}, c.lies()[both])
}

func TestWhatIsNotGroundHasNoPlace(t *testing.T) {
	c := newCatalog(t)
	shop(c)
	for _, n := range numbered(5, "Note %s") {
		c.add("Policy", "Marmot", strings.ReplaceAll(strings.ToLower(n), " ", "-"), n)
	}
	c.add("Table", "PostgreSQL", "shop.sales.stub", "stub")
	c.exec(`UPDATE assets SET is_stub = TRUE WHERE name = 'stub'`)
	board := c.add("Dashboard", "Grafana", "board", "Board")
	c.link(board, contains, c.add("Panel", "Grafana", "board.panel", "Panel"))
	c.refresh()
	o := c.overview()
	assert.Equal(t, 69, o.Things, "the tables and the dashboard")
	assert.Equal(t, 1, o.Unsorted)
	assert.NotContains(t, sizes(o.Places), "Marmot")
	assert.NotContains(t, c.lies(), "panel/grafana/board.panel")
	c.exec(`UPDATE assets SET is_stub = FALSE WHERE name = 'stub'`)
	c.refresh()
	assert.Equal(t, 20, sizes(c.overview().Places)["sales"])
}

func TestADataProductIsAPlaceWithATitle(t *testing.T) {
	c := newCatalog(t)
	shop(c)
	c.refresh()
	before, ids := c.lies(), c.ids()
	sales := numbered(5, "table/postgresql/shop.sales.t%s")
	id := c.product("Delivery", sales...)
	c.refresh()
	o := c.overview()
	at := slices.IndexFunc(o.Places, func(p Place) bool { return p.Name == "Delivery" })
	require.GreaterOrEqual(t, at, 0)
	assert.Equal(t, byPerson, o.Places[at].NamedBy)
	assert.Equal(t, 5, o.Places[at].Things)
	assert.Equal(t, 14, sizes(o.Places)["sales"])

	c.exec(`UPDATE data_products SET name = 'Shipping' WHERE id = $1`, id)
	c.refresh()
	assert.Contains(t, sizes(c.overview().Places), "Shipping")

	c.exec(`DELETE FROM data_products WHERE id = $1`, id)
	c.refresh()
	assert.Equal(t, before, c.lies())
	assert.Equal(t, ids, c.ids())
}

func TestAThingInTwoDataProductsLiesInTheSmaller(t *testing.T) {
	c := newCatalog(t)
	shop(c)
	both := "table/postgresql/shop.sales.taa"
	c.product("Large", numbered(6, "table/postgresql/shop.sales.t%s")...)
	small := c.product("Small", both, "table/postgresql/shop.hr.taa")
	c.refresh()
	assert.Equal(t, "Small", c.lies()[both].place)
	c.exec(`DELETE FROM data_product_memberships WHERE data_product_id = $1 AND asset_id = $2`, small, both)
	c.refresh()
	assert.Equal(t, "Large", c.lies()[both].place)
	c.product("Smallest", both)
	c.refresh()
	assert.Equal(t, "Smallest", c.lies()[both].place, "it was put in a smaller one since")
}

func TestTwoContainersOfOneToolAreToldApart(t *testing.T) {
	c := newCatalog(t)
	shop(c)
	c.tables("lab.sales", numbered(12, "t%s")...)
	c.refresh()
	assert.Equal(t, map[string]int{"sales": 12, "shop.sales": 19, "production": 25, "person": 13, "purchasing": 5, "hr": 6}, sizes(c.overview().Places))
}

func TestTheRestFollowsTheWordsThatMostBeginWith(t *testing.T) {
	c := newCatalog(t)
	for _, w := range numbered(18, "%sword") {
		c.tables("lab.public", numbered(8, w+"_%s")...)
	}
	id := func(s string) string { return "table/postgresql/lab.public." + s }
	c.tables("lab.public", numbered(4, "few_%s")...)
	c.tables("lab.public", numbered(3, "less_%s")...)
	c.link(id("few_aa"), "FOREIGN_KEY", id("aaword_aa"))
	c.refresh()
	lies := c.lies()
	assert.Equal(t, at{"aaword", "", ruleNames}, lies[id("few_aa")])
	assert.Equal(t, "few", lies[id("few_ab")].place)
	assert.Equal(t, "less", lies[id("less_ab")].place)
	assert.Equal(t, More{Places: 2, Things: 6}, c.overview().More)
}

func TestAPlaceIsBornAtThreeAndDiesUnderTwo(t *testing.T) {
	c := newCatalog(t)
	shop(c)
	c.refresh()
	c.tables("shop.new", "a", "b")
	c.refresh()
	assert.NotContains(t, c.ids(), "new")
	assert.Equal(t, 2, c.overview().Unsorted)
	c.tables("shop.new", "c")
	c.refresh()
	id := c.ids()["new"]
	require.NotEmpty(t, id)
	assert.Zero(t, c.overview().Unsorted)

	c.exec(`DELETE FROM assets WHERE id = 'table/postgresql/shop.new.a'`)
	c.refresh()
	assert.Equal(t, id, c.ids()["new"], "two keep it")
	c.exec(`DELETE FROM assets WHERE id = 'table/postgresql/shop.new.b'`)
	c.refresh()
	assert.NotContains(t, c.ids(), "new")
	assert.Equal(t, 1, c.overview().Unsorted)
	c.tables("shop.new", "d", "e")
	c.refresh()
	assert.NotEmpty(t, c.ids()["new"])
	assert.NotEqual(t, id, c.ids()["new"], "an address that died is given to no other place")
}

func TestNothingMovesAsTheCatalogGrows(t *testing.T) {
	c := newCatalog(t)
	shop(c)
	c.tables("lab.public", numbered(40, "merge_%s")...)
	c.tables("lab.public", numbered(40, "ci_%s")...)
	c.refresh()
	lies, ids := c.lies(), c.ids()
	for i := range 20 {
		c.tables("shop.sales", numbered(5, fmt.Sprintf("g%c%%s", 'a'+i))...)
		c.tables("lab.public", fmt.Sprintf("merge_g%c", 'a'+i), fmt.Sprintf("w%cq", 'a'+i))
		c.refresh()
		now := c.lies()
		for id, was := range lies {
			require.Equal(t, was.place, now[id].place, id)
			require.Equal(t, was.rule, now[id].rule, id)
		}
		for name, id := range ids {
			require.Equal(t, id, c.ids()[name])
		}
		lies = now
	}
}

func TestAPlaceThatGrowsLargeIsDividedOnce(t *testing.T) {
	c := newCatalog(t)
	shop(c)
	c.tables("shop.crm", numbered(50, "t%s")...)
	c.tables("shop.sales", numbered(20, "order_%s")...)
	c.tables("shop.sales", numbered(20, "customer_%s")...)
	c.refresh()
	assert.Equal(t, "", c.lies()["table/postgresql/shop.sales.order_aa"].inner)
	c.tables("shop.sales", numbered(5, "store_%s")...)
	c.refresh()
	assert.Equal(t, "order", c.lies()["table/postgresql/shop.sales.order_aa"].inner)
	o := c.overview()
	require.Equal(t, "sales", o.Places[0].Name)
	inner := sizes(o.Places[0].Places)
	assert.Equal(t, 20, inner["customer"])
	c.exec(`UPDATE assets SET name = 'store_x' WHERE id = 'table/postgresql/shop.sales.order_aa'`)
	c.refresh()
	assert.Equal(t, "store", c.lies()["table/postgresql/shop.sales.order_aa"].inner)
}

func TestARenamedThingLeavesTheUnsorted(t *testing.T) {
	c := newCatalog(t)
	c.tables("lab.public", numbered(30, "merge_%s")...)
	c.tables("lab.public", numbered(30, "ci_%s")...)
	c.tables("lab.public", numbered(30, "user_%s")...)
	c.tables("lab.public", numbered(30, "note_%s")...)
	c.tables("lab.public", "zebra")
	c.refresh()
	id := "table/postgresql/lab.public.zebra"
	assert.Equal(t, "", c.lies()[id].place)
	c.exec(`UPDATE assets SET name = 'merge_zebra', mrn = 'mrn://asset/table/postgresql/lab.public.merge_zebra' WHERE id = $1`, id)
	c.refresh()
	assert.Equal(t, "merge", c.lies()[id].place)
}

func TestARefreshWithoutAChangeWritesNothing(t *testing.T) {
	c := newCatalog(t)
	shop(c)
	c.refresh()
	sum := func() (s string) {
		require.NoError(t, c.db.QueryRow(t.Context(), `SELECT (SELECT string_agg(xmin::text, ',' ORDER BY parent_id NULLS FIRST, id) FROM land_places) || (SELECT string_agg(xmin::text, ',' ORDER BY asset_id) FROM land_members)`).Scan(&s))
		return s
	}
	rest := func(s string) string {
		_, after, _ := strings.Cut(s, ",")
		return after
	}
	before := sum()
	c.exec(`UPDATE assets SET updated_at = now(), last_sync_at = now()`)
	c.refresh()
	assert.Equal(t, before, sum())
	c.exec(`INSERT INTO land_changed (asset_id) SELECT id FROM assets`)
	c.refresh()
	// The land's own row counts that something changed, as a new name does that moves nothing
	assert.Equal(t, rest(before), rest(sum()), "nor does one that finds each thing as it was")
}

func TestThePlacesAreTheSameHoweverTheyCame(t *testing.T) {
	made := func(one bool) map[string]at {
		c := newCatalogIn(t)
		for i, schema := range []string{"sales", "production", "person", "purchasing", "hr"} {
			c.tables("shop."+schema, numbered(12+i, "t%s")...)
			if one {
				c.refresh()
			}
		}
		c.refresh()
		return c.lies()
	}
	assert.Equal(t, made(false), made(true))
}

func newCatalogIn(t *testing.T) *catalog { return &catalog{t: t, db: pgtest.TempDB(t)} }

func TestNamesAreCleaned(t *testing.T) {
	assert.Equal(t, "a b", shownName("a\nb"))
	assert.Len(t, []rune(shownName(strings.Repeat("x", 300))), maxName)
	assert.Equal(t, "unnamed", shownName("\u200b"))
}

func TestHiddenThingsLeaveNoTrace(t *testing.T) {
	body := func(hide bool) (string, *Store, *catalog) {
		c := newCatalogIn(t)
		shop(c)
		var hidden []string
		if hide {
			c.tables("shop.secret", numbered(40, "s%s")...)
			c.tables("shop.sales", numbered(70, "order_%s")...)
			c.link("table/postgresql/shop.sales.order_aa", "FOREIGN_KEY", "table/postgresql/shop.sales.taa")
			hidden = append(numbered(40, "table/postgresql/shop.secret.s%s"), numbered(70, "table/postgresql/shop.sales.order_%s")...)
			c.product("Hidden", hidden[0], hidden[1])
		}
		c.refresh()
		s := NewStore(c.db, partly{hidden})
		o, err := s.Overview(t.Context(), nil)
		require.NoError(t, err)
		for i := range o.Places {
			require.NoError(t, uuid.Validate(o.Places[i].ID))
			in, err := s.Place(t.Context(), nil, o.Places[i].ID, "", 200)
			require.NoError(t, err)
			require.Len(t, in.Members, o.Places[i].Things)
			o.Places[i].ID = ""
		}
		b, err := json.Marshal(o)
		require.NoError(t, err)
		return string(b), s, c
	}
	without, _, _ := body(false)
	with, s, c := body(true)
	assert.JSONEq(t, without, with)
	all := c.ids()
	for _, id := range []string{all["secret"], all["Hidden"], all["sales"], uuid.NewString(), "no id", ""} {
		_, err := s.Place(t.Context(), nil, id, "", 10)
		assert.ErrorIs(t, err, ErrNotFound)
	}
	again, err := s.Overview(t.Context(), nil)
	require.NoError(t, err)
	twice, err := s.Overview(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, again, twice, "the ids last")
}

func TestAPlaceListsItsThings(t *testing.T) {
	c := newCatalog(t)
	s := NewStore(c.db, everything{})
	o := c.overview()
	assert.Equal(t, Pending, o.State)
	shop(c)
	c.refresh()
	id := c.ids()["sales"]
	first, err := s.Place(t.Context(), nil, id, "", 10)
	require.NoError(t, err)
	require.Len(t, first.Members, 10)
	rest, err := s.Place(t.Context(), nil, id, first.Next, 10)
	require.NoError(t, err)
	assert.Len(t, rest.Members, 9)
	assert.Empty(t, rest.Next)
	assert.Equal(t, 19, first.Things)
	assert.Equal(t, ruleContainer, first.Members[0].Rule)
	var land string
	require.NoError(t, c.db.QueryRow(t.Context(), `SELECT id::text FROM land_places WHERE parent_id IS NULL`).Scan(&land))
	_, err = s.Place(t.Context(), nil, land, "", 10)
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestAFirstImportIsBeingWorkedOnUntilItIsPlaced(t *testing.T) {
	c := newCatalog(t)
	c.refresh()
	assert.Equal(t, Ready, c.overview().State, "there is nothing to place")
	c.add("Agent", "Marmot", "helper", "Helper")
	assert.False(t, c.overview().Working, "what Marmot wrote itself is no thing")
	shop(c)
	o := c.overview()
	assert.Equal(t, Pending, o.State)
	assert.True(t, o.Working)
	c.refresh()
	o = c.overview()
	assert.Equal(t, Ready, o.State)
	assert.False(t, o.Working)
	assert.Equal(t, 68, o.Things)
	c.tables("shop.sales", "fresh")
	o = c.overview()
	assert.Equal(t, Ready, o.State, "the land that is there stays")
	assert.True(t, o.Working)
	part, err := NewStore(c.db, partly{hidden: []string{"table/postgresql/shop.sales.fresh"}}).Overview(t.Context(), nil)
	require.NoError(t, err)
	assert.False(t, part.Working, "nobody learns that there is something they don't see")
	c.exec(`UPDATE assets SET name = 'renamed' WHERE id = 'table/postgresql/shop.hr.taa'`)
	c.refresh()
	c.exec(`UPDATE assets SET name = 'again' WHERE id = 'table/postgresql/shop.hr.taa'`)
	assert.False(t, c.overview().Working, "it was placed before")
}

func TestAPartLiesWhereItsWholeDoes(t *testing.T) {
	c := newCatalog(t)
	shop(c)
	flow, step := c.add("Pipeline", "Airflow", "nightly", "nightly"), c.add("Task", "Airflow", "nightly.load", "load")
	c.link(flow, contains, step)
	c.link(step, "PRODUCES", "table/postgresql/shop.sales.taa")
	c.refresh()
	assert.Equal(t, at{"sales", "", ruleWrites}, c.lies()[flow])
	for name, s := range map[string]*Store{"who sees all": NewStore(c.db, everything{}), "who sees a part": NewStore(c.db, partly{hidden: []string{"table/postgresql/shop.hr.taa"}})} {
		w, err := s.Where(t.Context(), nil, []string{step, flow, "table/postgresql/shop.sales.taa", "table/postgresql/shop.hr.taa"})
		require.NoError(t, err)
		require.GreaterOrEqual(t, len(w.Things), 3, name)
		assert.Equal(t, step, w.Things[0].ID, name)
		assert.Equal(t, w.Things[2].Place, w.Things[0].Place, name)
		assert.Equal(t, w.Things[2].Place, w.Things[1].Place, name)
	}
}
