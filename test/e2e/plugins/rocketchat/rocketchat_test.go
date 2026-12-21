//go:build e2e

// Package rocketchat tests the rocketchat plugin against a real Rocket.Chat on MongoDB, seeded through the REST API as Ada, the admin the environment creates: a bot user with a personal access token, a public and a private team, the rooms the bot belongs to (public channels, a read-only one in a team, a private group, an archived one, one deleted later and a discussion), rooms it is not in, and a direct message between Ada and the bot. The plugin signs in with the bot's token and catalogues private groups and teams too.
package rocketchat

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-rocketchat")

var fx = harness.NewFixture("rocketchat")

const (
	adaPass = "Ada-pass-12345!"
	botPass = "Marmot-pass-12345!"
	// dmText is the direct message's text, which must reach neither the catalog nor a trigger.
	dmText = "E2E-TRAP-DM salary details, outage"
)

// traps are values Rocket.Chat holds that the plugin must drop; none may reach the catalog.
var traps = []string{"ada@e2e.test", "marmot@e2e.test", "grace@e2e.test", "marmot.bot", "E2E-TRAP-DM", "usersCount"}

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// cred is a user ID and an auth token, sent as X-User-Id and X-Auth-Token.
type cred struct{ user, token string }

// api calls Rocket.Chat's REST API and returns the status and body.
func api(t *testing.T, base string, c cred, method, path string, body any, headers ...string) (int, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, base+"/api/v1"+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if c.user != "" {
		req.Header.Set("X-User-Id", c.user)
		req.Header.Set("X-Auth-Token", c.token)
	}
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

// apiObject calls the API and decodes a successful reply into a map.
func apiObject(t *testing.T, base string, c cred, method, path string, body any, headers ...string) map[string]any {
	t.Helper()
	status, raw := api(t, base, c, method, path, body, headers...)
	if status >= 300 {
		t.Fatalf("%s %s: %d %s", method, path, status, raw)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s %s: decoding %s: %v", method, path, raw, err)
	}
	return out
}

// login signs a user in with a password and returns their session.
func login(t *testing.T, base, user, pass string) cred {
	t.Helper()
	data := apiObject(t, base, cred{}, http.MethodPost, "/login", map[string]any{"user": user, "password": pass})["data"].(map[string]any)
	return cred{user: data["userId"].(string), token: data["authToken"].(string)}
}

func id(t *testing.T, obj map[string]any, key string) string {
	t.Helper()
	inner, _ := obj[key].(map[string]any)
	s, _ := inner["_id"].(string)
	if s == "" {
		t.Fatalf("no %s._id in %v", key, obj)
	}
	return s
}

// seeded holds what the seed made: the sessions, and the IDs Rocket.Chat chose.
type seeded struct {
	ada, bot cred
	ids      map[string]string
	dm       string
}

func seed(t *testing.T, base string) seeded {
	t.Helper()
	s := seeded{ada: login(t, base, "ada", adaPass), ids: map[string]string{}}
	post := func(path string, body map[string]any) map[string]any {
		return apiObject(t, base, s.ada, http.MethodPost, path, body)
	}
	post("/users.create", map[string]any{"name": "Marmot Bot", "username": "marmot.bot", "email": "marmot@e2e.test", "password": botPass, "roles": []string{"bot", "user"}, "verified": true, "joinDefaultChannels": false})
	post("/users.create", map[string]any{"name": "Grace Hopper", "username": "grace", "email": "grace@e2e.test", "password": "Grace-pass-12345!", "roles": []string{"user"}, "verified": true, "joinDefaultChannels": false})

	// The bot's personal access token, created as the bot, which confirms with its password.
	session := login(t, base, "marmot.bot", botPass)
	sum := sha256.Sum256([]byte(botPass))
	tok := apiObject(t, base, session, http.MethodPost, "/users.generatePersonalAccessToken", map[string]any{"tokenName": "marmot-e2e", "bypassTwoFactor": true}, "x-2fa-code", hex.EncodeToString(sum[:]), "x-2fa-method", "password")
	s.bot = cred{user: session.user, token: tok["token"].(string)}

	data := post("/teams.create", map[string]any{"name": "data", "type": 0, "members": []string{"marmot.bot"}})["team"].(map[string]any)
	s.ids["DATA_TEAM"] = data["_id"].(string)
	post("/channels.setTopic", map[string]any{"roomId": data["roomId"], "topic": "Data team"})
	post("/channels.setDescription", map[string]any{"roomId": data["roomId"], "description": "All things\ndata"})
	board := post("/teams.create", map[string]any{"name": "board", "type": 1, "members": []string{"marmot.bot"}})["team"].(map[string]any)
	s.ids["BOARD_TEAM"] = board["_id"].(string)
	post("/groups.setDescription", map[string]any{"roomId": board["roomId"], "description": "Board prep"})

	channel := func(key, name string, extra map[string]any) string {
		body := map[string]any{"name": name, "members": []string{"marmot.bot"}}
		for k, v := range extra {
			body[k] = v
		}
		rid := id(t, post("/channels.create", body), "channel")
		s.ids[key] = rid
		return rid
	}
	sales := channel("SALES", "sales", nil)
	post("/channels.setTopic", map[string]any{"roomId": sales, "topic": "Dashboards: https://bi.example.com/sales"})
	post("/channels.setDescription", map[string]any{"roomId": sales, "description": "Daily sales numbers"})
	pipes := channel("PIPELINES", "pipelines", map[string]any{"readOnly": true, "extraData": map[string]any{"teamId": s.ids["DATA_TEAM"]}})
	post("/channels.setDescription", map[string]any{"roomId": pipes, "description": "Where pipelines report"})
	doomed := channel("DOOMED", "doomed", nil)
	post("/channels.setDescription", map[string]any{"roomId": doomed, "description": "Deleted before the third run"})
	channel("BOARD_NEWS", "board-news", map[string]any{"extraData": map[string]any{"teamId": s.ids["BOARD_TEAM"]}})
	launch := channel("OLD_LAUNCH", "old-launch", nil)
	post("/channels.archive", map[string]any{"roomId": launch})
	post("/channels.create", map[string]any{"name": "lobby", "members": []string{"grace"}})

	leader := id(t, post("/groups.create", map[string]any{"name": "leadership", "members": []string{"marmot.bot"}}), "group")
	s.ids["LEADERSHIP"] = leader
	post("/groups.setDescription", map[string]any{"roomId": leader, "description": "Leadership team"})
	post("/groups.create", map[string]any{"name": "secrets", "members": []string{"grace"}})

	// A discussion in sales the bot is in, which is not a channel of its own.
	post("/rooms.createDiscussion", map[string]any{"prid": sales, "t_name": "sales-chat", "users": []string{"marmot.bot"}})
	// A direct message between Ada and the bot, which nothing may read.
	s.dm = id(t, post("/im.create", map[string]any{"username": "marmot.bot"}), "room")
	post("/chat.postMessage", map[string]any{"roomId": s.dm, "text": dmText})
	return s
}

func TestRocketChat(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "rocketchat", 3000)
	s := seed(t, base)
	if harness.Breaking() {
		// Break: archiving sales before the first run leaves it out, so its asset and edge are missing.
		apiObject(t, base, s.ada, http.MethodPost, "/channels.archive", map[string]any{"roomId": s.ids["SALES"]})
	}
	vars := map[string]string{"ZONE": zone}
	for k, v := range s.ids {
		vars[k] = v
		vars[k+"_LC"] = strings.ToLower(v)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), vars)

	p := c.CreatePipeline(t, harness.UniqueName("e2e-rocketchat"), "rocketchat", map[string]any{
		"url": base, "user_id": s.bot.user, "token": s.bot.token, "include_private": true, "zone": zone,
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
	assertNoTraps(t, c, want)
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertCatalog(t, c, want)

	testTools(t, base, s)

	// Source down: with Rocket.Chat unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: deleting doomed removes its asset with its edge.
	apiObject(t, base, s.ada, http.MethodPost, "/channels.delete", map[string]any{"roomId": s.ids["DOOMED"]})
	gone := []string{`mrn://asset/channel/rocket.chat@` + zone + `/"chat.acme.test".` + strings.ToLower(s.ids["DOOMED"])}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after deleting a channel deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)
}

// assertNoTraps reads every expected asset as Marmot serves it and fails on any trap value.
func assertNoTraps(t *testing.T, c *harness.Client, want *harness.Expected) {
	t.Helper()
	for _, a := range want.Assets {
		id := c.Resolve(t, a.MRN)
		if id == "" {
			continue
		}
		r := c.Do(t, http.MethodGet, "/api/v1/assets/"+id, nil)
		if r.Status != http.StatusOK {
			t.Fatalf("reading asset %s: status %d", a.MRN, r.Status)
		}
		for _, trap := range traps {
			if strings.Contains(string(r.Body), trap) {
				t.Errorf("asset %s carries %q, which the plugin must drop", a.MRN, trap)
			}
		}
	}
}
