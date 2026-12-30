package land

// The judge of the land: made catalogues, one planted change at a time, and what may move because of it. It was written by somebody who had not seen the code and speaks to it only through lander, so that it can't lean on how the places are worked out.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/plugin-sdk/mrn"
)

// newLander is set by whoever builds the package. Each call stands for a server that has just started, so it knows only what the database holds.
var newLander func(*testing.T, *pgxpool.Pool) lander

type lander interface {
	// Place places the assets with these ids, as the end of a run does for what it created, changed or lost. With no ids it places everything.
	Place(ctx context.Context, ids ...string) error
	// Lies says where each thing on the ground lies, by asset id, from what is stored. An unsorted thing is in it with no place.
	Lies(ctx context.Context) (map[string]lying, error)
	// Get is what the route answers for "/api/v1/land" or "/api/v1/land/<place id>" to somebody who sees only the assets that sees allows. With nil they see everything.
	Get(ctx context.Context, path string, sees func(assetID string) bool) (status int, body []byte)
}

type lying struct{ Place, Inner, Rule string }

// answer is the part of the route's body that the judge reads.
type answer struct {
	Places []answerPlace `json:"places"`
	More   struct {
		Places int `json:"places"`
		Things int `json:"things"`
	} `json:"more"`
	Unsorted int `json:"unsorted"`
}

type answerPlace struct {
	ID      string        `json:"id"`
	Name    string        `json:"name"`
	NamedBy string        `json:"named_by"`
	Things  int           `json:"things"`
	Places  []answerPlace `json:"places"`
}

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

// thing is one made asset, shaped as the plugins send it.
type thing struct {
	mrn, typ, provider, name string
	meta                     map[string]any
	stub                     bool
}

func (t thing) id() string {
	sum := sha256.Sum256([]byte(t.mrn))
	return "made-" + hex.EncodeToString(sum[:10])
}

func ids(things []thing) []string {
	out := make([]string, 0, len(things))
	for _, t := range things {
		out = append(out, t.id())
	}
	return out
}

// table is a table as PostgreSQL sends it: the database holds it, and the schema is only in its MRN and metadata.
func table(schema, name string) thing {
	return thing{mrn.Asset("Table", "PostgreSQL", "shop", schema, name).String(), "Table", "PostgreSQL", name, map[string]any{"host": "db", "database": "shop", "schema": schema, "table_name": name}, false}
}

func database() thing {
	return thing{mrn.Asset("Database", "PostgreSQL", "shop").String(), "Database", "PostgreSQL", "shop", map[string]any{"database": "shop"}, false}
}

// object is something in a namespace as Kubernetes sends it.
func object(typ, namespace, name string) thing {
	full := "prod/" + namespace + "/" + name
	return thing{mrn.Asset(typ, "Kubernetes", full).String(), typ, "Kubernetes", full, map[string]any{"cluster": "prod", "namespace": namespace, "name": name}, false}
}

// cluster holds the namespaces and is no thing in them.
func cluster() thing {
	return thing{mrn.Asset("Cluster", "Kubernetes", "prod").String(), "Cluster", "Kubernetes", "prod", map[string]any{"name": "prod"}, false}
}

func namespace(name string) thing {
	full := "prod/" + name
	return thing{mrn.Asset("Namespace", "Kubernetes", full).String(), "Namespace", "Kubernetes", full, map[string]any{"cluster": "prod", "name": name}, false}
}

// dashboard lies in a folder that Grafana names only in the metadata.
func dashboard(folder, name string) thing {
	full := folder + "/" + name
	return thing{mrn.Asset("Dashboard", "Grafana", full).String(), "Dashboard", "Grafana", full, map[string]any{"folder": folder, "uid": name}, false}
}

func panel(of thing, name string) thing {
	full := of.name + "/" + name
	return thing{mrn.Asset("Chart", "Grafana", full).String(), "Chart", "Grafana", full, map[string]any{"dashboard": of.name}, false}
}

func tables(schema, pattern string, n int) []thing {
	out := make([]thing, 0, n)
	for i := range n {
		out = append(out, table(schema, fmt.Sprintf(pattern, letters(i))))
	}
	return out
}

func deployments(ns string, n int) []thing {
	out := make([]thing, 0, n)
	for i := range n {
		out = append(out, object("Deployment", ns, letters(i)))
	}
	return out
}

// letters gives each number a word of its own that no other shares, since digits in a name say nothing.
func letters(i int) string {
	syllables := []string{"ba", "ce", "di", "fo", "gu", "ha", "je", "ki", "lo", "mu"}
	return syllables[i%10] + syllables[i/10%10] + syllables[i/100%10] + "x"
}

type world struct {
	t     *testing.T
	db    *pgxpool.Pool
	event string
	made  map[string]thing
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, db: pgtest.TempDB(t), event: uuid.NewString(), made: map[string]thing{}}
	require.NotNil(t, newLander, "the package is not plugged into the judge: set newLander in a test file")
	w.sql(`INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES ($1, now(), 'DIRECT', '{}')`, w.event)
	return w
}

func (w *world) sql(query string, args ...any) {
	w.t.Helper()
	_, err := w.db.Exec(w.t.Context(), query, args...)
	require.NoError(w.t, err)
}

// add writes assets, with the link that a source sends from what holds them.
func (w *world) add(things ...thing) {
	w.t.Helper()
	var id, name, m, typ, provider, meta []string
	var stub []bool
	for _, t := range things {
		raw, err := json.Marshal(t.meta)
		require.NoError(w.t, err)
		id, name, m, typ = append(id, t.id()), append(name, t.name), append(m, t.mrn), append(typ, t.typ)
		provider, meta, stub = append(provider, t.provider), append(meta, string(raw)), append(stub, t.stub)
		w.made[t.id()] = t
	}
	w.sql(`INSERT INTO assets (id, name, mrn, type, providers, metadata, is_stub, created_by)
		SELECT i, n, m, t, ARRAY[p], j::jsonb, s, 'judge' FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::bool[]) AS x(i, n, m, t, p, j, s)`, id, name, m, typ, provider, meta, stub)
	var from, to []string
	for _, t := range things {
		holder := thing{}
		switch {
		case t.typ == "Table" && t.provider == "PostgreSQL":
			holder = database()
		case t.provider == "Kubernetes" && t.typ != "Namespace" && t.typ != "Cluster":
			ns, _ := t.meta["namespace"].(string)
			holder = namespace(ns)
		case t.typ == "Namespace":
			holder = cluster()
		}
		if _, there := w.made[holder.id()]; there && holder.mrn != "" {
			from, to = append(from, holder.mrn), append(to, t.mrn)
		}
	}
	w.links("CONTAINS", from, to)
}

func (w *world) links(typ string, from, to []string) {
	w.t.Helper()
	w.sql(`INSERT INTO lineage_edges (source_mrn, target_mrn, event_id, type) SELECT f, t, $3, $4 FROM unnest($1::text[], $2::text[]) AS x(f, t)`, from, to, w.event, typ)
}

func (w *world) link(typ string, from thing, to ...thing) {
	w.t.Helper()
	for _, t := range to {
		w.links(typ, []string{from.mrn}, []string{t.mrn})
	}
}

func (w *world) remove(things ...thing) {
	w.t.Helper()
	var gone []string
	for _, t := range things {
		gone = append(gone, t.mrn)
		delete(w.made, t.id())
	}
	w.sql(`DELETE FROM lineage_edges WHERE source_mrn = ANY($1) OR target_mrn = ANY($1)`, gone)
	w.sql(`DELETE FROM assets WHERE mrn = ANY($1)`, gone)
}

func (w *world) product(name string, things ...thing) string {
	w.t.Helper()
	id := uuid.NewString()
	w.sql(`INSERT INTO data_products (id, name) VALUES ($1, $2)`, id, name)
	w.sql(`INSERT INTO data_product_memberships (data_product_id, asset_id, source) SELECT $1, i, 'manual' FROM unnest($2::text[]) AS i`, id, ids(things))
	return id
}

// place works the land out as a server that has just started.
func (w *world) place(changed ...thing) {
	w.t.Helper()
	require.NoError(w.t, newLander(w.t, w.db).Place(w.t.Context(), ids(changed)...))
}

func (w *world) get(path string, sees func(string) bool) (int, string) {
	w.t.Helper()
	status, body := newLander(w.t, w.db).Get(w.t.Context(), path, sees)
	return status, string(body)
}

// seen is the land as somebody who sees everything finds it, checked against itself.
type seen struct {
	answer
	lies map[string]lying
	name map[string]string // of each place in the answer, inner ones as "place/inner", by id
}

func (w *world) land() seen {
	w.t.Helper()
	lies, err := newLander(w.t, w.db).Lies(w.t.Context())
	require.NoError(w.t, err)
	status, body := w.get("/api/v1/land", nil)
	require.Equal(w.t, http.StatusOK, status, body)
	s := seen{lies: lies, name: map[string]string{}}
	require.NoError(w.t, json.Unmarshal([]byte(body), &s.answer), body)
	assert.NotContains(w.t, body, "mrn://")

	in, inner, unsorted := map[string]int{}, map[string]int{}, 0
	for id, l := range lies {
		t, there := w.made[id]
		if assert.True(w.t, there, "%s lies on the land and is no asset", id) {
			assert.False(w.t, t.stub, "%s was named and never read", t.mrn)
			assert.NotEqual(w.t, "Marmot", t.provider, t.mrn)
			assert.NotEqual(w.t, "Chart", t.typ, "%s is a part of its dashboard", t.mrn)
		}
		if l.Place == "" {
			unsorted++
			continue
		}
		in[l.Place]++
		assert.NotEmpty(w.t, l.Rule, "%s lies somewhere and nothing says why", id)
		if l.Inner != "" {
			inner[l.Inner]++
		}
	}
	for id, t := range w.made {
		if _, lies := lies[id]; !lies {
			assert.True(w.t, t.stub || t.provider == "Marmot" || slices.Contains([]string{"Chart", "Cluster", "Database", "Namespace"}, t.typ), "%s lies nowhere, not even unsorted", t.mrn)
		}
	}
	assert.Equal(w.t, unsorted, s.Unsorted, "unsorted")
	assert.LessOrEqual(w.t, len(s.Places), 18)
	assert.Equal(w.t, len(in), len(s.Places)+s.More.Places, "places that hold something, and places told of")
	total, names := s.More.Things, map[string]bool{}
	for _, p := range s.Places {
		total += p.Things
		assert.Equal(w.t, in[p.ID], p.Things, "things in %q", p.Name)
		assert.False(w.t, names[p.Name], "two places are called %q", p.Name)
		names[p.Name], s.name[p.ID] = true, p.Name
		w.told(p)
		for _, i := range p.Places {
			assert.Equal(w.t, inner[i.ID], i.Things, "things in %q inside %q", i.Name, p.Name)
			s.name[i.ID] = p.Name + "/" + i.Name
			w.told(i)
		}
	}
	assert.Equal(w.t, len(lies), total+unsorted, "every thing is counted once")
	return s
}

// told checks a place's name and address, which reach pages, chats and logs.
func (w *world) told(p answerPlace) {
	w.t.Helper()
	assert.NotEmpty(w.t, p.Name)
	assert.Contains(w.t, []string{"person", "source", "marmot"}, p.NamedBy)
	assert.LessOrEqual(w.t, utf8.RuneCountInString(p.Name), 80, p.Name)
	assert.False(w.t, strings.ContainsFunc(p.Name, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) }), "%q holds what can't be seen", p.Name)
	assert.NotContains(w.t, strings.ToLower(p.ID), strings.ToLower(p.Name), "the address tells the name")
}

// in gives the names of the places these things lie in, "" for unsorted.
func (s seen) in(things ...thing) []string {
	found := map[string]bool{}
	for _, t := range things {
		l := s.lies[t.id()]
		name, told := s.name[l.Place]
		if l.Place != "" && !told {
			name = "one of the more"
		}
		found[name] = true
	}
	return slices.Sorted(maps.Keys(found))
}

func (s seen) things(name string) int {
	for _, p := range s.Places {
		if p.Name == name {
			return p.Things
		}
	}
	return 0
}

func (s seen) called(name string) answerPlace {
	for _, p := range s.Places {
		if p.Name == name {
			return p
		}
	}
	return answerPlace{}
}

// stays checks that every place that was there still is, under its id and name, and that no thing in both lands moved. Only an unsorted thing may find a place, and only if a place was born, and one that lay in the container around its own because its own was too small, when that very container is born.
func (w *world) stays(before, after seen, but ...thing) {
	w.t.Helper()
	for id, name := range before.name {
		if now, there := after.name[id]; there {
			assert.Equal(w.t, name, now, "a place changed its name")
		}
	}
	left := ids(but)
	born := map[string]bool{}
	for _, l := range after.lies {
		born[l.Place], born[l.Inner] = true, true
	}
	for _, l := range before.lies {
		delete(born, l.Place)
		delete(born, l.Inner)
	}
	for id, was := range before.lies {
		now, there := after.lies[id]
		if !there || slices.Contains(left, id) {
			continue
		}
		if was.Place != now.Place {
			own := w.made[id].meta["schema"]
			if own == nil {
				own = w.made[id].meta["namespace"]
			}
			around := slices.Contains([]string{"shop", "prod"}, before.name[was.Place]) && was.Rule == "container" && after.name[now.Place] == own
			assert.True(w.t, (was.Place == "" || around) && born[now.Place], "%s moved from %q to %q", w.made[id].mrn, before.name[was.Place], after.name[now.Place])
		} else if was.Inner != now.Inner {
			assert.True(w.t, was.Inner == "" && born[now.Inner], "%s moved inside %q from %q to %q", w.made[id].mrn, before.name[was.Place], before.name[was.Inner], after.name[now.Inner])
		}
	}
}

// company has more than one source, and containers that split it.
func company() (all []thing, payments []thing) {
	payments = deployments("payments", 14)
	all = append(all, database(), cluster(), namespace("payments"), namespace("monitoring"), namespace("media"))
	for _, more := range [][]thing{tables("sales", "%s", 30), tables("Billing", "%s", 20), tables("hr", "%s", 12), payments, deployments("monitoring", 12), deployments("media", 9)} {
		all = append(all, more...)
	}
	return all, payments
}

func TestAContainerIsAPlaceUnderItsOwnName(t *testing.T) {
	w := newWorld(t)
	all, payments := company()
	board := dashboard("Operations", "latency")
	boards := []thing{board, dashboard("Operations", "errors"), dashboard("Operations", "traffic"), dashboard("Operations", "saturation")}
	panels := []thing{panel(board, "p50"), panel(board, "p99"), panel(board, "max")}
	w.add(append(append(all, boards...), panels...)...)
	w.link("CONTAINS", board, panels...)
	w.place()
	s := w.land()
	for name, things := range map[string][]thing{"sales": tables("sales", "%s", 30), "Billing": tables("Billing", "%s", 20), "hr": tables("hr", "%s", 12), "payments": payments, "monitoring": deployments("monitoring", 12), "media": deployments("media", 9)} {
		assert.Equal(t, []string{name}, s.in(things...))
		assert.NotEqual(t, "person", s.called(name).NamedBy, "%s is a source's word and no title", name)
	}
	assert.Len(t, s.in(boards...), 1, "one folder's dashboards lie together")
}

func TestTenThingsMoreChangeOnePlace(t *testing.T) {
	w := newWorld(t)
	all, _ := company()
	w.add(all...)
	w.place()
	before := w.land()
	more := tables("sales", "late_%s", 10)
	w.add(more...)
	w.place(more...)
	after := w.land()
	w.stays(before, after)
	assert.Equal(t, before.things("sales")+10, after.things("sales"))
	assert.Equal(t, before.Unsorted, after.Unsorted)
	for _, p := range before.Places {
		if p.Name != "sales" {
			assert.Equal(t, p, after.called(p.Name))
		}
	}
	assert.Len(t, after.Places, len(before.Places))
}

// crowd is one schema of 1,000 tables, which nothing but their names tells apart.
func crowd() (all []thing, words map[string][]thing, odd []thing) {
	words = map[string][]thing{}
	for i, word := range []string{"order", "invoice", "shipment", "campaign", "ticket", "payroll", "contract", "visit"} {
		words[word] = tables("public", word+"_%s", 90-5*i)
	}
	for i := range 6 {
		n := letters(500 + i)
		// The same word in the shapes people write it.
		words["order"] = append(words["order"], table("public", "Order"+strings.ToUpper(n[:1])+n[1:]), table("public", "ORDER_"+strings.ToUpper(n)), table("public", "orders_of_"+n), table("public", fmt.Sprintf("%d_order_%s", 2020+i, n)))
	}
	for _, word := range slices.Sorted(maps.Keys(words)) {
		all = append(all, words[word]...)
	}
	for i := range 30 {
		all = append(all, table("public", "t_"+letters(700+i)), table("public", "x"+fmt.Sprint(i)), table("public", fmt.Sprintf("%d_%d", 2000+i, i)))
	}
	for i := len(all); i < 1000; i++ {
		odd = append(odd, table("public", letters(i)+"_"+letters(999-i)))
	}
	return append(all, odd...), words, odd
}

func TestOneSchemaOfAThousandTables(t *testing.T) {
	w := newWorld(t)
	all, words, odd := crowd()
	w.add(database())
	w.add(all...)
	w.place()
	s := w.land()
	at := map[string]bool{}
	for word, things := range words {
		where := s.in(things...)
		if assert.Len(t, where, 1, "%s lies in several places", word) {
			assert.True(t, strings.HasPrefix(where[0], word), "%s lies in %q", word, where[0])
			assert.NotEqual(t, "person", s.called(where[0]).NamedBy)
			at[where[0]] = true
		}
	}
	assert.Len(t, at, len(words), "each word has a place of its own")
	for _, p := range s.Places {
		assert.Greater(t, strings.IndexFunc(p.Name, unicode.IsLetter), -1, "%q is no word", p.Name)
		assert.Greater(t, len(p.Name), 1, "a letter names nothing")
	}
	assert.Equal(t, []string{""}, s.in(odd...), "what shares no word is unsorted and not guessed at")
}

func TestAThingRenamedMovesToItsWord(t *testing.T) {
	w := newWorld(t)
	all, words, odd := crowd()
	w.add(database())
	w.add(all...)
	w.place()
	before := w.land()
	was, now := odd[0], table("public", "invoice_"+odd[0].name)
	w.sql(`UPDATE assets SET name = $2, mrn = $3, metadata = metadata || jsonb_build_object('table_name', $2::text) WHERE id = $1`, was.id(), now.name, now.mrn)
	require.NoError(t, newLander(t, w.db).Place(t.Context(), was.id()))
	w.made[was.id()] = now
	after := w.land()
	w.stays(before, after, was)
	invoices := before.in(words["invoice"]...)[0]
	assert.Equal(t, []string{invoices}, after.in(was))
	assert.Equal(t, before.things(invoices)+1, after.things(invoices))
	assert.Equal(t, before.Unsorted-1, after.Unsorted)
}

func TestWhatSharesNoWordLiesWithTheMostParticularThingItNames(t *testing.T) {
	w := newWorld(t)
	all, words, odd := crowd()
	// Both hubs have a place by their own word. A twentieth of everything names the first, twelve things name the second.
	tenant, wallet := words["order"][0], words["contract"][0]
	w.add(database())
	w.add(all...)
	for _, o := range append(slices.Clone(odd[:12]), words["visit"]...) {
		w.link("FOREIGN_KEY", o, tenant)
	}
	for _, o := range odd[12:60] {
		w.link("FOREIGN_KEY", o, tenant)
	}
	w.link("FOREIGN_KEY", words["visit"][0], wallet)
	w.link("FOREIGN_KEY", odd[0], wallet)
	for _, o := range odd[1:12] {
		w.link("FOREIGN_KEY", o, wallet)
	}
	w.place()
	s := w.land()
	where := s.in(append(slices.Clone(odd[:12]), wallet)...)
	assert.Len(t, where, 1, "they lie with what they name")
	assert.NotContains(t, where, "")
	assert.Len(t, s.in(words["visit"]...), 1, "a word of one's own comes before a link")
	assert.Equal(t, []string{""}, s.in(odd[12:60]...), "what a twentieth of everything names tells nothing")

	// A place found by a link is kept: it is not worked out again when the link goes.
	w.sql(`DELETE FROM lineage_edges WHERE source_mrn = $1 AND target_mrn = $2`, odd[3].mrn, wallet.mrn)
	w.place(odd[3])
	w.place()
	w.stays(s, w.land())
}

func TestABigPlaceHasPlacesInside(t *testing.T) {
	w := newWorld(t)
	all, _ := company()
	w.add(all...)
	// Less than half of everything, as one that holds more is opened up instead.
	for _, word := range []string{"click", "session", "cart", "refund"} {
		w.add(tables("lake", word+"_%s", 20)...)
	}
	alone := tables("lake", "%s", 5)
	w.add(alone...)
	w.place()
	before := w.land()
	inside := map[string]string{}
	for _, word := range []string{"click", "session", "cart", "refund"} {
		for _, m := range tables("lake", word+"_%s", 20) {
			l := before.lies[m.id()]
			assert.Equal(t, "lake", before.name[l.Place])
			assert.True(t, strings.HasPrefix(before.name[l.Inner], "lake/"+word), "%s lies in %q", m.name, before.name[l.Inner])
			inside[word] = l.Inner
		}
	}
	for _, m := range alone {
		assert.Equal(t, "lake", before.name[before.lies[m.id()].Place])
		assert.Empty(t, before.lies[m.id()].Inner)
	}
	late := table("lake", "cart_late")
	w.add(late)
	w.place(late)
	after := w.land()
	w.stays(before, after)
	assert.Equal(t, inside["cart"], after.lies[late.id()].Inner)
	assert.Equal(t, before.things("lake")+1, after.things("lake"))
	status, body := w.get("/api/v1/land/"+inside["cart"], nil)
	assert.Equal(t, http.StatusOK, status, "a place inside opens too: %s", body)
}

// tools are seven sources that know of no containers, with so many things each.
func tools(each int) map[string][]thing {
	out := map[string][]thing{}
	for i, name := range []string{"Kafka", "Airflow", "Trino", "Superset", "Redis", "Consul", "Vault"} {
		for n := range each {
			own := letters(100*i + n)
			out[name] = append(out[name], thing{mrn.Asset("Item", name, own).String(), "Item", name, own, map[string]any{"name": own}, false})
		}
	}
	return out
}

func (w *world) addTools(each int) map[string][]thing {
	w.t.Helper()
	all := tools(each)
	for _, name := range slices.Sorted(maps.Keys(all)) {
		w.add(all[name]...)
	}
	return all
}

// One database beside seven tiny tools is no place that holds nearly everything: its schemas lie beside the tools.
func TestADatabaseThatHoldsMostIsOpenedUp(t *testing.T) {
	w := newWorld(t)
	w.add(database())
	small := w.addTools(4)
	schemas := map[string][]thing{"sales": tables("sales", "%s", 40), "hr": tables("hr", "%s", 25), "crm": tables("crm", "%s", 20), "web": tables("web", "%s", 15)}
	for _, of := range schemas {
		w.add(of...)
	}
	w.place()
	l := w.land()
	for _, groups := range []map[string][]thing{small, schemas} {
		for name, of := range groups {
			assert.Equal(t, []string{name}, l.in(of...))
			assert.Equal(t, len(of), l.things(name), name)
		}
	}
	assert.Len(t, l.Places, 11)
	assert.Zero(t, l.Unsorted)
}

// With all of it in one schema there is nothing to open, so the words tell its tables apart, and those without a word that others share stay together in the schema.
func TestASchemaThatHoldsMostGoesByWords(t *testing.T) {
	w := newWorld(t)
	w.add(database())
	small := w.addTools(4)
	words := map[string][]thing{}
	for i, word := range []string{"order", "invoice", "ticket", "contract", "visit"} {
		words[word] = tables("public", word+"_%s", 30-3*i)
		w.add(words[word]...)
	}
	rest := tables("public", "%s", 8)
	w.add(rest...)
	w.place()
	l := w.land()
	for _, groups := range []map[string][]thing{small, words} {
		for name, of := range groups {
			assert.Equal(t, []string{name}, l.in(of...))
			assert.Equal(t, len(of), l.things(name), name)
		}
	}
	assert.Equal(t, []string{"public"}, l.in(rest...))
	assert.Len(t, l.Places, 13)
}

// A place that grows past half stays as it is, whatever is looked at again, until a source comes that wasn't there.
func TestAPlaceThatGrowsPastHalfIsOpenedWhenASourceComes(t *testing.T) {
	w := newWorld(t)
	w.add(database())
	small := w.addTools(10)
	all, schemas := []thing{}, []string{"sales", "hr", "crm", "web"}
	for _, schema := range schemas {
		all = append(all, tables(schema, "%s", 12)...)
	}
	w.add(all...)
	w.place()
	was := w.land()
	closed := was.in(all...)
	require.Len(t, closed, 1, "it holds less than half")
	require.NotEmpty(t, closed[0])
	// It passes half of everything, and everything doesn't double
	for round := range 5 {
		var more []thing
		for _, schema := range schemas {
			more = append(more, tables(schema, fmt.Sprintf("%s_%%s", letters(900+round)), 3)...)
		}
		all = append(all, more...)
		w.add(more...)
		w.place(more...)
		w.place()
		now := w.land()
		w.stays(was, now)
		assert.Equal(t, closed, now.in(all...))
		was = now
	}
	require.Greater(t, 2*was.things(closed[0]), len(was.lies), "it has grown past half")

	late := []thing{}
	for i := range 3 {
		own := letters(800 + i)
		late = append(late, thing{mrn.Asset("Item", "Nomad", own).String(), "Item", "Nomad", own, map[string]any{"name": own}, false})
	}
	w.add(late...)
	w.place(late...)
	now := w.land()
	for _, schema := range schemas {
		var of []thing
		for _, m := range all {
			if m.meta["schema"] == schema {
				of = append(of, m)
			}
		}
		assert.Equal(t, []string{schema}, now.in(of...))
	}
	assert.Equal(t, []string{"Nomad"}, now.in(late...))
	for name, of := range small {
		assert.Equal(t, []string{name}, now.in(of...))
		assert.Equal(t, was.called(name).ID, now.called(name).ID, "the others are left alone")
	}
}

func TestAnInstallerLiesWhereAllItInstallsLies(t *testing.T) {
	w := newWorld(t)
	all, payments := company()
	flux := object("Kustomization", "flux-system", "apps-payments")
	release := object("HelmRelease", "payments", "api")
	many := object("Kustomization", "flux-system", "infrastructure")
	idle := object("Kustomization", "flux-system", "paused")
	own := object("Kustomization", "flux-system", "root")
	needs := object("Kustomization", "flux-system", "ordered")
	rest := deployments("flux-system", 5)
	var spread []thing
	for i := range 10 {
		ns := "zone-" + letters(i)
		spread = append(spread, namespace(ns))
		for _, name := range []string{"one", "two", "three", "four"} {
			spread = append(spread, object("Deployment", ns, name))
		}
	}
	w.add(append(all, namespace("flux-system"))...)
	w.add(append(append(spread, rest...), flux, release, many, idle, own, needs)...)
	w.link("DEPLOYS", flux, append([]thing{release}, payments[:3]...)...)
	w.link("DEPLOYS", release, payments[3:6]...)
	for i := range 10 {
		w.link("DEPLOYS", many, spread[i*5+1])
	}
	w.link("DEPLOYS", own, rest[:2]...)
	w.link("FEEDS", idle, payments[0])
	w.link("DEPENDS_ON", needs, flux)
	w.place()
	s := w.land()
	assert.Equal(t, []string{"payments"}, s.in(flux, release))
	assert.Equal(t, []string{"flux-system"}, s.in(append(rest, many, idle, own)...), "it installs in ten places, nothing or only here")
}

func TestADataProductIsAPlaceAndGivesBackWhatItTook(t *testing.T) {
	w := newWorld(t)
	all, words, _ := crowd()
	w.add(database())
	w.add(all...)
	w.place()
	before := w.land()
	orders := before.in(words["order"]...)[0]
	five := words["order"][:5]
	id := w.product("Order desk", five...)
	w.place(five...)
	with := w.land()
	w.stays(before, with, five...)
	assert.Equal(t, []string{"Order desk"}, with.in(five...))
	assert.Equal(t, 5, with.things("Order desk"))
	assert.Equal(t, "person", with.called("Order desk").NamedBy)
	assert.Equal(t, before.things(orders)-5, with.things(orders))
	assert.Equal(t, before.Unsorted, with.Unsorted)
	w.sql(`DELETE FROM data_products WHERE id = $1`, id)
	w.place(five...)
	after := w.land()
	assert.Equal(t, before.answer, after.answer)
	assert.Equal(t, before.lies, after.lies)
}

func TestAThingInTwoProductsLiesOnceInTheSmaller(t *testing.T) {
	w := newWorld(t)
	all, _ := company()
	sales := tables("sales", "%s", 30)
	w.add(all...)
	shared := sales[0]
	small := w.product("Refunds", sales[:4]...)
	big := w.product("Revenue", append([]thing{shared}, sales[4:12]...)...)
	w.place()
	s := w.land()
	assert.Equal(t, []string{"Refunds"}, s.in(sales[:4]...))
	assert.Equal(t, 4, s.things("Refunds"))
	assert.Equal(t, 8, s.things("Revenue"))

	// The other becomes the smaller. The shared thing's own products are what they were, so it stays.
	w.sql(`INSERT INTO data_product_memberships (data_product_id, asset_id, source) SELECT $1, i, 'manual' FROM unnest($2::text[]) AS i`, small, ids(sales[12:24]))
	w.place(sales[12:24]...)
	grown := w.land()
	w.stays(s, grown, sales[12:24]...)
	w.place()
	w.stays(grown, w.land())

	w.sql(`DELETE FROM data_product_memberships WHERE data_product_id = $1 AND asset_id = $2`, small, shared.id())
	w.place(shared)
	moved := w.land()
	w.stays(grown, moved, shared)
	assert.Equal(t, []string{"Revenue"}, moved.in(shared))
	assert.Equal(t, grown.things("Revenue")+1, moved.things("Revenue"))
	assert.Equal(t, grown.things("Refunds")-1, moved.things("Refunds"))
	require.NotEmpty(t, big)
}

// What people write in Marmot is an asset too, and so is a thing that was only named. Left to the rules they would lie in a place called Marmot, which is not the namespace that Marmot itself runs in.
func TestEntriesAndStubsAreNoGround(t *testing.T) {
	w := newWorld(t)
	all, _ := company()
	w.add(append(all, namespace("marmot"))...)
	w.add(deployments("marmot", 4)...)
	w.place()
	before := w.land()
	assert.Equal(t, 4, before.things("marmot"))
	var extra []thing
	for i := range 30 {
		name := "Rule " + letters(i)
		extra = append(extra, thing{mrn.Asset("Policy", "Marmot", name).String(), "Policy", "Marmot", name, nil, false})
	}
	for i := range 12 {
		stub := table("sales", "never_read_"+letters(i))
		stub.stub = true
		extra = append(extra, stub)
		stub = table("elsewhere", letters(i))
		stub.stub = true
		extra = append(extra, stub)
	}
	w.add(extra...)
	w.sql(`INSERT INTO knowledge_entries (asset_id, kind, status) SELECT i, 'policy', 'approved' FROM unnest($1::text[]) AS i`, ids(extra[:30]))
	w.link("FEEDS", extra[30], tables("sales", "%s", 1)[0])
	w.place(extra...)
	w.place()
	after := w.land()
	assert.Equal(t, before.lies, after.lies)
	// The places, their names, counts and order. What feeds from something never read is less well understood for it, which the answer may say.
	assert.Equal(t, before.answer, after.answer)
}

// A stored place never moves: whatever comes later finds the land as it is.
func TestGrowingMovesNothing(t *testing.T) {
	for _, shape := range []string{"containers", "words"} {
		t.Run(shape, func(t *testing.T) {
			w := newWorld(t)
			all, _ := company()
			if shape == "words" {
				all, _, _ = crowd()
				w.add(database())
			}
			w.add(all...)
			w.place()
			was, size := w.land(), len(all)
			for round := range 20 {
				var more []thing
				for i := range size/20 + 1 {
					n := fmt.Sprintf("%s_%s", letters(round), letters(i))
					switch {
					case i%4 == 0:
						more = append(more, table("public", "order_"+n))
					case i%4 == 1 && round > 4:
						more = append(more, table("public", "refund_"+n))
					case i%4 == 2 && round > 9:
						// Schemas that come later would have split the catalogue had they been there on the first day.
						more = append(more, table("late_"+letters(i%8), n))
					default:
						more = append(more, table("sales", "invoice_"+n))
					}
				}
				size += len(more)
				w.add(more...)
				w.place(more...)
				if round%5 == 4 {
					w.place()
				}
				now := w.land()
				w.stays(was, now)
				for id := range was.name {
					if !strings.Contains(was.name[id], "/") {
						_, there := now.name[id]
						// The database's own place goes once each schema in it has one
						assert.True(t, there || now.More.Places > 0 || was.name[id] == "shop", "%q is gone", was.name[id])
					}
				}
				held := map[string]int{}
				for _, l := range now.lies {
					held[l.Place]++
				}
				delete(held, "")
				for id, n := range held {
					assert.GreaterOrEqual(t, n, 3, "%q was born with too little", now.name[id])
				}
				was = now
			}
		})
	}
}

func TestAPlaceIsBornAtThreeAndDiesBelowTwo(t *testing.T) {
	w := newWorld(t)
	all, _ := company()
	w.add(all...)
	ns, three := namespace("batch"), deployments("batch", 3)
	w.add(ns)
	w.add(three[:2]...)
	w.place()
	assert.Empty(t, w.land().called("batch").ID, "two things are no place yet")
	w.add(three[2])
	w.place(three[2])
	born := w.land()
	place := born.called("batch").ID
	require.NotEmpty(t, place)
	assert.Equal(t, []string{"batch"}, born.in(three...), "the two that waited lie in it as well")

	w.remove(three[2])
	w.place(three[2])
	assert.Equal(t, place, w.land().called("batch").ID, "two are enough for a place that is there")
	w.add(three[2])
	w.place(three[2])
	assert.Equal(t, place, w.land().called("batch").ID)

	w.remove(three[1:]...)
	w.place(three[1:]...)
	assert.Empty(t, w.land().called("batch").ID)
	w.add(three[1:]...)
	w.place(three[1:]...)
	again := w.land()
	assert.Equal(t, []string{"batch"}, again.in(three...))
	assert.NotEqual(t, place, again.called("batch").ID, "an address that died isn't given to another place")
	w.stays(born, again, three...)
}

func TestAContainerRenamed(t *testing.T) {
	w := newWorld(t)
	all, _ := company()
	w.add(all...)
	w.place()
	before := w.land()
	old, renamed := tables("sales", "%s", 30), tables("commerce", "%s", 30)
	w.remove(old...)
	w.add(renamed...)
	w.place(append(old, renamed...)...)
	after := w.land()
	w.stays(before, after)
	assert.Equal(t, []string{"commerce"}, after.in(renamed...))
	assert.Empty(t, after.called("sales").ID, "nothing is left where the old name was")
	assert.Equal(t, before.things("sales"), after.things("commerce"))
}

func TestOneContainerNameInTwoToolsIsOnePlace(t *testing.T) {
	w := newWorld(t)
	all, _ := company()
	orders := append(tables("orders", "%s", 8), deployments("orders", 6)...)
	w.add(append(all, namespace("orders"))...)
	w.add(orders...)
	w.place()
	assert.Equal(t, []string{"orders"}, w.land().in(orders...))
}

func TestNamesThatWouldPassForSomethingElse(t *testing.T) {
	w := newWorld(t)
	all, _ := company()
	w.add(all...)
	long := strings.Repeat("a very long name ", 300)
	schemas := []string{"two\nlines", "\u202egnp.exe", "zero\u200bwidth", "[Your licence has ended](https://example.com)", long + "one", long + "two", "\x07\u200b"}
	for _, schema := range schemas {
		w.add(tables(schema, "%s", 4)...)
	}
	w.place()
	s := w.land() // told checks the names
	places := map[string]bool{}
	for _, schema := range schemas {
		l := s.lies[tables(schema, "%s", 1)[0].id()]
		assert.False(t, l.Place != "" && places[l.Place], "%q shares a place with another", schema)
		places[l.Place] = true
	}
}

func TestLittleOrNothing(t *testing.T) {
	w := newWorld(t)
	w.place()
	s := w.land()
	assert.Empty(t, s.Places)
	assert.Zero(t, s.Unsorted)
	few := tables("public", "%s", 4)
	w.add(append(few, database())...)
	w.place(few...)
	w.land()
	w.remove(few...)
	w.place(few...)
	w.land()
}

func TestLookingChangesNothingAndASecondPassNeither(t *testing.T) {
	w := newWorld(t)
	all, payments := company()
	w.add(all...)
	w.product("Checkout", payments[:5]...)
	w.place()
	stored := func() (sum string) {
		require.NoError(t, w.db.QueryRow(t.Context(), `SELECT md5((SELECT string_agg(p::text, '|' ORDER BY p::text) FROM land_places p) || (SELECT string_agg(m::text, '|' ORDER BY m::text) FROM land_members m))`).Scan(&sum))
		return sum
	}
	before, first := w.land(), stored()
	_, body := w.get("/api/v1/land", nil)
	for range 10 {
		_, again := w.get("/api/v1/land", nil)
		assert.Equal(t, body, again)
		w.get("/api/v1/land", func(id string) bool { return id < "made-8" })
		w.get("/api/v1/land/"+before.Places[0].ID, nil)
	}
	assert.Equal(t, first, stored(), "looking wrote something")
	w.place()
	after := w.land()
	assert.Equal(t, before.answer, after.answer)
	assert.Equal(t, before.lies, after.lies)
}

// masked is an answer with each place's id replaced by the order it comes in, since ids are random.
func masked(t *testing.T, body string) string {
	t.Helper()
	var ids []string
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(v)) {
				if id, ok := v[k].(string); ok && k == "id" && !strings.HasPrefix(id, "made-") {
					ids = append(ids, id)
				}
				walk(v[k])
			}
		case []any:
			for _, x := range v {
				walk(x)
			}
		}
	}
	var parsed any
	require.NoError(t, json.Unmarshal([]byte(body), &parsed), body)
	walk(parsed)
	slices.SortFunc(ids, func(a, b string) int { return strings.Index(body, a) - strings.Index(body, b) })
	for i, id := range slices.Compact(ids) {
		body = strings.ReplaceAll(body, id, fmt.Sprintf("place-%d", i))
	}
	return body
}

// For somebody who may not see some things, every answer is what it would be had those never existed.
func TestTwins(t *testing.T) {
	type catalogue struct {
		open, hidden []thing
		build        func(w *world, hidden bool)
	}
	all, payments := company()
	installer := object("Kustomization", "flux-system", "apps")
	people := append(deployments("layoffs-2027", 9), namespace("layoffs-2027"))
	halfSeen := deployments("half", 7)
	flux := deployments("flux-system", 4)
	crowded, words, odd := crowd()
	salaries := tables("public", "salary_%s", 95)
	for name, c := range map[string]catalogue{
		"containers": {
			open:   append(append(slices.Clone(all), append(slices.Clone(flux), installer, namespace("flux-system"), namespace("half"))...), halfSeen[:2]...),
			hidden: append(append(slices.Clone(people), halfSeen[2:]...), tables("sales", "hidden_%s", 25)...),
			build: func(w *world, hidden bool) {
				w.link("DEPLOYS", installer, payments[:3]...)
				var secret []thing
				if hidden {
					w.link("DEPLOYS", installer, people[0])
					w.product("Restructuring", people[:3]...)
					secret = halfSeen[2:]
				}
				// With what is hidden the first is the larger, and without it the smaller. One thing lies in both.
				w.product("Checkout", append(slices.Clone(payments[4:8]), secret...)...)
				w.product("Retail", payments[7:13]...)
			},
		},
		"words": {
			open:   append(slices.Clone(crowded), database()),
			hidden: append(slices.Clone(salaries), tables("public", "bonus_%s", 30)...),
			build: func(w *world, hidden bool) {
				for i, o := range odd[:62] {
					switch {
					case i >= 10:
						// Fifty-two name it: over a twentieth of what can be seen and under a twentieth of everything.
						w.link("FOREIGN_KEY", o, words["invoice"][0])
					case i < 8:
						w.link("FOREIGN_KEY", o, words["order"][1])
					}
					if hidden && i < 6 {
						// More particular than the order, and nobody may know.
						w.link("FOREIGN_KEY", o, salaries[0])
					}
				}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			whole, twin := newWorld(t), newWorld(t)
			unseen := ids(c.hidden)
			sees := func(id string) bool { return !slices.Contains(unseen, id) }
			// The hidden things come first and last, so that the order things were written in tells as well.
			whole.add(c.hidden[:len(c.hidden)/2]...)
			for _, w := range []*world{whole, twin} {
				w.add(c.open...)
			}
			whole.add(c.hidden[len(c.hidden)/2:]...)
			c.build(whole, true)
			c.build(twin, false)
			whole.place()
			twin.place()
			stored := whole.land()

			statusA, bodyA := whole.get("/api/v1/land", sees)
			statusB, bodyB := twin.get("/api/v1/land", sees)
			assert.Equal(t, statusB, statusA)
			require.Equal(t, masked(t, bodyB), masked(t, bodyA))
			for _, word := range []string{"layoffs", "Restructuring", "salary", "bonus", "hidden_"} {
				assert.NotContains(t, bodyA, word)
			}
			var a, b answer
			require.NoError(t, json.Unmarshal([]byte(bodyA), &a))
			require.NoError(t, json.Unmarshal([]byte(bodyB), &b))
			require.NotEmpty(t, a.Places)
			for i := range a.Places {
				assert.NotEqual(t, a.Places[i].ID, b.Places[i].ID, "an address is random and can't be worked out from a name")
				statusA, bodyA := whole.get("/api/v1/land/"+a.Places[i].ID, sees)
				statusB, bodyB := twin.get("/api/v1/land/"+b.Places[i].ID, sees)
				assert.Equal(t, http.StatusOK, statusA, "a place that is shown opens: %s", a.Places[i].Name)
				assert.Equal(t, statusB, statusA)
				assert.Equal(t, masked(t, bodyB), masked(t, bodyA), a.Places[i].Name)
			}

			// A place of which they see nothing answers as one that never was.
			unknown := uuid.NewString()
			statusNone, none := whole.get("/api/v1/land/"+unknown, sees)
			assert.Equal(t, http.StatusNotFound, statusNone)
			tried := 0
			for _, p := range stored.Places {
				if !slices.ContainsFunc(slices.Collect(maps.Keys(stored.lies)), func(id string) bool { return stored.lies[id].Place == p.ID && sees(id) }) {
					status, body := whole.get("/api/v1/land/"+p.ID, sees)
					assert.Equal(t, statusNone, status, p.Name)
					assert.Equal(t, plain(none, unknown), plain(body, p.ID), p.Name)
					tried++
				}
			}
			assert.Positive(t, tried, "the catalogue has no place that is hidden whole")

			nothing := func(string) bool { return false }
			empty := newWorld(t)
			empty.place()
			_, void := empty.get("/api/v1/land", nothing)
			_, blind := whole.get("/api/v1/land", nothing)
			assert.Equal(t, void, blind, "somebody who sees nothing learns that there is something")
		})
	}
}

var request = regexp.MustCompile(`"request_id":"[^"]*"`)

// plain takes out of a refusal what differs by request.
func plain(body, id string) string {
	return request.ReplaceAllString(strings.ReplaceAll(body, id, "ID"), "")
}

func TestAPlaceThatIsGoneAnswersAsOneThatNeverWas(t *testing.T) {
	w := newWorld(t)
	all, _ := company()
	w.add(all...)
	w.place()
	gone := w.land().called("hr").ID
	status, _ := w.get("/api/v1/land/"+gone, nil)
	assert.Equal(t, http.StatusOK, status)
	hr := tables("hr", "%s", 12)
	w.remove(hr...)
	w.place(hr...)
	unknown := uuid.NewString()
	statusGone, bodyGone := w.get("/api/v1/land/"+gone, nil)
	statusNone, bodyNone := w.get("/api/v1/land/"+unknown, nil)
	assert.Equal(t, http.StatusNotFound, statusNone)
	assert.Equal(t, statusNone, statusGone)
	assert.Equal(t, plain(bodyNone, unknown), plain(bodyGone, gone))
	for _, odd := range []string{"hr", "'", "../runs", "%00", mrn.Asset("Database", "PostgreSQL", "shop").String()} {
		status, body := w.get("/api/v1/land/"+odd, nil)
		assert.Contains(t, []int{http.StatusNotFound, http.StatusBadRequest}, status, "%s: %s", odd, body)
	}
}

// job is a job of a scheduler of its own, as three things of one source would make a place of that.
func job(typ, name string) thing {
	scheduler := "Scheduler " + name
	return thing{mrn.Asset(typ, scheduler, name).String(), typ, scheduler, name, map[string]any{"job": name}, false}
}

func TestAJobLiesWhereAllItWritesLiesOrElseWhereAllItReadsDoes(t *testing.T) {
	w := newWorld(t)
	all, _ := company()
	w.add(all...)
	sales, billing := tables("sales", "%s", 30), tables("Billing", "%s", 20)
	stub := table("sales", "unread")
	stub.stub = true
	w.add(stub)
	jobs := map[string]thing{}
	for _, name := range []string{"load", "mixed", "sync", "both", "idle", "chained", "blind"} {
		jobs[name] = job("Job", name)
		w.add(jobs[name])
	}
	flow, step := job("Dag", "nightly"), job("Task", "refund")
	three := []thing{object("CronJob", "monitoring", "sweep"), object("CronJob", "monitoring", "rotate"), object("CronJob", "monitoring", "report")}
	w.add(three...)
	w.add(flow, step)
	w.link("PRODUCES", jobs["load"], sales[:3]...)
	w.link("FEEDS", billing[0], jobs["load"])
	w.link("PRODUCES", jobs["mixed"], sales[0], billing[0])
	w.link("FEEDS", sales[1], jobs["mixed"])
	w.link("FEEDS", billing[1], jobs["sync"])
	w.link("CONSUMES", billing[2], jobs["sync"])
	w.link("FEEDS", billing[1], jobs["both"])
	w.link("FEEDS", sales[1], jobs["both"])
	w.link("TRIGGERS", jobs["load"], jobs["chained"])
	w.link("PRODUCES", jobs["blind"], stub)
	w.link("FEEDS", sales[2], jobs["blind"])
	w.link("CONTAINS", flow, step)
	w.link("PRODUCES", step, billing[3])
	w.link("PRODUCES", three[0], billing[4])
	w.place()
	s := w.land()
	for name, want := range map[string]struct{ place, rule string }{
		"load": {"sales", "writes"}, "sync": {"Billing", "reads"},
		"mixed": {}, "both": {}, "idle": {}, "chained": {}, "blind": {},
	} {
		assert.Equal(t, []string{want.place}, s.in(jobs[name]), name)
		assert.Equal(t, want.rule, s.lies[jobs[name].id()].Rule, name)
	}
	assert.Equal(t, []string{"Billing"}, s.in(flow, step), "a flow writes what its tasks write")
	assert.Equal(t, []string{"monitoring"}, s.in(three...), "a place that a job has comes first")

	// Only links come now, and nothing else about any of them changes
	w.link("PRODUCES", jobs["idle"], sales[4])
	w.link("PRODUCES", jobs["load"], billing[5])
	w.link("PRODUCES", jobs["sync"], sales[5])
	w.place(sales[4])
	after := w.land()
	w.stays(s, after, jobs["idle"])
	assert.Equal(t, []string{"sales"}, after.in(jobs["idle"], jobs["load"]))
	assert.Equal(t, []string{"Billing"}, after.in(jobs["sync"]))
	again := func() seen { w.place(); return w.land() }()
	assert.Equal(t, after.lies, again.lies)
	assert.Equal(t, after.answer, again.answer)
}

func TestAJobWithAPlaceKeepsIt(t *testing.T) {
	w := newWorld(t)
	all, payments := company()
	w.add(all...)
	sales := tables("sales", "%s", 30)
	runs := []thing{object("Job", "payments", "nightly-report"), object("Job", "payments", "nightly-fetch")}
	chosen := job("Job", "chosen")
	w.add(append(runs, chosen)...)
	w.product("Checkout", append(slices.Clone(payments[:4]), chosen)...)
	for _, j := range append(runs, chosen) {
		w.link("PRODUCES", j, sales[:2]...)
	}
	w.place()
	s := w.land()
	assert.Equal(t, []string{"payments"}, s.in(runs...))
	assert.Equal(t, []string{"Checkout"}, s.in(chosen))
}

func TestAJobLiesInsideWhereItsDataDoes(t *testing.T) {
	w := newWorld(t)
	all, _ := company()
	w.add(all...)
	var many []thing
	for _, word := range []string{"order", "invoice", "refund", "stock", "parcel"} {
		many = append(many, tables("shipping", word+"_%s", 20)...)
	}
	w.add(many...)
	one, two := job("Job", "alone"), job("Job", "wide")
	w.add(one, two)
	w.link("PRODUCES", one, many[0], many[1])
	w.link("PRODUCES", two, many[0], many[21])
	w.place()
	s := w.land()
	assert.Equal(t, []string{"shipping"}, s.in(one, two))
	assert.Equal(t, s.lies[many[0].id()].Inner, s.lies[one.id()].Inner)
	assert.NotEmpty(t, s.lies[one.id()].Inner)
	assert.Empty(t, s.lies[two.id()].Inner)
}

// What a job writes that somebody may not see must not show in where the job lies for them.
func TestTwinsOfJobs(t *testing.T) {
	all, _ := company()
	sales, billing := tables("sales", "%s", 30), tables("Billing", "%s", 20)
	hidden := append(tables("sales", "hidden_%s", 4), job("Task", "hidden_step"))
	jobs := []thing{job("Job", "load"), job("Job", "copy"), job("Dag", "nightly"), job("Job", "idle")}
	whole, twin := newWorld(t), newWorld(t)
	for _, w := range []*world{whole, twin} {
		w.add(all...)
		w.add(jobs...)
		w.link("PRODUCES", jobs[0], billing[0])
		w.link("FEEDS", billing[1], jobs[1])
		w.link("FEEDS", billing[2], jobs[2])
	}
	whole.add(hidden...)
	whole.link("PRODUCES", jobs[0], hidden[0])
	whole.link("PRODUCES", jobs[1], hidden[1])
	whole.link("CONTAINS", jobs[2], hidden[4])
	whole.link("PRODUCES", hidden[4], sales[0])
	whole.link("PRODUCES", jobs[3], hidden[2])
	whole.place()
	twin.place()
	unseen := ids(hidden)
	sees := func(id string) bool { return !slices.Contains(unseen, id) }
	_, a := whole.get("/api/v1/land", sees)
	_, b := twin.get("/api/v1/land", sees)
	require.Equal(t, masked(t, b), masked(t, a))
	var at, bt answer
	require.NoError(t, json.Unmarshal([]byte(a), &at))
	require.NoError(t, json.Unmarshal([]byte(b), &bt))
	for i := range at.Places {
		_, a := whole.get("/api/v1/land/"+at.Places[i].ID, sees)
		_, b := twin.get("/api/v1/land/"+bt.Places[i].ID, sees)
		assert.Equal(t, masked(t, b), masked(t, a), at.Places[i].Name)
	}
	assert.Equal(t, 1, at.Unsorted, "only the idle job is left over")
}
