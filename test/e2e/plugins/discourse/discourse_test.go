//go:build e2e

// Package discourse tests the discourse plugin against a real Discourse on PostgreSQL and Redis. fixture/setup.rb bootstraps the accounts and API keys, and the test seeds the rest through the REST API: categories two levels deep and a staff-only one, a tag group, a group, a wiki handbook linking to a runbook, a pinned welcome, a banner, topics that must not be catalogued (a chat topic, an untagged runbook, a staff-only wiki), a reply, and a private message and an email address as privacy traps. It runs the plugin through Marmot as a pipeline run with a read-only key and checks what lands against expected.json and the handbook's stored text, then a second run changes nothing, the forum going down fails a run without withdrawing anything, deleting the runbook withdraws it, and the tools and the trigger run over the plugin protocol with fixture/toolcall.
package discourse

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-discourse")

var fx = harness.NewFixture("discourse")

const (
	adminKey = "e2eadminkey0000000000000000000000000000000000000000000000000000"
	readKey  = "e2ereadkey00000000000000000000000000000000000000000000000000000"
	// Privacy traps: neither may reach the catalog.
	trapEmail = "ada@private.e2e.test"
	trapPM    = "salary review secret"
	trapReply = "a reply that is never catalogued"
)

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// forumAPI calls the forum's REST API with the admin key, acting as user.
type forumAPI struct {
	base string
}

func (a forumAPI) call(t *testing.T, method, path, user string, body any, out any) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, a.base+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Api-Key", adminKey)
	req.Header.Set("Api-Username", user)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		t.Fatalf("%s %s as %s: %d %s", method, path, user, resp.StatusCode, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s %s answered %s: %v", method, path, raw, err)
		}
	}
}

func (a forumAPI) category(t *testing.T, body map[string]any) int64 {
	t.Helper()
	var out struct {
		Category struct {
			ID int64 `json:"id"`
		} `json:"category"`
	}
	a.call(t, http.MethodPost, "/categories.json", "marmot", body, &out)
	return out.Category.ID
}

type post struct {
	ID      int64  `json:"id"`
	TopicID int64  `json:"topic_id"`
	Raw     string `json:"raw"`
}

func (a forumAPI) post(t *testing.T, user string, body map[string]any) post {
	t.Helper()
	var out post
	a.call(t, http.MethodPost, "/posts.json", user, body, &out)
	if out.TopicID == 0 {
		t.Fatalf("POST /posts.json %v made no topic", body)
	}
	return out
}

type seeded struct {
	ids  map[string]int64
	post map[string]int64
}

func (s seeded) vars(host string) map[string]string {
	v := map[string]string{"ZONE": zone, "HOST": host, "BASE": "http://" + host}
	for k, id := range s.ids {
		v[k] = strconv.FormatInt(id, 10)
	}
	return v
}

func seed(t *testing.T, a forumAPI) seeded {
	s := seeded{ids: map[string]int64{}, post: map[string]int64{}}
	s.ids["ENGINEERING"] = a.category(t, map[string]any{"name": "Engineering", "color": "0088cc", "text_color": "ffffff", "description": "How the engineering team builds and runs things."})
	s.ids["RUNBOOKS"] = a.category(t, map[string]any{"name": "Runbooks", "color": "00aa55", "text_color": "ffffff", "parent_category_id": s.ids["ENGINEERING"]})
	s.ids["LEADERSHIP"] = a.category(t, map[string]any{"name": "Leadership", "color": "aa0000", "text_color": "ffffff", "permissions": map[string]any{"staff": 1}})

	var tg struct {
		TagGroup struct {
			ID int64 `json:"id"`
		} `json:"tag_group"`
	}
	a.call(t, http.MethodPost, "/tag_groups.json", "marmot", map[string]any{"tag_group": map[string]any{"name": "Services", "tag_names": []string{"orders", "payments"}}}, &tg)
	s.ids["SERVICES"] = tg.TagGroup.ID
	var g struct {
		BasicGroup struct {
			ID int64 `json:"id"`
		} `json:"basic_group"`
	}
	a.call(t, http.MethodPost, "/admin/groups.json", "marmot", map[string]any{"group": map[string]any{"name": "oncall", "full_name": "On call", "visibility_level": 0, "usernames": "ada,marmot", "bio_raw": "The on-call rota."}}, &g)
	s.ids["ONCALL"] = g.BasicGroup.ID

	topic := func(key string, body map[string]any) {
		p := a.post(t, "marmot", body)
		s.ids[key] = p.TopicID
		s.post[key] = p.ID
	}
	topic("DEPLOY", map[string]any{"title": "Deploying the orders service", "category": s.ids["RUNBOOKS"], "tags": []string{"deploy", "orders"},
		"raw": "How to deploy the **orders** service with the deploy script.\n\nPing @ada if it fails."})
	topic("WELCOME", map[string]any{"title": "Welcome to the engineering forum", "category": s.ids["ENGINEERING"], "raw": "Read this before you post anything here."})
	topic("LUNCH", map[string]any{"title": "Lunch plans for Friday afternoon", "category": s.ids["ENGINEERING"], "raw": "Who wants pizza on Friday afternoon?"})
	topic("SCRATCH", map[string]any{"title": "Runbook scratch notes, untagged", "category": s.ids["RUNBOOKS"], "raw": "Half-written notes that carry no tags."})
	topic("PLANNING", map[string]any{"title": "Quarterly planning notes for staff", "category": s.ids["LEADERSHIP"], "raw": "Staff-only planning that stays out of the catalog."})
	topic("BANNER", map[string]any{"title": "Maintenance window on Saturday", "category": 3, "raw": "The forum is read-only on Saturday morning."})
	base := a.base
	topic("HANDBOOK", map[string]any{"title": "Orders service handbook", "category": s.ids["ENGINEERING"], "tags": []string{"orders"},
		"raw": fmt.Sprintf("The orders service takes payments and hands them to billing.\n\n## Shipping\n\nTo ship a change, follow [the deploy runbook](/t/deploying-the-orders-service/%d). Everyone should read [the welcome](%s/t/%d). Ignore [lunch](/t/%d).",
			s.ids["DEPLOY"], base, s.ids["WELCOME"], s.ids["LUNCH"])})

	a.call(t, http.MethodPut, fmt.Sprintf("/posts/%d/wiki", s.post["HANDBOOK"]), "marmot", map[string]any{"wiki": true}, nil)
	a.call(t, http.MethodPut, fmt.Sprintf("/posts/%d/wiki", s.post["PLANNING"]), "marmot", map[string]any{"wiki": true}, nil)
	a.call(t, http.MethodPut, fmt.Sprintf("/t/%d/status.json", s.ids["WELCOME"]), "marmot", map[string]any{"status": "pinned", "enabled": "true", "until": "2099-12-31"}, nil)
	a.call(t, http.MethodPut, fmt.Sprintf("/t/%d/make-banner.json", s.ids["BANNER"]), "marmot", nil, nil)
	a.post(t, "ada", map[string]any{"topic_id": s.ids["HANDBOOK"], "raw": "This is " + trapReply + ", written by Ada."})
	pm := a.post(t, "marmot", map[string]any{"title": "Salary review for Ada, private", "raw": "This message holds the " + trapPM + " for Ada.", "archetype": "private_message", "target_recipients": "ada"})
	s.ids["PM"] = pm.TopicID
	return s
}

func TestDiscourse(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)
	fx.Exec(t, "discourse", nil, "su", "discourse", "-c", "cd /var/www/discourse && bundle exec rails runner /fixture/setup.rb")

	host := "127.0.0.1:" + fx.Port(t, "discourse", 80)
	a := forumAPI{base: "http://" + host}
	s := seed(t, a)
	vars := s.vars(host)
	if harness.Breaking() {
		// Break: the handbook stops being a wiki before the first run, so its asset, its documentation and its edges are missing.
		a.call(t, http.MethodPut, fmt.Sprintf("/posts/%d/wiki", s.post["HANDBOOK"]), "marmot", map[string]any{"wiki": false}, nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), vars)

	p := c.CreatePipeline(t, harness.UniqueName("e2e-discourse"), "discourse", map[string]any{
		"url": a.base, "api_key": readKey, "topic_categories": []any{"engineering/runbooks"}, "topic_tags": []any{"deploy"}, "group_members": true, "zone": zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertRunAssets(t, c, run, want)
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

	// Documentation: the four topics carry their first posts, and the handbook's is its Markdown, with the reply left out.
	if run.DocumentationAdded != 4 {
		t.Errorf("first run added documentation to %d assets, want 4", run.DocumentationAdded)
	}
	handbook := "mrn://asset/topic/discourse@" + zone + `/"` + host + `".` + vars["HANDBOOK"]
	assertHandbookText(t, c, handbook, vars["DEPLOY"])

	// Privacy: no trap appears in any asset or document.
	for _, as := range want.Assets {
		raw := string(c.Do(t, http.MethodGet, "/api/v1/assets/"+c.Resolve(t, as.MRN), nil).Body)
		raw += string(c.Do(t, http.MethodGet, "/api/v1/assets/documentation?mrn="+url.QueryEscape(as.MRN), nil).Body)
		for _, trap := range []string{trapEmail, trapPM, trapReply, "Salary review"} {
			if strings.Contains(raw, trap) {
				t.Errorf("%s holds %q, which the plugin must never catalogue", as.MRN, trap)
			}
		}
	}

	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	harness.AssertIdempotentRun(t, c, run, again, want)
	if again.DocumentationAdded != 0 {
		t.Errorf("second run added documentation to %d assets, want 0", again.DocumentationAdded)
	}
	harness.AssertCatalog(t, c, want)

	// Source down: with the forum unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: deleting the runbook removes its asset and its edges; its tags stay, as the forum still lists them.
	a.call(t, http.MethodDelete, fmt.Sprintf("/t/%d.json", s.ids["DEPLOY"]), "marmot", nil, nil)
	gone := []string{"mrn://asset/topic/discourse@" + zone + `/"` + host + `".` + vars["DEPLOY"]}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after deleting a topic deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)

	testTools(t, a, s)
}

func assertHandbookText(t *testing.T, c *harness.Client, mrn, deploy string) {
	t.Helper()
	var docs []struct {
		Source  string `json:"source"`
		Content string `json:"content"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/assets/documentation?mrn="+url.QueryEscape(mrn), nil, http.StatusOK, &docs)
	if len(docs) != 1 {
		t.Fatalf("%s has %d documents, want 1: %+v", mrn, len(docs), docs)
	}
	if !strings.HasPrefix(docs[0].Source, "run:") {
		t.Errorf("%s's document has source %q, want a pipeline run's source", mrn, docs[0].Source)
	}
	for _, part := range []string{
		"The orders service takes payments and hands them to billing.",
		"## Shipping",
		"[the deploy runbook](/t/deploying-the-orders-service/" + deploy + ")",
	} {
		if !strings.Contains(docs[0].Content, part) {
			t.Errorf("%s's document is %q, want it to hold %q", mrn, docs[0].Content, part)
		}
	}
}
