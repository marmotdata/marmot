//go:build e2e

// Package mattermost tests the mattermost plugin against a real Mattermost Team Edition seeded with mmctl --local (fixture/seed.mmctl): a team, Ada as admin and a bot, the channels the bot belongs to (a public one, a private one, an archived one and one deleted later), a public and a private channel it is not in, and one channel Ada creates through the API so it has a creator. The plugin signs in with the bot's access token and catalogues private channels too.
package mattermost

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-mattermost")

var fx = harness.NewFixture("mattermost")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// mmctl runs one mmctl command over the container's local-mode socket and returns its output.
func mmctl(t *testing.T, args ...string) string {
	t.Helper()
	return fx.Exec(t, "mattermost", nil, append([]string{"mmctl", "--local"}, args...)...)
}

// splitLine splits a seed line on spaces, with "double quotes" grouping words.
func splitLine(line string) []string {
	var out []string
	var cur strings.Builder
	quoted, has := false, false
	for _, r := range line {
		switch {
		case r == '"':
			quoted, has = !quoted, true
		case r == ' ' && !quoted:
			if has {
				out = append(out, cur.String())
				cur.Reset()
				has = false
			}
		default:
			cur.WriteRune(r)
			has = true
		}
	}
	if has {
		out = append(out, cur.String())
	}
	return out
}

// api calls Mattermost's REST API with a token and returns the status and body.
func api(t *testing.T, base, token, method, path string, body any) (int, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, base+"/api/v4"+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

// apiObject calls the API and decodes a successful reply into a map.
func apiObject(t *testing.T, base, token, method, path string, body any) map[string]any {
	t.Helper()
	status, raw := api(t, base, token, method, path, body)
	if status >= 300 {
		t.Fatalf("%s %s: %d %s", method, path, status, raw)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s %s: decoding %s: %v", method, path, raw, err)
	}
	return out
}

// seeded holds what the seed made: the tokens, and the IDs Mattermost chose.
type seeded struct {
	adaToken, botToken string
	botID, team        string
	channels           map[string]string
}

// token generates a personal access token for a user and returns it.
func token(t *testing.T, username string) string {
	t.Helper()
	out := strings.TrimSpace(mmctl(t, "token", "generate", username, "e2e"))
	tok, _, ok := strings.Cut(out, ":")
	if !ok || len(tok) != 26 {
		t.Fatalf("token generate %s printed %q", username, out)
	}
	return tok
}

func seed(t *testing.T, base string) seeded {
	t.Helper()
	for _, line := range strings.Split(string(fx.File(t, "fixture/seed.mmctl")), "\n") {
		if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		mmctl(t, splitLine(line)...)
	}
	s := seeded{adaToken: token(t, "ada"), botToken: token(t, "marmot"), channels: map[string]string{}}
	mmctl(t, "user", "convert", "marmot", "--bot")

	s.team = apiObject(t, base, s.adaToken, http.MethodGet, "/teams/name/acme", nil)["id"].(string)
	s.botID = apiObject(t, base, s.adaToken, http.MethodGet, "/users/username/marmot", nil)["id"].(string)
	analytics := apiObject(t, base, s.adaToken, http.MethodPost, "/channels", map[string]any{
		"team_id": s.team, "name": "analytics", "display_name": "Analytics", "type": "O", "purpose": "Warehouse questions", "header": "Ask about **dbt**\nmodels",
	})["id"].(string)
	apiObject(t, base, s.adaToken, http.MethodPost, "/channels/"+analytics+"/members", map[string]any{"user_id": s.botID})
	for _, name := range []string{"town-square", "off-topic", "sales", "leadership", "analytics", "doomed"} {
		s.channels[name] = apiObject(t, base, s.adaToken, http.MethodGet, "/teams/"+s.team+"/channels/name/"+name, nil)["id"].(string)
	}
	return s
}

func TestMattermost(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "mattermost", 8065)
	s := seed(t, base)
	if harness.Breaking() {
		// Break: archiving Sales before the first run leaves it out, so its asset and edge are missing.
		mmctl(t, "channel", "archive", "acme:sales")
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{
		"ZONE": zone, "ACME": s.team,
		"TOWN_SQUARE": s.channels["town-square"], "OFF_TOPIC": s.channels["off-topic"], "SALES": s.channels["sales"],
		"LEADERSHIP": s.channels["leadership"], "ANALYTICS": s.channels["analytics"], "DOOMED": s.channels["doomed"],
	})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-mattermost"), "mattermost", map[string]any{
		"url": base, "token": s.botToken, "include_private": true, "zone": zone,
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

	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertCatalog(t, c, want)

	testTools(t, base, s)

	// Source down: with Mattermost unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: deleting Doomed for good removes its asset with its edge.
	mmctl(t, "channel", "delete", "acme:doomed", "--confirm")
	gone := []string{"mrn://asset/channel/mattermost@" + zone + "/" + s.team + "." + s.channels["doomed"]}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after deleting a channel deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)
}
