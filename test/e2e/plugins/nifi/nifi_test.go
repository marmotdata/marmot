//go:build e2e

// Package nifi tests the nifi plugin against a real Apache NiFi 2 seeded through its REST API from fixture/flow.json: two process groups under the root, three processors, a connection and a Kafka connection service.
package nifi

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var (
	zone = harness.UniqueName("e2e-nifi")
	// prefix makes the Kafka topic name unique to the run, because topic MRNs carry no zone.
	prefix = harness.UniqueName("e2e-nf")
)

var fx = harness.NewFixture("nifi")

// nifiPort is the host port NiFi is published on. NiFi rejects requests whose Host header is not listed in NIFI_WEB_PROXY_HOST, so the port must be known before it starts: the test picks a free one and compose.yml publishes and allows it (P2-19), instead of a fixed port two stacks would share.
var nifiPort = func() string {
	if p := os.Getenv("E2E_NIFI_PORT"); p != "" {
		return p
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	defer l.Close()
	p := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	os.Setenv("E2E_NIFI_PORT", p)
	return p
}()

var base = "https://127.0.0.1:" + nifiPort

// insecure trusts NiFi's self-signed certificate; the plugin is told the same with verify_ssl false.
var insecure = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

type api struct {
	t     *testing.T
	token string
}

func (a *api) call(method, path string, body, out any) {
	a.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			a.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, base+"/nifi-api"+path, reader)
	if err != nil {
		a.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+a.token)
	resp, err := insecure.Do(req)
	if err != nil {
		a.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		a.t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			a.t.Fatalf("%s %s: decoding: %v", method, path, err)
		}
	}
}

func login(t *testing.T) *api {
	t.Helper()
	resp, err := insecure.PostForm(base+"/nifi-api/access/token", url.Values{"username": {"admin"}, "password": {"e2e-password-123"}})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	tok, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("NiFi login: %d %s", resp.StatusCode, tok)
	}
	return &api{t: t, token: string(tok)}
}

type flow struct {
	Groups []struct {
		Key      string `json:"key"`
		Name     string `json:"name"`
		Comments string `json:"comments"`
		Services []struct {
			Key        string            `json:"key"`
			Name       string            `json:"name"`
			Type       string            `json:"type"`
			Properties map[string]string `json:"properties"`
		} `json:"services"`
		Processors []struct {
			Key              string            `json:"key"`
			Name             string            `json:"name"`
			Type             string            `json:"type"`
			SchedulingPeriod string            `json:"schedulingPeriod"`
			Comments         string            `json:"comments"`
			AutoTerminated   []string          `json:"autoTerminated"`
			Properties       map[string]string `json:"properties"`
		} `json:"processors"`
		Connections []struct {
			Source        string   `json:"source"`
			Destination   string   `json:"destination"`
			Relationships []string `json:"relationships"`
		} `json:"connections"`
	} `json:"groups"`
}

type entity struct {
	ID       string `json:"id"`
	Revision struct {
		Version int `json:"version"`
	} `json:"revision"`
	Component struct {
		ValidationStatus string `json:"validationStatus"`
	} `json:"component"`
}

func rev() map[string]any { return map[string]any{"version": 0} }

// seed creates the flow and returns the ids NiFi assigned, keyed by placeholder name.
func seed(t *testing.T, a *api) map[string]string {
	t.Helper()
	var f flow
	if err := json.Unmarshal([]byte(strings.ReplaceAll(string(fx.File(t, "fixture/flow.json")), "${P}", prefix)), &f); err != nil {
		t.Fatal(err)
	}
	var root entity
	a.call(http.MethodGet, "/process-groups/root", nil, &root)
	ids := map[string]string{"ROOT": root.ID}
	for i, g := range f.Groups {
		var pg entity
		a.call(http.MethodPost, "/process-groups/"+root.ID+"/process-groups", map[string]any{"revision": rev(), "component": map[string]any{"name": g.Name, "comments": g.Comments, "position": map[string]any{"x": i * 400, "y": 0}}}, &pg)
		ids["G_"+g.Key] = pg.ID
		for _, s := range g.Services {
			var cs entity
			a.call(http.MethodPost, "/process-groups/"+pg.ID+"/controller-services", map[string]any{"revision": rev(), "component": map[string]any{"name": s.Name, "type": s.Type, "properties": s.Properties}}, &cs)
			ids["S_"+s.Key] = cs.ID
		}
		for j, p := range g.Processors {
			props := map[string]string{}
			for k, v := range p.Properties {
				if svc, ok := strings.CutPrefix(v, "service:"); ok {
					v = ids["S_"+svc]
				}
				props[k] = v
			}
			cfg := map[string]any{"properties": props, "schedulingPeriod": p.SchedulingPeriod, "comments": p.Comments, "autoTerminatedRelationships": p.AutoTerminated}
			var pr entity
			a.call(http.MethodPost, "/process-groups/"+pg.ID+"/processors", map[string]any{"revision": rev(), "component": map[string]any{"name": p.Name, "type": p.Type, "position": map[string]any{"x": 0, "y": j * 200}, "config": cfg}}, &pr)
			ids["P_"+p.Key] = pr.ID
		}
		for _, c := range g.Connections {
			a.call(http.MethodPost, "/process-groups/"+pg.ID+"/connections", map[string]any{"revision": rev(), "component": map[string]any{
				"source":                map[string]any{"id": ids["P_"+c.Source], "groupId": pg.ID, "type": "PROCESSOR"},
				"destination":           map[string]any{"id": ids["P_"+c.Destination], "groupId": pg.ID, "type": "PROCESSOR"},
				"selectedRelationships": c.Relationships,
			}}, nil)
		}
	}
	return ids
}

// settle waits, with a deadline, until NiFi has finished validating every processor, since validation runs in the background.
func settle(t *testing.T, a *api, ids map[string]string) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		pending := false
		for k, id := range ids {
			if !strings.HasPrefix(k, "P_") {
				continue
			}
			var p entity
			a.call(http.MethodGet, "/processors/"+id, nil, &p)
			if p.Component.ValidationStatus == "VALIDATING" {
				pending = true
			}
		}
		if !pending {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("NiFi processors still validating after a minute")
		}
		time.Sleep(time.Second)
	}
}

func TestNiFi(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	a := login(t)
	ids := seed(t, a)
	if harness.Breaking() {
		// Break: Log audit is renamed.
		var p entity
		a.call(http.MethodGet, "/processors/"+ids["P_log"], nil, &p)
		a.call(http.MethodPut, "/processors/"+ids["P_log"], map[string]any{"revision": map[string]any{"version": p.Revision.Version}, "component": map[string]any{"id": ids["P_log"], "name": "Log everything"}}, nil)
	}
	settle(t, a, ids)
	ids["ZONE"] = zone
	ids["P"] = prefix
	ids["NIFI_PORT"] = nifiPort
	want := harness.LoadExpected(t, fx.Path("expected.json"), ids)

	p := c.CreatePipeline(t, harness.UniqueName("e2e-nifi"), "nifi", map[string]any{
		"host": base, "username": "admin", "password": "e2e-password-123", "verify_ssl": false, "zone": zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertRunAssets(t, c, run, want)
	// expected.json gives the first run's counters (P2-13): both are required and checked.
	if want.Run == nil || want.Run.AssetsCreated == nil || want.Run.LineageCreated == nil {
		t.Fatalf("expected.json must give run.assets_created and run.lineage_created")
	}
	if run.AssetsCreated != *want.Run.AssetsCreated {
		t.Errorf("first run created %d assets, want %d", run.AssetsCreated, *want.Run.AssetsCreated)
	}
	if run.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d lineage edges, want %d", run.LineageCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: deleting process group Audit removes it and its processor; the root group's invalid count, which NiFi aggregates over descendants, falls from 2 to 1.
	var audit entity
	a.call(http.MethodGet, "/process-groups/"+ids["G_audit"], nil, &audit)
	a.call(http.MethodDelete, "/process-groups/"+ids["G_audit"]+"?version="+strconv.Itoa(audit.Revision.Version), nil, nil)
	gone := []string{"mrn://asset/pipeline/nifi@" + zone + "/nifi-flow.audit", "mrn://asset/task/nifi@" + zone + "/nifi-flow.audit.log-audit"}
	after := want.Without(gone...)
	for i := range after.Assets {
		if after.Assets[i].MRN == "mrn://asset/pipeline/nifi@"+zone+"/nifi-flow" {
			md := map[string]any{}
			for k, v := range after.Assets[i].Metadata {
				md[k] = v
			}
			md["invalid_count"] = 1
			after.Assets[i].Metadata = md
		}
	}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after deleting a process group deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, after, gone...)
}
