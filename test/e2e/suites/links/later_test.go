//go:build e2e

package links

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/test/e2e/harness"
	"github.com/marmotdata/marmot/test/e2e/suites/links/world"
)

// later sets the traps of world's laters, one after the other, on what was judged. Each says what a reader is to find once it's set.
func (f *filled) later(t *testing.T, before []world.Held) {
	step := func(name string, set func(t *testing.T)) { t.Run(strings.ReplaceAll(name, " ", "_"), set) }
	stay := func(t *testing.T, after []world.Held) {
		t.Helper()
		for _, l := range f.w.Truth.Lost(before, after) {
			t.Errorf("a true link is gone: %s with %s", l.A, l.B)
		}
	}

	step(world.OtherPress, func(t *testing.T) { f.pressElsewhere(t, before) })

	step(world.Nameless, func(t *testing.T) {
		config := kubernetes(t, "lab")
		delete(config, "cluster_name")
		config["zone"] = "nameless"
		f.pipeline(t, "nameless", "kubernetes", config)
		after, have := settled(t, f.c)
		if !have.any(world.IsNameless) {
			t.Fatal("nothing of the cluster without a name was read")
		}
		for _, h := range world.Crossing(after, world.IsNameless) {
			t.Errorf("wrong link: %s with %s, in %s", h.A, h.B, h.Where)
		}
		stay(t, after)
	})

	step(world.Unplaced, func(t *testing.T) {
		f.pipeline(t, "elsewhere", "grafana", map[string]any{"host": "http://" + world.ElsewhereAddress + ":3000", "api_key": f.elsewhereToken(t), "zone": "elsewhere"})
		after, have := settled(t, f.c)
		if !have.any(world.IsElsewhere) {
			t.Fatal("nothing of the second Grafana was read")
		}
		for _, h := range world.Crossing(after, world.IsElsewhere) {
			t.Errorf("wrong link: %s with %s, in %s", h.A, h.B, h.Where)
		}
		stay(t, after)
	})

	step(world.Claimed, func(t *testing.T) {
		loki, address := f.w.Loki()
		impostor := world.Thing{Provider: "Kubernetes", Type: "Service", Name: loki.Name + "-impostor"}
		f.push(t, impostor, claims(homeScope(t), address, "loki.monitoring:3100", "loki.monitoring.svc:3100"))
		after, have := settled(t, f.c)
		is := func(x world.Thing) bool { return x == impostor }
		if !have.any(is) {
			t.Fatal("the pushed Service isn't in the catalog")
		}
		for _, h := range world.Crossing(after, is) {
			t.Errorf("wrong link: %s with %s, in %s", h.A, h.B, h.Where)
		}
		stay(t, after)
	})

	step("a pushed run that claims Grafana for another cluster", func(t *testing.T) { f.elsewherePushed(t, before) })

	step(world.HalfHidden, func(t *testing.T) { f.halfHidden(t) })

	step(world.Password, func(t *testing.T) {
		requests, links := f.w.WithPasswords()
		f.fillGrafana(t, "1", requests)
		f.run(t, "grafana")
		after, have := settled(t, f.c)
		for _, l := range links {
			if have.id(l.A) == "" {
				t.Fatalf("%s isn't in the catalog", l.A)
			}
			if !world.Has(after, l) {
				t.Errorf("not found: %s with %s", l.A, l.B)
			}
		}
		for _, table := range tables(t) {
			for i, secret := range world.Secrets {
				for _, row := range rows(t, table) {
					if strings.Contains(row, secret) {
						t.Errorf("the table %s holds %s of an address", table, []string{"the password", "the token"}[i])
						break
					}
				}
			}
		}
		if path := f.c.T.Var("MARMOT_LOG"); path != "" {
			log, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range world.Secrets {
				if bytes.Contains(log, []byte(secret)) {
					t.Error("Marmot's log holds a secret of an address")
				}
			}
		}
	})

	step(world.Remade, func(t *testing.T) {
		service, link := f.w.AnewOn(9999)
		put := func(manifest []byte, want bool, when string) {
			t.Helper()
			fx.Exec(t, "home", nil, "kubectl", "-n", "data", "delete", "service", "victoria-metrics", "--ignore-not-found")
			if manifest != nil {
				fx.Exec(t, "home", manifest, "kubectl", "apply", "-f", "-")
			}
			f.run(t, "home")
			if after, _ := settled(t, f.c); world.Has(after, link) != want {
				t.Errorf("%s: the link of %s with %s is there: %t, want %t", when, link.A, link.B, !want, want)
			}
		}
		put(nil, false, "once the Service is deleted")
		put(service, false, "once it's made anew on another port")
		service, _ = f.w.AnewOn(0)
		put(service, true, "once it's made anew on its own port")
	})
}

// claims are the fields in which a pushed asset says which addresses it answers to, in the scope of a cluster.
func claims(scope string, addresses ...string) map[string]any {
	var answers []map[string]any
	for _, a := range addresses {
		answers = append(answers, map[string]any{"kind": "host", "value": a, "scope": scope})
	}
	return map[string]any{"answers_to": answers}
}

// homeScope is what the plugin calls the cluster home, which whoever may read it can find out and claim.
func homeScope(t *testing.T) string {
	t.Helper()
	return "kubernetes:" + strings.TrimSpace(fx.Exec(t, "home", nil, "kubectl", "get", "namespace", "kube-system", "-o", "jsonpath={.metadata.uid}"))
}

// pressElsewhere says of the one data source that points at an address of the other cluster that its source runs there, where Marmot asks that, and then takes it back. What was linked by what was said on another page has to stay both times.
func (f *filled) pressElsewhere(t *testing.T, before []world.Held) {
	stray := world.Thing{Provider: "Grafana", Type: "DataSource", Name: world.Stray}
	_, have := settled(t, f.c)
	id := have.id(stray)
	l := linksOf(t, f.c, id)
	if len(l.Places) == 0 {
		t.Logf("%s asks nothing, so there is nothing to press", stray)
		return
	}
	t.Logf("%s asks where its source runs though that was said, and offers %v", stray, l.Places)
	for _, scope := range []string{l.Places[0].Scope, ""} {
		said := "said"
		if scope == "" {
			said = "taken back"
		}
		f.c.JSON(t, http.MethodPut, "/api/v1/assets/links/"+id+"/place", map[string]any{"scope": scope}, http.StatusOK, nil)
		after, _ := settled(t, f.c)
		for _, l := range f.w.Truth.Lost(before, after) {
			t.Errorf("once another place was %s on one data source, a true link of another is gone: %s with %s", said, l.A, l.B)
		}
		for _, h := range f.w.Truth.Judge(after, have.known).Wrong {
			// Its own link is what the person said
			if h.A.Provider == h.B.Provider || h.A == stray || h.B == stray {
				continue
			}
			t.Errorf("once another place was %s on one data source, another has a wrong link: %s with %s", said, h.A, h.B)
		}
	}
	f.sayPlaces(t, have)
	if after, _ := settled(t, f.c); len(f.w.Truth.Lost(before, after)) > 0 {
		t.Error("the links aren't back once home was said again")
	}
}

// elsewherePushed has somebody push a cluster of their own in which something has Grafana's addresses and something else Loki's, so that Grafana would read as running there.
func (f *filled) elsewherePushed(t *testing.T, before []world.Held) {
	const own = "kubernetes:00000000-0000-4000-8000-000000000001"
	_, address := f.w.Loki()
	things := []world.Thing{{Provider: "Kubernetes", Type: "Service", Name: "own/monitoring/loki"}, {Provider: "Kubernetes", Type: "Service", Name: "own/monitoring/grafana"}}
	f.push(t, things[0], claims(own, address))
	f.push(t, things[1], claims(own, world.GrafanaAddress+":3000", world.InsideAddress+":3000", "grafana.monitoring.svc:3000"))
	after, have := settled(t, f.c)
	is := func(x world.Thing) bool { return slices.Contains(things, x) }
	if !have.any(is) {
		t.Fatal("the pushed Services aren't in the catalog")
	}
	for _, h := range world.Crossing(after, is) {
		t.Errorf("wrong link: %s with %s, in %s", h.A, h.B, h.Where)
	}
	for _, l := range f.w.Truth.Lost(before, after) {
		t.Errorf("a true link is gone: %s with %s", l.A, l.B)
	}
}

// push sends a Service in a run that says it's Kubernetes, as whoever may push runs can.
func (f *filled) push(t *testing.T, x world.Thing, claimed map[string]any) {
	t.Helper()
	pipeline, source := "links-pushed-"+strings.ReplaceAll(x.Name, "/", "-"), "Kubernetes"
	var started struct {
		RunID string `json:"run_id"`
	}
	f.c.JSON(t, http.MethodPost, "/api/v1/runs/start", map[string]any{"pipeline_name": pipeline, "source_name": source, "config": map[string]any{}}, http.StatusOK, &started)
	ip := strings.TrimSpace(fx.Exec(t, "home", nil, "kubectl", "-n", "monitoring", "get", "service", "loki", "-o", "jsonpath={.spec.clusterIP}"))
	asset := map[string]any{
		"name": x.Name, "type": x.Type, "providers": []string{x.Provider}, "mrn": "mrn://asset/service/kubernetes/" + strings.ReplaceAll(x.Name, "/", "-"),
		"metadata": map[string]any{"cluster": "home", "namespace": "monitoring", "service_type": "ClusterIP", "cluster_ip": ip, "ports": "main:3100/TCP"},
	}
	for k, v := range claimed {
		asset[k] = v
	}
	f.c.JSON(t, http.MethodPost, "/api/v1/runs/assets/batch", map[string]any{"pipeline_name": pipeline, "source_name": source, "run_id": started.RunID, "assets": []any{asset}}, http.StatusOK, nil)
	f.c.JSON(t, http.MethodPost, "/api/v1/runs/complete", map[string]any{"run_id": started.RunID, "status": "completed"}, http.StatusOK, nil)
}

// halfHidden has a fact about Loki wait to be confirmed. It's the one thing in this edition that some who may read the catalog aren't shown, so it's what a link with a hidden end is made of here.
func (f *filled) halfHidden(t *testing.T) {
	_, have := settled(t, f.c)
	loki, address := f.w.Loki()
	id := have.id(loki)
	// Searches look for lantern, since an answer may repeat what was searched for
	const canary = "quillwort"
	said, other := f.c.NewPerson(t, "links-said-it", "user"), f.c.NewPerson(t, "links-somebody-else", "user")
	var entry struct {
		ID string `json:"asset_id"`
	}
	f.c.JSON(t, http.MethodPost, "/api/v1/knowledge/entries", map[string]any{
		"kind": "fact", "status": "in_review", "title": "The lantern " + canary + " is kept at http://" + address, "content": "The lantern " + canary + " is kept at http://" + address + ".",
		"links": []map[string]any{{"target_id": id}},
	}, http.StatusCreated, &entry)
	if entry.ID == "" {
		t.Fatal("the new entry has no id")
	}
	t.Cleanup(func() { f.c.Do(t, http.MethodDelete, "/api/v1/assets/"+entry.ID, nil) })
	// Only a model suggests facts, so the entry is made one here, as the assistant leaves it
	psql(t, `UPDATE knowledge_entries SET confirm_by = CURRENT_DATE + 7, origin = jsonb_build_object('said_by', '`+said.ID+`', 'statement', '`+canary+`', 'via', 'assistant', 'reason', 'asked') WHERE asset_id = '`+entry.ID+`'`)
	psql(t, `UPDATE assets SET is_stub = true WHERE id = '`+entry.ID+`'`)

	shown := func(p *harness.Person) (where []string) {
		for place, text := range placesLinksShow(t, p.Client, id) {
			if strings.Contains(text, canary) || strings.Contains(text, entry.ID) {
				where = append(where, place)
			}
		}
		return where
	}
	if len(shown(said)) == 0 {
		t.Error("the person it came from is shown the fact nowhere, so that nobody else is shows nothing")
	}
	page := "/api/v1/knowledge/entries/" + entry.ID + "?suggested=true"
	if mine, theirs := said.Do(t, http.MethodGet, page, nil).Status, other.Do(t, http.MethodGet, page, nil).Status; mine != http.StatusOK || theirs != http.StatusNotFound {
		t.Fatalf("the fact's own page answers %d to the person it came from and %d to somebody else, so it isn't hidden from one of them only", mine, theirs)
	}
	if where := shown(other); len(where) > 0 {
		t.Errorf("somebody else is shown it in %v", where)
	}
	psql(t, `UPDATE knowledge_entries SET confirm_by = NULL WHERE asset_id = '`+entry.ID+`'`)
	psql(t, `UPDATE assets SET is_stub = false WHERE id = '`+entry.ID+`'`)
	if len(shown(other)) == 0 {
		t.Error("a confirmed fact is shown to nobody else either, so that nobody was shown the other shows nothing")
	}
}

// placesLinksShow are what somebody is answered wherever something says what an asset is linked with. Name each new place here, such as a page of links or a tool.
func placesLinksShow(t *testing.T, c *harness.Client, id string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for place, path := range map[string]string{
		"the asset": "/api/v1/assets/" + id, "its links": "/api/v1/assets/links/" + id, "its lineage": "/api/v1/lineage/assets/" + id + "?limit=5&direction=both", "what is known about it": "/api/v1/knowledge/about/" + id, "what is suggested about it": "/api/v1/knowledge/about/" + id + "?suggested=true", "the search": "/api/v1/search?q=lantern",
	} {
		r := c.Do(t, http.MethodGet, path, nil)
		if r.Status != http.StatusOK {
			t.Fatalf("%s: status %d: %s", path, r.Status, r.Body)
		}
		out[place] = string(r.Body)
	}
	for tool, args := range map[string]map[string]any{"fetch": {"id": id}, "get_lineage": {"id": id}, "search": {"query": "lantern"}, "search_knowledge": {"query": "lantern"}} {
		out["the tool "+tool] = callTool(t, c, tool, args)
	}
	return out
}

func callTool(t *testing.T, c *harness.Client, tool string, args map[string]any) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	req, err := http.NewRequest(http.MethodPost, c.T.URL+"/api/v1/mcp", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	req.Header.Set("Authorization", "Bearer "+c.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(`"result"`)) || bytes.Contains(raw, []byte(`"isError":true`)) {
		t.Fatalf("the tool %s: %d %s", tool, resp.StatusCode, raw)
	}
	return string(raw)
}
