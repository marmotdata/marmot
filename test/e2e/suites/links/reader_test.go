//go:build e2e

package links

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
	"github.com/marmotdata/marmot/test/e2e/suites/links/world"
)

// readLinks is the one place that says how the links Marmot holds are read: those of the API of links, and whatever else names two assets, so that no link hides in another place.
var readLinks = func(t *testing.T, c *harness.Client, have *catalogued) []world.Held {
	t.Helper()
	return append(fromEverywhere(t, c, have), fromLinks(t, c, have)...)
}

// linked is what the API of links says of one asset.
type linked struct {
	Links []struct {
		Relation   string
		Outgoing   bool
		Asset      struct{ ID string }
		Evidence   string
		Identifier string
	}
	Total  int
	More   bool
	Doubts []struct {
		Identifier string
		Answers    []struct{ Asset struct{ Name string } }
		SharedMRN  bool `json:"shared_mrn"`
	}
	Places []place
	Said   *place
	Found  *place
}

type place struct {
	Scope     string
	Pipelines []string
}

func linksOf(t *testing.T, c *harness.Client, id string) (out linked) {
	t.Helper()
	c.JSON(t, http.MethodGet, "/api/v1/assets/links/"+id, nil, http.StatusOK, &out)
	return out
}

// fromLinks asks every asset for its links. Both ends have to tell of a link, and neither may have more than it shows, which nothing in the company does.
func fromLinks(t *testing.T, c *harness.Client, have *catalogued) []world.Held {
	t.Helper()
	type end struct {
		from, to world.Thing
		relation string
	}
	told := map[end]int{}
	for _, id := range have.ids {
		l := linksOf(t, c, id)
		if l.More || l.Total != len(l.Links) {
			t.Errorf("%s says it has %d links and shows %d", have.by[id], l.Total, len(l.Links))
		}
		for _, x := range l.Links {
			other, ok := have.by[x.Asset.ID]
			if !ok {
				t.Errorf("%s is linked with an asset of no Grafana and no cluster, %s", have.by[id], x.Asset.ID)
				continue
			}
			if x.Outgoing {
				told[end{have.by[id], other, x.Relation}] |= 1
			} else {
				told[end{other, have.by[id], x.Relation}] |= 2
			}
		}
	}
	var out []world.Held
	for e, by := range told {
		if by != 3 {
			t.Errorf("only one of %s and %s tells that they are linked", e.from, e.to)
		}
		out = append(out, world.Held{A: e.from, B: e.to, Where: "the links API as " + e.relation})
	}
	slices.SortFunc(out, func(a, b world.Held) int { return strings.Compare(a.A.Name+a.B.Name, b.A.Name+b.B.Name) })
	return out
}

// catalogued are the assets that Marmot has of Grafana and Kubernetes, by id and by MRN.
type catalogued struct {
	by    map[string]world.Thing
	ids   []string
	known []world.Thing
}

func (a *catalogued) id(x world.Thing) string {
	for _, id := range a.ids {
		if a.by[id] == x {
			return id
		}
	}
	return ""
}

func (a *catalogued) any(is func(world.Thing) bool) bool { return slices.ContainsFunc(a.known, is) }

func assets(t *testing.T) *catalogued {
	t.Helper()
	out := &catalogued{by: map[string]world.Thing{}}
	for _, row := range rows(t, "assets") {
		var a struct {
			ID, MRN, Name, Type string
			Providers           []string
		}
		if err := json.Unmarshal([]byte(row), &a); err != nil {
			t.Fatalf("an asset reads %s: %v", row, err)
		}
		if len(a.Providers) == 0 || a.Providers[0] != "Grafana" && a.Providers[0] != "Kubernetes" {
			continue
		}
		x := world.Thing{Provider: a.Providers[0], Type: a.Type, Name: a.Name}
		out.by[a.ID], out.by[a.MRN] = x, x
		out.ids, out.known = append(out.ids, a.ID), append(out.known, x)
	}
	return out
}

// notLinks are the tables whose rows may name two assets without saying that one belongs to the other. A table of links that were turned down belongs here too.
var notLinks = []string{"lineage_events", "removed_lineage", "removed_assets"}

// named is an asset's id or MRN in a row.
var named = regexp.MustCompile(`[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}|mrn://asset/[^"\\]+`)

// fromEverywhere finds the links without knowing where Marmot keeps them: an edge of the lineage API is one, and so is a row of any table that names two assets and no third.
func fromEverywhere(t *testing.T, c *harness.Client, have *catalogued) []world.Held {
	t.Helper()
	var out []world.Held
	seen := map[[2]world.Thing]bool{}
	add := func(a, b world.Thing, where string) {
		if a != b && !seen[[2]world.Thing{a, b}] && !seen[[2]world.Thing{b, a}] {
			seen[[2]world.Thing{a, b}] = true
			out = append(out, world.Held{A: a, B: b, Where: where})
		}
	}
	for _, id := range have.ids {
		for _, e := range c.Lineage(t, id, 1).Edges {
			a, b := have.by[e.Source], have.by[e.Target]
			if a != (world.Thing{}) && b != (world.Thing{}) {
				add(a, b, "the lineage API as "+e.Type)
			}
		}
	}
	for _, table := range tables(t) {
		if table == "assets" || slices.Contains(notLinks, table) {
			continue
		}
		for _, row := range rows(t, table) {
			var in []world.Thing
			for _, n := range named.FindAllString(row, -1) {
				if x, ok := have.by[n]; ok && !slices.Contains(in, x) {
					in = append(in, x)
				}
			}
			if len(in) == 2 {
				add(in[0], in[1], "the table "+table)
			}
		}
	}
	return out
}

// settled reads the links until two readings five seconds apart agree, since Marmot may join things after a run ends.
func settled(t *testing.T, c *harness.Client) ([]world.Held, *catalogued) {
	t.Helper()
	time.Sleep(5 * time.Second)
	have := assets(t)
	held := readLinks(t, c, have)
	for range 12 {
		time.Sleep(5 * time.Second)
		have = assets(t)
		again := readLinks(t, c, have)
		if len(again) == len(held) {
			return again, have
		}
		held = again
	}
	t.Fatalf("the links still change a minute after the last run, now %d", len(held))
	return nil, nil
}

func tables(t *testing.T) []string {
	t.Helper()
	return strings.Fields(psql(t, "SELECT table_name FROM information_schema.tables WHERE table_schema = 'public' AND table_type = 'BASE TABLE' ORDER BY 1"))
}

func rows(t *testing.T, table string) []string {
	t.Helper()
	var out []string
	for line := range strings.Lines(psql(t, `SELECT row_to_json(x) FROM "`+table+`" x`)) {
		out = append(out, strings.TrimSpace(line))
	}
	return out
}

// database is the one that is read, which placed_test.go changes for its own Marmot.
var database = "marmot"

// psql asks the database of the stack that these tests run against.
func psql(t *testing.T, query string) string {
	t.Helper()
	cmd := exec.Command("docker", "exec", stackDB(), "psql", "-U", "marmot", "-d", database, "-qAtX", "-v", "ON_ERROR_STOP=1", "-c", query)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("asking the database: %v: %s", err, stderr.String())
	}
	return string(out)
}

func stackDB() string {
	if name := os.Getenv("E2E_STACK_NAME"); name != "" {
		return "marmot-e2e-db-" + name
	}
	return "marmot-e2e-db"
}
