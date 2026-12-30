//go:build e2e

package links

import (
	"crypto/rand"
	"debug/elf"
	"encoding/base64"
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
	"github.com/marmotdata/marmot/test/e2e/suites/links/world"
)

// TestLinksFromInside reads the company with a Marmot in a container that reaches Grafana at the address of its Service, as one inside the cluster does. Nobody says where Grafana runs, and every address link has to be there all the same.
func TestLinksFromInside(t *testing.T) {
	harness.RequireLocal(t, harness.LoadTarget(t))
	all := company(t)
	inside := func(t *testing.T, name string) map[string]any {
		config := kubernetes(t, name)
		config["host"] = "https://" + name + ":6443"
		return config
	}

	t.Run("Reached_at_its_Service", func(t *testing.T) {
		f := all.with(ownMarmot(t, "links_inside"))
		// The other cluster comes first, so that its Loki is the only one there is for a while
		f.pipeline(t, "lab", "kubernetes", inside(t, "lab"))
		f.pipeline(t, "grafana", "grafana", map[string]any{"host": "http://grafana.monitoring.svc:3000", "api_key": f.viewer(t, "1"), "zone": "grafana"})
		held, have := settled(t, f.c)
		for _, h := range f.w.Truth.Judge(held, have.known).Wrong {
			t.Errorf("wrong link before the cluster of Grafana was read: %s with %s, in %s", h.A, h.B, h.Where)
		}
		f.pipeline(t, "home", "kubernetes", inside(t, "home"))
		held, have = settled(t, f.c)
		v := f.w.Truth.Judge(held, have.known)

		t.Run("Counted", func(t *testing.T) { t.Logf("what a Marmot inside holds, of %d links read:\n%s", len(held), v) })
		t.Run("Found", func(t *testing.T) {
			// TestLinks may have left data sources of its own
			_, more := f.w.WithPasswords()
			for _, h := range v.Wrong {
				if h.A.Provider != h.B.Provider && !slices.ContainsFunc(more, func(l world.Link) bool { return world.Has([]world.Held{h}, l) }) {
					t.Errorf("wrong link: %s with %s, in %s", h.A, h.B, h.Where)
				}
			}
			for _, k := range v.Kinds {
				for _, l := range k.Missing {
					if k.Name == world.ServedBy {
						t.Errorf("not found: %s with %s, %s", l.A, l.B, why(t, f.c, have, l.A))
					}
				}
			}
			for _, id := range have.ids {
				if l := linksOf(t, f.c, id); l.Found == nil && len(l.Places) > 0 || l.Said != nil {
					t.Errorf("%s asks where its source runs, which is known", have.by[id])
				}
			}
		})
		t.Run(strings.ReplaceAll(world.OtherSite, " ", "_"), func(t *testing.T) {
			f.pipeline(t, "site", "grafana", map[string]any{"host": "http://" + world.GrafanaAddress + ":3000", "api_key": f.elsewhereToken(t), "zone": "site"})
			after, have := settled(t, f.c)
			if !have.any(world.IsElsewhere) {
				t.Fatal("nothing of the other site's Grafana was read")
			}
			for _, h := range world.Crossing(after, world.IsElsewhere) {
				t.Errorf("wrong link: %s with %s, in %s", h.A, h.B, h.Where)
			}
			for _, l := range f.w.Truth.Lost(held, after) {
				t.Errorf("a true link is gone: %s with %s", l.A, l.B)
			}
		})
		t.Run("a_pushed_run_that_claims_Grafana_for_another_cluster", func(t *testing.T) { f.elsewherePushed(t, held) })
	})

	t.Run(strings.ReplaceAll(world.TwoUnnamed, " ", "_"), func(t *testing.T) {
		f := all.with(ownMarmot(t, "links_unnamed"))
		for _, name := range []string{"home", "lab"} {
			config := inside(t, name)
			delete(config, "cluster_name")
			delete(config, "zone")
			f.pipeline(t, name, "kubernetes", config)
		}
		f.pipeline(t, "grafana", "grafana", map[string]any{"host": "http://grafana.monitoring.svc:3000", "api_key": f.viewer(t, "1"), "zone": "grafana"})
		held, have := settled(t, f.c)
		// A thing without its cluster in the name is the one in home, the one in lab or both
		both, found := f.w.InBoth(), 0
		for _, h := range held {
			if h.A.Provider == h.B.Provider {
				continue
			}
			x := h.B
			if x.Provider == "Grafana" {
				x = h.A
			}
			if slices.Contains(both, x) {
				t.Errorf("wrong link: %s with %s, which stands for one in either cluster", h.A, h.B)
				continue
			}
			found++
		}
		t.Logf("%d links to what only one cluster has", found)
		for _, x := range have.known {
			if x.Type == "DataSource" {
				if said := why(t, f.c, have, x); strings.HasPrefix(said, "since") {
					t.Logf("%s isn't linked, %s", x, said)
				}
			}
		}
	})
}

// why is what somebody who manages pipelines is told of a link that isn't there.
func why(t *testing.T, c *harness.Client, have *catalogued, x world.Thing) string {
	t.Helper()
	id := have.id(x)
	if id == "" {
		return "which isn't in the catalog"
	}
	l := linksOf(t, c, id)
	var said []string
	for _, d := range l.Doubts {
		var names []string
		for _, a := range d.Answers {
			names = append(names, a.Asset.Name)
		}
		reason := "answered by "
		if d.SharedMRN {
			reason = "one of two things with the same MRN, at "
		}
		said = append(said, d.Identifier+" is "+reason+strings.Join(names, " and "))
	}
	if len(l.Places) > 0 {
		said = append(said, "nobody said where its source runs")
	}
	if len(said) == 0 {
		return "and nothing says why"
	}
	return "since " + strings.Join(said, "; ")
}

// ownMarmot starts the stack's Marmot once more, in a container on the networks of the fixture and with a database of its own.
func ownMarmot(t *testing.T, name string) *harness.Client {
	t.Helper()
	target := harness.LoadTarget(t)
	bin := target.Var("MARMOT_BIN")
	plugins := filepath.Join(filepath.Dir(bin), "plugins")
	for _, p := range []string{bin, filepath.Join(plugins, "marmot-plugin-grafana"), filepath.Join(plugins, "marmot-plugin-kubernetes")} {
		file, err := elf.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(file.Progs, func(p *elf.Prog) bool { return p.Type == elf.PT_INTERP }) {
			t.Fatalf("%s needs the C library of this machine, so it runs in no container; build the stack with CGO_ENABLED=0", p)
		}
		_ = file.Close()
	}
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v\n%s", args[0], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	db, dbName := stackDB(), name
	name = fx.Project + "-" + strings.ReplaceAll(name, "_", "-")
	docker("exec", db, "createdb", "-U", "marmot", dbName)
	was := database
	database = dbName
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", name).Run()
		_ = exec.Command("docker", "exec", db, "dropdb", "-U", "marmot", "--force", dbName).Run()
		database = was
	})
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	password := rand.Text()
	args := []string{"run", "-d", "--name", name, "--memory", "1g", "-p", "127.0.0.1::8080", "-v", filepath.Dir(bin) + ":/stack:ro", "--add-host", "grafana.monitoring.svc:" + world.InsideAddress, "--entrypoint", "/stack/" + filepath.Base(bin)}
	for k, v := range map[string]string{
		"HOME": "/tmp", "MARMOT_DATABASE_HOST": docker("inspect", "-f", "{{(index .NetworkSettings.Networks \"bridge\").IPAddress}}", db), "MARMOT_DATABASE_PORT": "5432", "MARMOT_DATABASE_USER": "marmot", "MARMOT_DATABASE_PASSWORD": "marmot", "MARMOT_DATABASE_NAME": dbName,
		"MARMOT_SERVER_PORT": "8080", "MARMOT_SERVER_ROOT_URL": "http://127.0.0.1:8080", "MARMOT_SERVER_ALLOW_UNENCRYPTED": "true", "MARMOT_SERVER_ENCRYPTION_KEY": base64.StdEncoding.EncodeToString(key), "MARMOT_AUTH_ADMIN_PASSWORD": password,
		"MARMOT_TELEMETRY_ENABLED": "false", "MARMOT_METRICS_ENABLED": "false", "MARMOT_PLUGINS_DIR": "/stack/plugins", "MARMOT_PLUGINS_AUTOINSTALL": "false", "MARMOT_PLUGINS_UPDATES_ENABLED": "false", "MARMOT_PLUGIN_CACHE_DIR": "/tmp/plugin-cache",
	} {
		if k == "MARMOT_AUTH_ADMIN_PASSWORD" || k == "MARMOT_SERVER_ENCRYPTION_KEY" {
			// By name, so that it's on no command line
			t.Setenv(k, v)
			args = append(args, "-e", k)
			continue
		}
		args = append(args, "-e", k+"="+v)
	}
	args = append(args, docker("inspect", "-f", "{{.Config.Image}}", db), "run")
	for try := 1; ; try++ {
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err == nil {
			break
		}
		// Rootless Docker sometimes picks a port that something else has, as in harness.Fixture.Up
		if try == 3 || !strings.Contains(string(out), "failed to set up container networking") {
			t.Fatalf("starting a second Marmot: %v\n%s", err, out)
		}
		docker("rm", "-f", name)
		time.Sleep(3 * time.Second)
	}
	for _, network := range []string{"default", "inside", "site"} {
		docker("network", "connect", fx.Project+"_"+network, name)
	}
	url := "http://" + docker("port", name, "8080/tcp")
	for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(time.Second) {
		if r, err := http.Get(url + "/readyz"); err == nil {
			_ = r.Body.Close()
			if r.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the second Marmot isn't ready:\n%s", docker("logs", "--tail", "20", name))
		}
	}
	token, err := harness.Login(url, "admin", password)
	if err != nil {
		t.Fatal(err)
	}
	return harness.NewClientAt(t, url, token)
}
