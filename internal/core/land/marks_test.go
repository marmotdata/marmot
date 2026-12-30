package land

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// fiveSchemas is a land of five schemas with fourteen tables each, t1 to t14.
func fiveSchemas(t *testing.T) *catalog {
	c := newCatalog(t)
	c.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT 'table/postgresql/shop.' || s || '.t' || n, 't' || n, 'mrn://asset/table/postgresql/shop.' || s || '.t' || n, 'Table', '{PostgreSQL}', 'test' FROM unnest('{sales,hr,crm,web,old}'::text[]) s, generate_series(1, 14) n`)
	return c
}

func tab(schema string, n int) string { return fmt.Sprintf("table/postgresql/shop.%s.t%d", schema, n) }

func (c *catalog) marked() map[string]Place {
	c.t.Helper()
	c.refresh()
	require.NoError(c.t, markLand(c.t.Context(), c.db, true))
	out := map[string]Place{}
	for _, p := range c.overview().Places {
		out[p.Name] = p
	}
	return out
}

func (c *catalog) place(id string) *Inside {
	c.t.Helper()
	in, err := NewStore(c.db, everything{}).Place(c.t.Context(), nil, id, "", MostThings)
	require.NoError(c.t, err)
	return in
}

func TestHeightCountsWhatStopsOutside(t *testing.T) {
	c := fiveSchemas(t)
	for name, p := range c.marked() {
		require.Nil(t, p.Depend, name)
		require.Nil(t, p.Height, name)
	}
	require.False(t, c.overview().Reads.Need)

	// want checks the number and the steps of sales, and that nothing rests on any other place.
	want := func(depend, steps int, others map[string]int) map[string]Place {
		t.Helper()
		all := c.marked()
		for name, p := range all {
			if name != "sales" {
				require.Equal(t, others[name], *p.Depend, name)
				continue
			}
			require.Equal(t, depend, *p.Depend)
			require.Equal(t, steps, p.DependSteps)
		}
		return all
	}
	c.link(tab("sales", 1), "FEEDS", tab("hr", 1))
	all := want(1, 1, nil)
	require.InDelta(t, 0.0502, *all["sales"].Height, 0.0001)
	require.InDelta(t, 0, *all["hr"].Height, 0)
	require.True(t, c.overview().Reads.Need)

	c.link(tab("sales", 2), "FEEDS", tab("hr", 1))
	want(1, 1, nil)
	c.link(tab("hr", 1), "FEEDS", tab("crm", 1))
	c.link(tab("crm", 1), "FEEDS", tab("crm", 2))
	want(3, 3, map[string]int{"hr": 2})
	// Within the place it says nothing of what is outside
	c.link(tab("sales", 3), "FEEDS", tab("sales", 4))
	want(3, 3, map[string]int{"hr": 2})
	// Neither does a key, which both ends go on without
	c.link(tab("web", 1), "FOREIGN_KEY", tab("sales", 1))
	want(3, 3, map[string]int{"hr": 2})
	for n := 1; n <= 6; n++ {
		c.link(tab("sales", 5), "FEEDS", tab("web", n))
	}
	all = want(9, 3, map[string]int{"hr": 2})
	require.InDelta(t, 1.0/6, *all["sales"].Height, 0.0001)
}

func TestHeightIsUnknownWhereNoSourceSaysWhatStops(t *testing.T) {
	c := fiveSchemas(t)
	c.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT 'app' || n, 'c/apps/app' || n, 'mrn://asset/deployment/kubernetes/c-apps-app' || n, 'Deployment', '{Kubernetes}', 'test' FROM generate_series(1, 12) n`)
	c.link(tab("sales", 1), "FEEDS", tab("hr", 1))
	all := c.marked()
	require.Equal(t, 0, *all["old"].Depend)
	found := false
	for _, p := range all {
		if p.Things == 12 {
			found = true
			require.Nil(t, p.Depend)
			require.Nil(t, p.Height)
		}
	}
	require.True(t, found, "%v", all)
}

func TestWhatStopsGoesByTheListOfRelations(t *testing.T) {
	c := fiveSchemas(t)
	// Of a board only the panel that reads a table stops with it, and what stops with another panel doesn't
	c.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT p, p, 'mrn://asset/' || p, split_part(p, '/', 1), '{Grafana}', 'test' FROM unnest('{Dashboard/grafana/main,Panel/grafana/main.a,Panel/grafana/main.b}'::text[]) p`)
	c.link("Dashboard/grafana/main", "CONTAINS", "Panel/grafana/main.a")
	c.link("Dashboard/grafana/main", "CONTAINS", "Panel/grafana/main.b")
	c.link(tab("sales", 1), "FEEDS", "Panel/grafana/main.a")
	c.link("Panel/grafana/main.b", "FEEDS", tab("web", 1))
	require.Equal(t, 1, *c.marked()["sales"].Depend)

	// A service goes on until all behind it have stopped
	for _, n := range []int{1, 2} {
		c.link(tab("hr", 9), "EXPOSES", tab("crm", n))
	}
	c.link(tab("old", 1), "FEEDS", tab("crm", 1))
	require.Equal(t, 1, *c.marked()["old"].Depend)
	c.link(tab("old", 1), "FEEDS", tab("crm", 2))
	require.Equal(t, 3, *c.marked()["old"].Depend)

	// A column of eight is followed and no further
	for n := 1; n < 12; n++ {
		c.link(tab("web", n), "FEEDS", tab("web", n+1))
	}
	c.link(tab("hr", 3), "FEEDS", tab("web", 1))
	hr := c.marked()["hr"]
	require.Equal(t, mostSteps, *hr.Depend)
	require.Equal(t, mostSteps, hr.DependSteps)
}

func TestInstallOrderIsATieAndNoHeight(t *testing.T) {
	c := fiveSchemas(t)
	c.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT 'kustomization/kubernetes/c-' || s || '-k' || n, 'c/' || s || '/k' || n, 'mrn://asset/kustomization/kubernetes/c-' || s || '-k' || n, 'Kustomization', '{Kubernetes}', 'test' FROM unnest('{one,two}'::text[]) s, generate_series(1, 14) n`)
	c.link(tab("sales", 1), "FEEDS", tab("hr", 1))
	c.link("kustomization/kubernetes/c-one-k1", "FEEDS", "kustomization/kubernetes/c-one-k2")
	before := c.marked()
	c.link("kustomization/kubernetes/c-one-k1", "DEPENDS_ON", "kustomization/kubernetes/c-two-k1")
	after := c.marked()
	require.Len(t, after, 7)
	for name, p := range after {
		require.Equal(t, before[name].Depend, p.Depend, name)
	}
	kinds := map[int]int{}
	for _, tie := range c.overview().Ties {
		kinds[len(tie)]++
		require.InDelta(t, 1, tie[2], 0)
		require.Equal(t, 1, tie[3])
	}
	require.Equal(t, map[int]int{4: 1, 5: 1}, kinds)
}

func TestFogIsWhatMostOfTheKindHave(t *testing.T) {
	c := fiveSchemas(t)
	all := c.marked()
	for name, p := range all {
		require.Equal(t, 14, *p.Known, name)
		require.Empty(t, p.Unclear, name)
	}
	// Half have a description, which isn't most
	c.exec(`UPDATE assets SET description = 'x' WHERE id ~ '\.(sales|hr|crm\.t[1-7]$)'`)
	require.Equal(t, 70, *known(c))
	c.exec(`UPDATE assets SET user_description = 'x' WHERE id = $1`, tab("crm", 8))
	all = c.marked()
	require.Equal(t, 14, *all["sales"].Known)
	require.Equal(t, 8, *all["crm"].Known)
	require.Equal(t, []Unclear{{Reason: "description", Things: 14}}, all["old"].Unclear)
	require.InDelta(t, 1, *all["old"].Fog, 0)
	require.InDelta(t, 0.43, *all["crm"].Fog, 0)
	require.Equal(t, 36, *c.overview().Known)

	// One that has it lifts the fog by itself, and a thing that lacks two things is counted once
	c.exec(`UPDATE assets SET description = 'x' WHERE id = $1`, tab("old", 1))
	c.exec(`INSERT INTO users (id, username, name) VALUES ('11111111-1111-4111-8111-111111111111', 'u', 'u') ON CONFLICT DO NOTHING`)
	c.exec(`INSERT INTO asset_owners (asset_id, user_id) SELECT id, '11111111-1111-4111-8111-111111111111' FROM assets WHERE id !~ '\.old\.'`)
	all = c.marked()
	require.Equal(t, 0, *all["old"].Known)
	require.Equal(t, []Unclear{{Reason: "owner", Things: 14}, {Reason: "description", Things: 13}}, all["old"].Unclear)

	// What feeds from something no source listed isn't understood, whatever else is known
	c.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by, is_stub) VALUES ('stub', 'x', 'mrn://asset/table/other/x', 'Table', '{Other}', 'test', TRUE)`)
	c.link("table/other/x", "FEEDS", tab("sales", 1))
	all = c.marked()
	require.Equal(t, 13, *all["sales"].Known)
	require.Equal(t, []Unclear{{Reason: "unread", Things: 1}}, all["sales"].Unclear)
}

func known(c *catalog) *int { c.marked(); return c.overview().Known }

func TestAPlaceIsToldOfAsInTheLand(t *testing.T) {
	c := fiveSchemas(t)
	c.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT 'table/postgresql/shop.big.' || w || '_' || n, w || '_' || n, 'mrn://asset/table/postgresql/shop.big.' || w || '_' || n, 'Table', '{PostgreSQL}', 'test' FROM unnest('{order,user,bill,cart,price}'::text[]) w, generate_series(1, 15) n`)
	// So that big holds less than half
	c.many("PostgreSQL", "shop.old", 12, "past")
	big := func(w string, n int) string { return fmt.Sprintf("table/postgresql/shop.big.%s_%d", w, n) }
	c.link(big("order", 1), "FEEDS", big("user", 1))
	c.link(big("order", 1), "FEEDS", big("user", 2))
	c.link(big("order", 1), "FEEDS", tab("sales", 1))
	c.link(big("order", 1), "FOREIGN_KEY", big("order", 2))
	all := c.marked()
	place := all["big"]
	require.Equal(t, 1, *place.Depend)
	part := map[string]Place{}
	for _, p := range place.Places {
		part[p.Name] = p
	}
	order := part["order"]
	require.Equal(t, 1, *order.Depend)
	require.Equal(t, 2, *order.Inside)
	require.InDelta(t, 0.0119, *order.Relief, 0.0001)
	require.Zero(t, *part["user"].Inside)
	require.Zero(t, *part["user"].Relief)

	in := c.place(place.ID)
	require.Equal(t, place.Depend, in.Depend)
	require.Equal(t, place.Known, in.Known)
	require.Len(t, in.Places, len(place.Places))
	for i, p := range in.Places {
		require.Equal(t, place.Places[i].ID, p.ID)
		require.Equal(t, place.Places[i].Things, p.Things)
	}
	require.Equal(t, "order", nameOf(in.Places, order.ID))
	require.Equal(t, map[string][][]any{order.ID: {{part["user"].ID, 2}}}, in.Reach)
	require.Equal(t, map[string][][]any{order.ID: {{all["sales"].ID, 1}}}, in.Out)
	require.Equal(t, map[string][][]any{place.ID: {{all["sales"].ID, 1}}}, c.overview().Reach)
	for _, p := range in.Places {
		if p.ID == order.ID {
			require.Equal(t, 3, *p.Depend, "gone into, all that is outside of it counts")
			require.Nil(t, p.Inside)
		}
	}

	// The things on which most rests come first, each once, and what is known of them with them
	s := NewStore(c.db, everything{})
	seen, after := []string{}, ""
	for {
		page, err := s.Place(t.Context(), nil, order.ID, after, 4)
		require.NoError(t, err)
		for _, thing := range page.Members {
			seen = append(seen, thing.ID)
		}
		if len(seen) == 4 {
			require.Equal(t, big("order", 1), page.Members[0].ID)
			require.Equal(t, 3, *page.Members[0].Depend)
			require.Equal(t, 1, page.Members[0].DependSteps)
			require.Equal(t, [][]any{{big("order", 1), big("order", 2), 1.0, 1}}, c.place(order.ID).Ties)
		}
		if after = page.Next; after == "" {
			break
		}
	}
	require.Len(t, seen, 15)
	once := map[string]bool{}
	for _, id := range seen {
		once[id] = true
	}
	require.Len(t, once, 15)
}

func nameOf(places []Place, id string) string {
	for _, p := range places {
		if p.ID == id {
			return p.Name
		}
	}
	return ""
}

func TestPeopleAreCountedAndMachinesAreNot(t *testing.T) {
	c := fiveSchemas(t)
	c.link(tab("sales", 1), "FEEDS", tab("hr", 1))
	c.link(tab("sales", 1), "FEEDS", tab("hr", 2))
	query := func(n int, kind, when string) {
		c.exec(`INSERT INTO data_query_table_stats_hourly (bucket, mrn, principal_type, principal_id, audit_subject, decision, queries) VALUES (now() - $3::interval, 'mrn://asset/' || $1::text, $2, 'x', 'x', 'allowed', 1)`, tab("hr", n), kind, when)
	}
	query(1, "service_account", "1 day")
	query(1, "user", "40 days")
	require.Equal(t, 0, *c.marked()["sales"].DependUsed)
	query(1, "user", "1 day")
	sales := c.marked()["sales"]
	require.Equal(t, 1, *sales.DependUsed)
	require.Equal(t, 2, *sales.Depend)
}

func TestWhoSeesPartIsToldOnlyOfThat(t *testing.T) {
	c := fiveSchemas(t)
	c.link(tab("sales", 1), "FEEDS", tab("hr", 1))
	c.link(tab("hr", 1), "FEEDS", tab("crm", 1))
	c.link(tab("web", 1), "FEEDS", tab("crm", 2))
	c.exec(`UPDATE assets SET description = 'x' WHERE id ~ '\.(hr|crm|web)\.'`)
	c.marked()
	body := func(hidden ...string) string {
		o, err := NewStore(c.db, partly{hidden}).Overview(t.Context(), nil)
		require.NoError(t, err)
		b, err := json.Marshal(o)
		require.NoError(t, err)
		return string(b)
	}
	all, without := body(), body(tab("hr", 1))
	require.NotEqual(t, all, without)
	require.Contains(t, all, `"depend":2`)
	require.NotContains(t, without, `"depend":2`)
	c.exec(`DELETE FROM lineage_edges WHERE $1 IN (source_mrn, target_mrn)`, "mrn://asset/"+tab("hr", 1))
	c.exec(`DELETE FROM assets WHERE id = $1`, tab("hr", 1))
	c.marked()
	require.JSONEq(t, body(), without)
	require.Equal(t, body(), without)
	revision, err := NewStore(c.db, partly{}).Revision(t.Context(), nil)
	require.NoError(t, err)
	require.Empty(t, revision)
}

func TestTheRevisionIsAnotherOnlyWhenTheLandIs(t *testing.T) {
	c := fiveSchemas(t)
	revision := func() string {
		r, err := NewStore(c.db, everything{}).Revision(t.Context(), nil)
		require.NoError(t, err)
		return r
	}
	require.Empty(t, revision())
	for n := 1; n < 14; n++ {
		c.link(tab("sales", n), "FEEDS", tab("hr", n))
		c.link(tab("hr", n), "FOREIGN_KEY", tab("crm", 14-n))
	}
	c.marked()
	first := revision()
	require.NotEmpty(t, first)
	for range 3 {
		c.marked()
		require.Equal(t, first, revision())
	}
	c.link(tab("sales", 14), "FEEDS", tab("web", 1))
	c.marked()
	second := revision()
	require.NotEqual(t, first, second)
	c.add("Table", "PostgreSQL", "shop.sales.extra", "extra")
	working := revision()
	require.NotEqual(t, second, working, "that there is something to place is told too")
	c.refresh()
	require.NotEqual(t, working, revision())
	require.NotEqual(t, second, revision())
}

func TestMarksAreNotWorkedOutAllTheTime(t *testing.T) {
	c := fiveSchemas(t)
	require.NoError(t, Mark(t.Context(), c.db), "there is no land yet")
	c.refresh()
	require.NoError(t, Mark(t.Context(), c.db))
	at := func() (s string) {
		require.NoError(t, c.db.QueryRow(t.Context(), `SELECT marked_at::text FROM land_places WHERE parent_id IS NULL`).Scan(&s))
		return s
	}
	first := at()
	require.NoError(t, Mark(t.Context(), c.db))
	require.Equal(t, first, at())
	c.exec(`UPDATE land_places SET marked_at = now() - interval '5 minutes', marked_in_ms = 60000 WHERE parent_id IS NULL`)
	waits := at()
	require.NoError(t, Mark(t.Context(), c.db))
	require.Equal(t, waits, at(), "a pass that took a minute isn't made again after five")
	c.exec(`UPDATE land_places SET marked_in_ms = 5 WHERE parent_id IS NULL`)
	require.NoError(t, Mark(t.Context(), c.db))
	require.NotEqual(t, waits, at())
}

func TestANameStaysWhileItIsNearTheTop(t *testing.T) {
	w := &web{classes: []class{{providers: []string{"P"}}}, tells: map[string]bool{"P": true}}
	// Thing i has 30-i things behind it that lie nowhere here
	var ends, arcs, things []uint32
	n := 0
	for range 30 {
		w.mrns = append(w.mrns, fmt.Sprintf("%02d", n))
		things = append(things, uint32(n))
		n++
	}
	for i := range 30 {
		for range 30 - i {
			w.mrns = append(w.mrns, uuid.NewString())
			ends, arcs = append(ends, uint32(i)), append(arcs, uint32(n)<<howBits)
			n++
		}
	}
	for i := range n {
		w.thing, w.class, w.used = append(w.thing, int32(i)), append(w.class, 0), append(w.used, false)
	}
	w.lay(ends, arcs)
	has := func(was *singles, name string) bool {
		out := w.pick(things, w.direct())
		var each []*mark
		for i := range out {
			each = append(each, &out[i])
		}
		w.restsOn(each)
		require.Equal(t, 30, out[0].Rests.Out)
		out = keep(out, was)
		require.Len(t, out, named)
		require.Equal(t, "00", out[0].MRN)
		for _, m := range out {
			if m.MRN == name {
				return true
			}
		}
		return false
	}
	// More than are followed together
	var many []*mark
	for i := range 90 {
		many = append(many, &mark{at: uint32(i % 30)})
	}
	w.restsOn(many)
	for i, m := range many {
		require.Equal(t, 30-i%30, m.Rests.Out, i)
	}
	require.False(t, has(nil, "20"))
	require.True(t, has(&singles{Things: []mark{{MRN: "20"}}}, "20"))
	require.False(t, has(&singles{Things: []mark{{MRN: "28"}}}, "28"))
}
