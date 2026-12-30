//go:build e2e

// Package links asks what Marmot knows across systems: a Grafana and two Kubernetes clusters read by their real plugins, whose truth package world wrote down by code. It fails on a link that isn't true, and on a kind of link of which too few are found.
package links

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
	"github.com/marmotdata/marmot/test/e2e/suites/links/world"
)

var fx = &harness.Fixture{Dir: filepath.Join(harness.Root(), "suites", "links"), Project: harness.ProjectName("suite-links")}

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// TestLinks fills the fixture, has Marmot read it and judges every link it then holds.
//
//	LINKS_OUT=dir  writes truth.json, links.json and cases.yaml there, for the questions of ask.sh
//	LINKS_KEEP=1   leaves what was read in Marmot
func TestLinks(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	f := company(t).with(c)
	w := f.w
	// Grafana first, so that what it points at isn't there yet and a link has to come when the other end does
	f.pipeline(t, "grafana", "grafana", map[string]any{"host": "http://" + world.GrafanaAddress + ":3000", "api_key": f.viewer(t, "1"), "zone": "grafana"})
	for _, name := range []string{"home", "lab"} {
		f.pipeline(t, name, "kubernetes", kubernetes(t, name))
	}

	// Marmot reaches this Grafana through a proxy, as it would through an ingress, so nothing shows where it runs until somebody says so
	unsaid, have := settled(t, c)
	judged(t, w, "Before anybody said where Grafana runs", unsaid, have)
	presses := f.sayPlaces(t, have)
	held, have := settled(t, c)
	save(t, "links.json", held)
	v := w.Truth.Judge(held, have.known)
	// In a test of its own, since what a failing test says is held against expected_failures.json
	t.Run("Counted", func(t *testing.T) {
		t.Logf("what Marmot holds, of %d links read:\n%s", len(held), v)
		for _, k := range v.Kinds {
			for _, l := range k.Missing {
				if k.Name == world.ServedBy {
					t.Logf("not found: %s with %s, %s", l.A, l.B, why(t, c, have, l.A))
				}
			}
		}
		for _, x := range have.known {
			if x.Type == "DataSource" {
				if said := why(t, c, have, x); strings.HasPrefix(said, "since") {
					t.Logf("%s isn't linked, %s", x, said)
				}
			}
		}
	})
	t.Run("OnePress", func(t *testing.T) {
		if presses != 1 {
			t.Errorf("somebody had to say %d times where Grafana runs, want once", presses)
		}
	})
	saveCases(t, w.Truth.Questions)

	t.Run("NoneIsWrong", func(t *testing.T) {
		for _, h := range v.Wrong {
			t.Errorf("wrong link: %s with %s, in %s", h.A, h.B, h.Where)
		}
		for _, x := range v.Trapped {
			t.Errorf("a trap caught it: %s", x)
		}
	})
	for _, k := range v.Kinds {
		if k.Bar == 0 {
			continue
		}
		t.Run(strings.ReplaceAll(k.Name, " ", "_"), func(t *testing.T) {
			if !k.Pass() {
				t.Errorf("%s: found %d of %d true links, the bar is %.0f%%", k.Name, k.Found, k.True, 100*k.Bar)
			}
		})
	}
	// The questions are asked of the company as it is, before anything more happens to it
	if os.Getenv("LINKS_KEEP") != "1" {
		f.later(t, held)
	}
}

// judged tells what links are worth and fails on a wrong one between two sources. Those inside one are judged once, in NoneIsWrong.
func judged(t *testing.T, w *world.World, name string, held []world.Held, have *catalogued) {
	t.Run(strings.ReplaceAll(name, " ", "_"), func(t *testing.T) {
		v := w.Truth.Judge(held, have.known)
		t.Logf("%s, of %d links read:\n%s", name, len(held), v)
		for _, h := range v.Wrong {
			if h.A.Provider != h.B.Provider {
				t.Errorf("wrong link: %s with %s, in %s", h.A, h.B, h.Where)
			}
		}
	})
}

// sayPlaces says wherever Marmot asks where a source runs that it's in home, as somebody who manages pipelines would on an asset's page, and returns how often that took.
func (f *filled) sayPlaces(t *testing.T, have *catalogued) (presses int) {
	t.Helper()
	reader := f.c.NewPerson(t, harness.UniqueName("links-reads-only"), "user")
	for _, id := range have.ids {
		l := linksOf(t, f.c, id)
		if len(l.Places) == 0 {
			continue
		}
		if theirs := linksOf(t, reader.Client, id); len(theirs.Places)+len(theirs.Doubts) > 0 || theirs.Said != nil {
			t.Errorf("%s tells somebody who manages no pipelines where its source may run", have.by[id])
		}
		if r := reader.Do(t, http.MethodPut, "/api/v1/assets/links/"+id+"/place", map[string]any{"scope": l.Places[0].Scope}); r.Status != http.StatusForbidden {
			t.Errorf("somebody who manages no pipelines says where a source runs and is answered %d", r.Status)
		}
		i := slices.IndexFunc(l.Places, func(p place) bool { return slices.Contains(p.Pipelines, f.names["home"]) })
		if i < 0 {
			// What it points at is in the other cluster only, where Grafana isn't
			continue
		}
		f.c.JSON(t, http.MethodPut, "/api/v1/assets/links/"+id+"/place", map[string]any{"scope": l.Places[i].Scope}, http.StatusOK, nil)
		presses++
		if now := linksOf(t, f.c, id); now.Said == nil || now.Said.Scope != l.Places[i].Scope {
			t.Errorf("%s doesn't tell what was just said", have.by[id])
		}
	}
	return presses
}

// filled is the fixture with the made company in it, and a Marmot that reads it.
type filled struct {
	c       *harness.Client
	w       *world.World
	grafana string
	// elsewhere is the organisation of the second Grafana, once there is one
	elsewhere *string
	// pipelines are the ids of the pipelines, by what each reads
	pipelines map[string]string
	// names are the names of the pipelines, by the same
	names map[string]string
}

var made *filled

// company brings up the fixture and fills it, once for all tests.
func company(t *testing.T) *filled {
	t.Helper()
	fx.Up(t)
	if made != nil {
		return made
	}
	w := world.New()
	save(t, "truth.json", w.Truth)
	f := &filled{w: w, grafana: "http://127.0.0.1:" + fx.Port(t, "grafana", 3000), elsewhere: new(string)}
	f.fillGrafana(t, "1", w.Grafana())
	for _, name := range []string{"home", "lab"} {
		fillCluster(t, name, w)
	}
	made = f
	return f
}

// with is the same company, read by another Marmot.
func (f *filled) with(c *harness.Client) *filled {
	return &filled{c: c, w: f.w, grafana: f.grafana, elsewhere: f.elsewhere, pipelines: map[string]string{}, names: map[string]string{}}
}

// elsewhereToken is a token of the second Grafana, which is another organisation of the same server and is filled the first time.
func (f *filled) elsewhereToken(t *testing.T) string {
	t.Helper()
	if *f.elsewhere == "" {
		var org struct {
			ID json.Number `json:"orgId"`
		}
		f.ask(t, "1", "POST", "/api/orgs", []byte(`{"name":"Elsewhere"}`), &org)
		f.fillGrafana(t, org.ID.String(), f.w.Elsewhere())
		*f.elsewhere = org.ID.String()
	}
	return f.viewer(t, *f.elsewhere)
}

// pipeline makes a pipeline and runs it.
func (f *filled) pipeline(t *testing.T, name, plugin string, config map[string]any) {
	t.Helper()
	p := f.c.CreatePipeline(t, harness.UniqueName("links-"+name), plugin, config)
	if os.Getenv("LINKS_KEEP") != "1" {
		t.Cleanup(func() { f.c.DeletePipeline(t, p.ID) })
	}
	f.pipelines[name], f.names[name] = p.ID, p.Name
	f.run(t, name)
}

func (f *filled) run(t *testing.T, name string) {
	t.Helper()
	harness.RequireSucceeded(t, f.c.RunPipeline(t, f.pipelines[name], 3*time.Minute))
}

// ask sends Grafana's API one request in one of its organisations.
func (f *filled) ask(t *testing.T, org, method, path string, body []byte, out any) {
	t.Helper()
	req, err := http.NewRequest(method, f.grafana+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("admin", "admin")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Grafana-Org-Id", org)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		t.Fatalf("%s %s: %d %s\n%s", method, path, resp.StatusCode, raw, body)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
	}
}

func (f *filled) fillGrafana(t *testing.T, org string, requests []world.Request) {
	t.Helper()
	for _, r := range requests {
		f.ask(t, org, r.Method, r.Path, r.Body, nil)
	}
}

// viewer is a token that may read one organisation.
func (f *filled) viewer(t *testing.T, org string) string {
	t.Helper()
	var account struct {
		ID json.Number `json:"id"`
	}
	f.ask(t, org, "POST", "/api/serviceaccounts", []byte(`{"name":"`+harness.UniqueName("marmot")+`","role":"Viewer"}`), &account)
	var token struct {
		Key string `json:"key"`
	}
	f.ask(t, org, "POST", "/api/serviceaccounts/"+account.ID.String()+"/tokens", []byte(`{"name":"`+harness.UniqueName("marmot")+`"}`), &token)
	return token.Key
}

// fillCluster applies one cluster's objects.
func fillCluster(t *testing.T, name string, w *world.World) {
	t.Helper()
	kubectl := func(stdin []byte, args ...string) string {
		t.Helper()
		return fx.Exec(t, name, stdin, append([]string{"kubectl"}, args...)...)
	}
	types, objects := w.Manifests(name)
	kubectl(types, "apply", "-f", "-")
	kubectl(nil, "wait", "--for=condition=Established", "crd", "--all", "--timeout=60s")
	kubectl(objects, "apply", "-f", "-")
	for _, p := range w.Patches(name) {
		kubectl(nil, "-n", p.Namespace, "patch", p.Kind, p.Name, "--subresource=status", "--type=merge", "-p", string(p.Body))
	}
	as := "system:serviceaccount:default:" + world.Account
	harness.Until(t, 90*time.Second, "the view role reaching the account in "+name, func() bool {
		out, _ := exec.Command("docker", "exec", fx.Project+"-"+name+"-1", "kubectl", "auth", "can-i", "list", "kustomizations.kustomize.toolkit.fluxcd.io", "--as="+as).Output()
		return strings.TrimSpace(string(out)) == "yes"
	})
}

// kubernetes are the settings of a pipeline that reads one cluster with the view role.
func kubernetes(t *testing.T, name string) map[string]any {
	t.Helper()
	kubectl := func(args ...string) string {
		t.Helper()
		return fx.Exec(t, name, nil, append([]string{"kubectl"}, args...)...)
	}
	return map[string]any{
		"host": "https://127.0.0.1:" + fx.Port(t, name, 6443), "token": strings.TrimSpace(kubectl("-n", "default", "create", "token", world.Account, "--duration=4h")),
		"ca_certificate": fx.Exec(t, name, nil, "cat", "/var/lib/rancher/k3s/server/tls/server-ca.crt"),
		"cluster_name":   name, "zone": name, "profiles": []string{"flux"},
	}
}

func save(t *testing.T, name string, v any) {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	write(t, name, append(b, '\n'))
}

func write(t *testing.T, name string, b []byte) {
	t.Helper()
	dir := os.Getenv("LINKS_OUT")
	if dir == "" {
		return
	}
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// saveCases writes the questions as the evals read them. They only ask: the marker here judges the answers.
func saveCases(t *testing.T, questions []world.Question) {
	t.Helper()
	var cases []map[string]any
	for _, q := range questions {
		cases = append(cases, map[string]any{"id": q.ID, "group": "links", "question": q.Asks, "by_hand": true})
	}
	// JSON is YAML too
	save(t, "cases.yaml", cases)
}
