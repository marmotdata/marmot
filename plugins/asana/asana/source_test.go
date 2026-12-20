package asana

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func discover(t *testing.T, f *fake, config pluginsdk.RawConfig) *pluginsdk.DiscoveryResult {
	t.Helper()
	if _, ok := config["token"]; !ok {
		config["token"] = testToken
	}
	result, err := (&Source{baseURL: f.srv.URL}).Discover(context.Background(), config)
	require.NoError(t, err)
	return result
}

func assetsByMRN(result *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		out[*a.MRN] = a
	}
	return out
}

func hasEdge(result *pluginsdk.DiscoveryResult, source, target, typ string) bool {
	for _, e := range result.Lineage {
		if e.Source == source && e.Target == target && e.Type == typ {
			return true
		}
	}
	return false
}

func mrnOf(typ string, parts ...string) string {
	c := &Config{}
	return c.AssetMRN(typ, provider, parts...)
}

func TestDiscoverEverything(t *testing.T) {
	f := newFake(t)
	f.pages = 1 // one item per page, so every list follows next_page
	result := discover(t, f, pluginsdk.RawConfig{"tags": []string{"asana"}})
	assets := assetsByMRN(result)

	want := map[string]string{
		mrnOf(workspaceType, "1001"):   "Acme",
		mrnOf(workspaceType, "1002"):   "Side projects",
		mrnOf(teamType, "2001"):        "Data Platform",
		mrnOf(teamType, "2002"):        "Marketing",
		mrnOf(projectType, "3001"):     "Warehouse migration",
		mrnOf(projectType, "3002"):     "Campaign Q1",
		mrnOf(projectType, "3004"):     "Garden",
		mrnOf(sectionType, "4001"):     "To do",
		mrnOf(sectionType, "4002"):     "Done",
		mrnOf(sectionType, "4003"):     "Untitled section",
		mrnOf(taskType, "9001"):        "Move the orders table",
		mrnOf(taskType, "9003"):        "Write launch copy",
		mrnOf(portfolioType, "5101"):   "Data roadmap",
		mrnOf(portfolioType, "5102"):   "Infrastructure",
		mrnOf(customFieldType, "6001"): "Priority",
		mrnOf(customFieldType, "6002"): "Estimate",
		mrnOf(goalType, "7201"):        "Reliable data",
		mrnOf(goalType, "7202"):        "Migrate the warehouse",
	}
	got := map[string]string{}
	for mrn, a := range assets {
		got[mrn] = *a.Name
	}
	assert.Equal(t, want, got, "archived project 3003 and completed task 9002 are left out by default")
	assert.Equal(t, "mrn://asset/custom-field/asana/6001", mrnOf(customFieldType, "6001"))

	p := assets[mrnOf(projectType, "3001")]
	assert.Equal(t, "Move the warehouse to the new cluster. See the runbook.", *p.Description)
	assert.Equal(t, map[string]any{
		"project_id": "3001", "workspace": "Acme", "team": "Data Platform", "archived": false, "from_template": true, "template": "Migration template",
		"url": "https://app.asana.com/0/3001/list", "created_at": "2026-01-05T10:00:00.000Z", "start_on": "2026-01-10", "due_on": "2027-03-31",
		"status_update": "Week 50: on track", "owner": "Ada Lovelace", "owners": []string{"Ada Lovelace"},
	}, p.Metadata)
	var cols []pluginsdk.Column
	require.NoError(t, json.Unmarshal([]byte(p.Schema["columns"]), &cols))
	assert.Equal(t, []pluginsdk.Column{
		{Name: "Priority", DataType: "enum", Nullable: true, Description: "How urgent"},
		{Name: "Estimate", DataType: "number", Nullable: true},
	}, cols)
	assert.Equal(t, []string{"asana"}, p.Tags)
	assert.Equal(t, "https://app.asana.com/0/3001/list", p.ExternalLinks[0].URL)

	task := assets[mrnOf(taskType, "9001")]
	assert.Equal(t, map[string]any{
		"task_id": "9001", "project": "Warehouse migration", "section": "To do", "completed": false, "subtype": "default_task",
		"url": "https://app.asana.com/0/3001/9001", "due_on": "2027-01-15", "created_at": "2026-11-01T10:00:00.000Z", "modified_at": "2026-12-18T10:00:00.000Z",
		"assignee": "Ada Lovelace", "owner": "Ada Lovelace", "owners": []string{"Ada Lovelace"}, "tags": []string{"blocked"},
	}, task.Metadata)
	assert.Equal(t, []string{"asana", "blocked"}, task.Tags)

	cf := assets[mrnOf(customFieldType, "6001")]
	assert.Equal(t, []string{"High", "Low"}, cf.Metadata["options"], "a disabled option is left out")
	assert.Equal(t, "enum", cf.Metadata["field_type"])
	assert.NotContains(t, cf.Metadata, "created_by")

	g := assets[mrnOf(goalType, "7201")]
	assert.Equal(t, "Q4 FY26", g.Metadata["time_period"])
	assert.Equal(t, "Grace Hopper", g.Metadata["owner"])
	assert.NotContains(t, g.Metadata, "status", "goal progress and status are left out")
	assert.Equal(t, []string{"Reliable data"}, assets[mrnOf(goalType, "7202")].Metadata["parent_goals"])

	pf := assets[mrnOf(portfolioType, "5101")]
	assert.Equal(t, "Roadmap review", pf.Metadata["status_update"])

	edges := []struct{ src, dst, typ string }{
		{mrnOf(workspaceType, "1001"), mrnOf(teamType, "2001"), "CONTAINS"},
		{mrnOf(teamType, "2001"), mrnOf(projectType, "3001"), "CONTAINS"},
		{mrnOf(workspaceType, "1002"), mrnOf(projectType, "3004"), "CONTAINS"},
		{mrnOf(projectType, "3001"), mrnOf(sectionType, "4001"), "CONTAINS"},
		{mrnOf(sectionType, "4001"), mrnOf(taskType, "9001"), "CONTAINS"},
		{mrnOf(portfolioType, "5101"), mrnOf(projectType, "3001"), "CONTAINS"},
		{mrnOf(portfolioType, "5101"), mrnOf(projectType, "3002"), "CONTAINS"},
		{mrnOf(portfolioType, "5101"), mrnOf(portfolioType, "5102"), "CONTAINS"},
		{mrnOf(workspaceType, "1001"), mrnOf(customFieldType, "6001"), "CONTAINS"},
		{mrnOf(workspaceType, "1001"), mrnOf(goalType, "7201"), "CONTAINS"},
		{mrnOf(teamType, "2001"), mrnOf(goalType, "7202"), "CONTAINS"},
		{mrnOf(goalType, "7201"), mrnOf(goalType, "7202"), "CONTAINS"},
		{mrnOf(projectType, "3001"), mrnOf(goalType, "7202"), "DEPENDS_ON"},
		{mrnOf(portfolioType, "5101"), mrnOf(goalType, "7201"), "DEPENDS_ON"},
	}
	for _, e := range edges {
		assert.True(t, hasEdge(result, e.src, e.dst, e.typ), "%s -%s-> %s", e.src, e.typ, e.dst)
	}
	for _, e := range result.Lineage {
		assert.NotContains(t, e.Target, "3999", "a portfolio item outside the run is not linked")
		assert.NotContains(t, e.Source, "9901", "a supporting task is not linked")
	}

	docs := map[string]string{}
	for _, d := range result.Documentation {
		docs[d.MRN] = d.Content
	}
	assert.Equal(t, "Move the warehouse to the new cluster.\nSee the runbook.", docs[mrnOf(projectType, "3001")])
	assert.Equal(t, "Copy orders, then switch readers.", docs[mrnOf(taskType, "9001")])
	assert.Equal(t, "Every dashboard on fresh data.", docs[mrnOf(goalType, "7201")])

	// People are asked for by display name only.
	for _, r := range f.requests {
		assert.NotContains(t, r.Query, "email", r.Path)
		assert.Equal(t, "Bearer "+testToken, r.Auth)
	}
	tasks := f.reqs(http.MethodGet, "/projects/3001/tasks")
	require.NotEmpty(t, tasks)
	assert.Contains(t, tasks[0].Query, "completed_since=now")
	assert.Contains(t, f.reqs(http.MethodGet, "/teams/2001/projects")[0].Query, "archived=false")
}

func TestDiscoverScopedToTeam(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, pluginsdk.RawConfig{
		"workspaces": []string{"1001"}, "teams": []string{"data platform"},
		"include_archived_projects": true, "include_completed_tasks": true, "include_descriptions": false,
	})
	assets := assetsByMRN(result)
	assert.Contains(t, assets, mrnOf(teamType, "2001"))
	assert.NotContains(t, assets, mrnOf(teamType, "2002"))
	assert.NotContains(t, assets, mrnOf(workspaceType, "1002"))
	assert.Contains(t, assets, mrnOf(projectType, "3003"), "archived projects included on request")
	assert.Contains(t, assets, mrnOf(taskType, "9002"), "completed tasks included on request")
	assert.NotContains(t, assets, mrnOf(projectType, "3002"))
	assert.Contains(t, assets, mrnOf(goalType, "7202"))
	assert.NotContains(t, assets, mrnOf(goalType, "7201"), "team scope reads team goals only")
	assert.NotContains(t, assets[mrnOf(goalType, "7202")].Metadata, "parent_goals")
	assert.Empty(t, result.Documentation)
	assert.True(t, hasEdge(result, mrnOf(portfolioType, "5101"), mrnOf(projectType, "3001"), "CONTAINS"))
	assert.False(t, hasEdge(result, mrnOf(portfolioType, "5101"), mrnOf(projectType, "3002"), "CONTAINS"))
	assert.Empty(t, f.reqs(http.MethodGet, "/projects?"), "a team scope never lists a plain workspace's projects")
	assert.NotContains(t, f.reqs(http.MethodGet, "/teams/2001/projects")[0].Query, "archived=")
	assert.NotContains(t, f.reqs(http.MethodGet, "/projects/3001/tasks")[0].Query, "completed_since")
}

func TestDiscoverIncludesOff(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, pluginsdk.RawConfig{
		"include_portfolios": false, "include_sections": false, "include_goals": false, "include_custom_fields": false, "include_tasks": false,
	})
	for _, a := range result.Assets {
		assert.Contains(t, []string{workspaceType, teamType, projectType}, a.Type)
	}
	assert.Empty(t, f.reqs(http.MethodGet, "/goals"))
	assert.Empty(t, f.reqs(http.MethodGet, "/portfolios"))
}

func TestMaxTasksPerProject(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, pluginsdk.RawConfig{"include_completed_tasks": true, "max_tasks_per_project": 1, "workspaces": []string{"1001"}})
	assets := assetsByMRN(result)
	assert.Contains(t, assets, mrnOf(taskType, "9001"))
	assert.NotContains(t, assets, mrnOf(taskType, "9002"), "reading stops at the cap")
}

func TestDiscoverIsIdempotent(t *testing.T) {
	f := newFake(t)
	strip := func(r *pluginsdk.DiscoveryResult) string {
		for i := range r.Assets {
			for j := range r.Assets[i].Sources {
				r.Assets[i].Sources[j].LastSyncAt = time.Time{}
			}
		}
		raw, err := json.Marshal(r)
		require.NoError(t, err)
		return string(raw)
	}
	assert.Equal(t, strip(discover(t, f, pluginsdk.RawConfig{})), strip(discover(t, f, pluginsdk.RawConfig{})))
}

func TestDiscoverFailsOnAnyFailedRead(t *testing.T) {
	for _, path := range []string{"/projects/3001/sections", "/projects/3001/tasks", "/portfolios/5101/items", "/goal_relationships", "/workspaces/1001/custom_fields"} {
		f := newFake(t)
		f.fail[path] = http.StatusForbidden
		_, err := (&Source{baseURL: f.srv.URL}).Discover(context.Background(), pluginsdk.RawConfig{"token": testToken})
		require.Error(t, err, path)
		assert.Contains(t, err.Error(), "403", path)
		assert.NotContains(t, err.Error(), testToken)
	}
}

func TestConfig(t *testing.T) {
	config, err := loadConfig(pluginsdk.RawConfig{"token": testToken})
	require.NoError(t, err)
	assert.True(t, config.IncludePortfolios && config.IncludeSections && config.IncludeGoals && config.IncludeCustomFields && config.IncludeTasks && config.IncludeDescriptions)
	assert.False(t, config.IncludeArchived || config.IncludeCompletedTasks)
	assert.Equal(t, defaultMaxTasks, config.MaxTasks)

	config, err = loadConfig(pluginsdk.RawConfig{"token": testToken, "include_tasks": false})
	require.NoError(t, err)
	assert.False(t, config.IncludeTasks)

	for _, bad := range []pluginsdk.RawConfig{
		{"token": testToken, "workspaces": []string{"acme"}},
		{"token": testToken, "max_tasks_per_project": 0.5},
		{"token": testToken, "max_tasks_per_project": 60000},
		{"token": testToken, "tools": map[string]any{"projects": []string{"x"}}},
		{"token": testToken, "teams": []string{" "}},
	} {
		_, err := (&Source{}).Validate(bad)
		assert.Error(t, err, bad)
	}

	_, err = (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"connection": "conn-1"})
	assert.ErrorIs(t, err, errConnectionNotExchanged)
	_, err = (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{})
	assert.ErrorContains(t, err, "no Asana access token")
}

func TestReadsRetryAfterRateLimit(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "2")
			writeErr(w, http.StatusTooManyRequests, "You have made too many requests recently.")
			return
		}
		writeData(w, map[string]any{"gid": "1"})
	}))
	t.Cleanup(srv.Close)
	c := newClient(context.Background(), srv.URL, testToken, "test")
	var slept []time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	var out named
	require.NoError(t, c.get(context.Background(), "/x", nil, &out))
	assert.Equal(t, "1", out.GID)
	assert.Equal(t, []time.Duration{2 * time.Second}, slept)

	// A wait past a minute is reported, not slept through.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "600")
		writeErr(w, http.StatusTooManyRequests, "slow down")
	}))
	t.Cleanup(srv2.Close)
	err := newClient(context.Background(), srv2.URL, testToken, "test").get(context.Background(), "/x", nil, &out)
	assert.Equal(t, http.StatusTooManyRequests, statusOf(err))
	assert.True(t, strings.Contains(err.Error(), "slow down"))
}
