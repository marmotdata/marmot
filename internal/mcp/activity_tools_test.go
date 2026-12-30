package mcp

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetsignal"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/recent"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/search"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/pkg/config"
)

const root = "https://m.example"

type stubRuns struct {
	runs []*plugin.Run
	got  [][]string
}

func (s *stubRuns) ListRunsWithFilters(_ context.Context, pipelines, statuses []string, limit, _ int) ([]*plugin.Run, int, []string, error) {
	s.got = append(s.got, append(append([]string{}, pipelines...), statuses...))
	var out []*plugin.Run
	for _, r := range s.runs {
		if len(pipelines) > 0 && r.PipelineName != pipelines[0] {
			continue
		}
		if len(statuses) > 0 && string(r.Status) != statuses[0] {
			continue
		}
		out = append(out, r)
	}
	total := len(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out, total, []string{"warehouse", "kafka"}, nil
}

type stubSchedules struct {
	jobs      []*runs.JobRun
	schedules []*runs.Schedule
}

func (s stubSchedules) ListJobRuns(context.Context, *string, *string, int, int) ([]*runs.JobRun, int, error) {
	return s.jobs, len(s.jobs), nil
}

func (s stubSchedules) SearchSchedules(context.Context, runs.ScheduleFilter) ([]*runs.Schedule, int, error) {
	return s.schedules, len(s.schedules), nil
}

type stubRecent struct {
	items []recent.Item
	user  string
}

func (s *stubRecent) List(_ context.Context, userID string, _ []string, _ int) ([]recent.Item, error) {
	s.user = userID
	return s.items, nil
}

type stubMetrics struct{ top []metrics.AssetCount }

func (stubMetrics) GetTotalAssets(context.Context) (int64, error) { return 120, nil }
func (stubMetrics) GetAssetsByType(context.Context) (map[string]int64, error) {
	return map[string]int64{"Table": 100, "Topic": 20}, nil
}
func (stubMetrics) GetAssetsByProvider(context.Context) (map[string]int64, error) {
	return map[string]int64{"PostgreSQL": 90, "Kafka": 30}, nil
}
func (stubMetrics) GetAssetsOwned(context.Context) (int64, int64, error) { return 60, 120, nil }
func (s stubMetrics) GetTopAssets(context.Context, metrics.TimeRange, int) ([]metrics.AssetCount, error) {
	return s.top, nil
}

type stubAttention struct{ items []AttentionItem }

func (s stubAttention) Attention(context.Context, auth.Principal) ([]AttentionItem, int, error) {
	return s.items, len(s.items) + 3, nil
}

type stubStale struct{ list *assetsignal.StaleList }

func (stubStale) IsStale(context.Context, string) (bool, error) { return false, nil }
func (s stubStale) ListStale(context.Context, int, int) (*assetsignal.StaleList, error) {
	return s.list, nil
}

// ownedAssets answers GetMyAssets for the owners it is asked about.
type ownedAssets struct {
	asset.Service
	assets []*asset.Asset
	teams  []string
}

func (o *ownedAssets) GetMyAssets(_ context.Context, _ string, teamIDs []string, _, _ int) ([]*asset.Asset, int, error) {
	o.teams = teamIDs
	return o.assets, len(o.assets), nil
}

func (o *ownedAssets) Get(_ context.Context, id string) (*asset.Asset, error) {
	for _, a := range o.assets {
		if a.ID == id {
			return a, nil
		}
	}
	return nil, asset.ErrAssetNotFound
}

type memberTeams struct {
	TeamService
	teams []*Team
}

func (m memberTeams) ListUserTeams(context.Context, string) ([]*Team, error) { return m.teams, nil }
func (m memberTeams) GetTeamByName(_ context.Context, name string) (*Team, error) {
	for _, t := range m.teams {
		if strings.EqualFold(t.Name, name) {
			return t, nil
		}
	}
	return nil, nil
}

// pendingKnowledge lists one entry due a review and one draft for the owner asked about.
type pendingKnowledge struct {
	stubKnowledge
	filters []knowledge.ListFilter
}

func (p *pendingKnowledge) List(_ context.Context, f knowledge.ListFilter) ([]knowledge.Summary, int, error) {
	p.filters = append(p.filters, f)
	if f.ReviewDue {
		by := time.Now().AddDate(0, 0, -45).Format("2006-01-02")
		return []knowledge.Summary{{AssetID: "k1", Name: "Refund policy", Kind: "Policy", ReviewBy: &by}}, 1, nil
	}
	return []knowledge.Summary{{AssetID: "k2", Name: "Deploy runbook", Kind: "Runbook", Status: "draft", UpdatedAt: time.Now().Add(-3 * time.Hour)}}, 1, nil
}

func activityContext(p stubPrincipal) *ToolContext {
	return &ToolContext{principal: p, rootURL: root}
}

func TestActivityToolsAreOfferedOnlyToThoseWhoMayUseThem(t *testing.T) {
	s := NewServer(&ownedAssets{}, nil, nil, nil, nil, nil, nil, nil, &config.Config{}, nil, nil, nil).
		WithSignals(stubStale{}).
		WithActivity(Activity{Runs: &stubRuns{}, Schedules: stubSchedules{}, Recent: &stubRecent{}, Metrics: stubMetrics{}})
	reader, instructions := listTools(t, s, stubPrincipal{permissions: map[string]bool{"assets:view": true}})
	for _, name := range []string{"get_my_attention", "get_my_assets", "get_stale_assets", "get_recent_items", "discover_link"} {
		assert.Contains(t, reader, name)
	}
	assert.NotContains(t, reader, "get_runs", "runs need ingestion:view")
	assert.NotContains(t, reader, "get_catalog_metrics", "metrics need metrics:view")
	assert.Contains(t, instructions, "get_my_attention")
	assert.NotContains(t, instructions, "get_runs")

	operator, _ := listTools(t, s, stubPrincipal{permissions: map[string]bool{"ingestion:view": true, "metrics:view": true}})
	assert.Contains(t, operator, "get_runs")
	assert.Contains(t, operator, "get_catalog_metrics")

	bare, _ := listTools(t, NewServer(nil, nil, nil, nil, nil, nil, nil, nil, &config.Config{}, nil, nil, nil), stubPrincipal{admin: true})
	assert.Equal(t, []string{"discover_link"}, filterActivity(bare), "without their services only the link remains")
}

func filterActivity(names []string) []string {
	var out []string
	for _, n := range names {
		switch n {
		case "get_my_attention", "get_runs", "get_my_assets", "get_stale_assets", "get_recent_items", "get_catalog_metrics", "discover_link":
			out = append(out, n)
		}
	}
	return out
}

func TestToolsRefuseCallersWithoutPermission(t *testing.T) {
	tc := activityContext(stubPrincipal{permissions: map[string]bool{"assets:view": true}})
	tc.activity = Activity{Runs: &stubRuns{runs: []*plugin.Run{{PipelineName: "warehouse", Status: plugin.StatusFailed}}}, Metrics: stubMetrics{}}

	res, _, err := tc.getRuns(context.Background(), nil, RunsInput{})
	require.NoError(t, err)
	assert.True(t, res.IsError)
	assert.Contains(t, resultText(t, res), "ingestion:view")
	assert.NotContains(t, resultText(t, res), "warehouse", "nothing is read for a refused caller")

	res, _, err = tc.getCatalogMetrics(context.Background(), nil, MetricsInput{})
	require.NoError(t, err)
	assert.True(t, res.IsError)
	assert.Contains(t, resultText(t, res), "metrics:view")

	var none *ToolContext = &ToolContext{}
	res, _, err = none.getMyAttention(context.Background(), nil, AttentionInput{})
	require.NoError(t, err)
	assert.True(t, res.IsError)
}

func TestAttentionUsesTheBuildsInboxAndLinksEachItem(t *testing.T) {
	tc := activityContext(stubPrincipal{})
	due := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	tc.activity.Attention = stubAttention{items: []AttentionItem{
		{Kind: "pipeline", ID: "s1", Title: "warehouse", State: stateFailed, Since: time.Now().Add(-2 * time.Hour), ScheduleID: "s1"},
		{Kind: "proposal", ID: "p1", TaskID: "t1", Title: "Tidy tags", State: stateProposed, Since: time.Now(), Due: &due},
		{Kind: "connection", ID: "c1", ConnectionID: "c1", Provider: "github", Title: "acme", State: stateNeedsReconnect},
	}}
	out := must(t)(tc.getMyAttention(context.Background(), nil, AttentionInput{Limit: 2}))
	assert.Contains(t, out, "6 things need you")
	assert.Contains(t, out, "- [warehouse](https://m.example/runs/s1): pipeline, last run failed, since 2 hours ago")
	assert.Contains(t, out, "[Tidy tags](https://m.example/actions/p1): change an agent asks for, waiting for your approval, expires")
	assert.NotContains(t, out, "acme", "the limit holds")
	assert.Contains(t, out, "4 more are on Home: https://m.example/.")
}

func TestAttentionWithoutAnInboxReadsKnowledgeAndOwnedPipelines(t *testing.T) {
	k := &pendingKnowledge{}
	team, other := "team-1", "team-9"
	user := "user"
	tc := activityContext(stubPrincipal{permissions: map[string]bool{"ingestion:view": true}})
	tc.knowledgeService = k
	tc.teamService = memberTeams{teams: []*Team{{ID: team, Name: "Data platform"}}}
	tc.activity.Schedules = stubSchedules{schedules: []*runs.Schedule{
		{ID: "s1", Name: "warehouse", OwnerType: &user, OwnerID: strPtr("stub")},
		{ID: "s2", Name: "events", OwnerType: strPtr("team"), OwnerID: &team},
		{ID: "s3", Name: "someone else's", OwnerType: strPtr("team"), OwnerID: &other},
		{ID: "s4", Name: "unowned"},
	}}
	out := must(t)(tc.getMyAttention(context.Background(), nil, AttentionInput{}))
	assert.Contains(t, out, "[Refund policy](https://m.example/knowledge/k1): policy, review overdue")
	assert.Contains(t, out, "[Deploy runbook](https://m.example/knowledge/k2): runbook, draft")
	assert.Contains(t, out, "[warehouse](https://m.example/runs/s1)")
	assert.Contains(t, out, "[events](https://m.example/runs/s2)")
	assert.NotContains(t, out, "someone else")
	assert.NotContains(t, out, "unowned")
	assert.Less(t, strings.Index(out, "warehouse"), strings.Index(out, "Deploy runbook"), "failures come before drafts")
	require.NotEmpty(t, k.filters)
	assert.Equal(t, "stub", k.filters[0].OwnerID)
	assert.Equal(t, []string{team}, k.filters[0].TeamIDs)

	// Without ingestion:view the pipelines are left out, as on Home
	tc.principal = stubPrincipal{}
	out = must(t)(tc.getMyAttention(context.Background(), nil, AttentionInput{}))
	assert.NotContains(t, out, "warehouse")
	assert.Contains(t, out, "Refund policy")
}

func TestAttentionWhenNothingWaits(t *testing.T) {
	tc := activityContext(stubPrincipal{})
	tc.activity.Attention = emptyAttention{}
	assert.Equal(t, "Nothing needs you in Marmot right now. Home: https://m.example/", must(t)(tc.getMyAttention(context.Background(), nil, AttentionInput{})))
}

type emptyAttention struct{}

func (emptyAttention) Attention(context.Context, auth.Principal) ([]AttentionItem, int, error) {
	return nil, 0, nil
}

func TestRunsListNewestFirstWithErrorsAndLinks(t *testing.T) {
	start := time.Now().Add(-3 * time.Hour)
	done := start.Add(90 * time.Second)
	r := &stubRuns{runs: []*plugin.Run{
		{PipelineName: "warehouse", Status: plugin.StatusFailed, StartedAt: start, CompletedAt: &done, ErrorMessage: "connection refused\nretrying", Owner: "schedule:s1"},
		{PipelineName: "kafka", Status: plugin.StatusCompleted, StartedAt: start.Add(-time.Hour), Summary: &plugin.RunSummary{AssetsCreated: 2, AssetsUpdated: 40, LineageCreated: 3, Warnings: []string{"Topic orders was not read.", "b", "c", "d"}}, Owner: "user:u1"},
	}}
	before := time.Now().Add(-time.Hour)
	never := &runs.JobRun{ID: "j1", ScheduleID: strPtr("s3"), PipelineName: "lake", Status: runs.JobStatusFailed, CreatedAt: before, ErrorMessage: strPtr("secret store unreachable")}
	reported := &runs.JobRun{ID: "j2", PipelineName: "warehouse", PluginRunID: strPtr("r1"), CreatedAt: before}
	tc := activityContext(stubPrincipal{permissions: map[string]bool{"ingestion:view": true}})
	tc.activity = Activity{Runs: r, Schedules: stubSchedules{jobs: []*runs.JobRun{never, reported}}}

	out := must(t)(tc.getRuns(context.Background(), nil, RunsInput{}))
	assert.Contains(t, out, "3 pipeline runs, newest first:")
	assert.Contains(t, out, "- [lake](https://m.example/runs/s3): failed before its plugin started")
	assert.Contains(t, out, "error: secret store unreachable")
	assert.Contains(t, out, "- [warehouse](https://m.example/runs/s1): failed ")
	assert.Contains(t, out, "took 1m30s")
	assert.Contains(t, out, "error: connection refused retrying")
	assert.Contains(t, out, "- kafka: completed ")
	assert.Contains(t, out, "assets 2 created, 40 updated, 3 lineage edges (run from the CLI or API)\n  warning: Topic orders was not read.\n  warning: b\n  warning: c\n  1 more warning")
	assert.Less(t, strings.Index(out, "lake"), strings.Index(out, "warehouse"))
	assert.Less(t, strings.Index(out, "warehouse"), strings.Index(out, "kafka"))
	assert.Contains(t, out, "All pipelines and their runs: https://m.example/runs")

	out = must(t)(tc.getRuns(context.Background(), nil, RunsInput{Status: "succeeded"}))
	assert.Contains(t, out, "1 completed pipeline run, newest first")
	assert.NotContains(t, out, "lake", "scheduler failures only join a list of failures")

	out = must(t)(tc.getRuns(context.Background(), nil, RunsInput{Pipeline: "nope", Status: "failed"}))
	assert.Contains(t, out, `No pipeline is called "nope"; pipelines with runs include warehouse, kafka.`)

	res, _, err := tc.getRuns(context.Background(), nil, RunsInput{Status: "exploded"})
	require.NoError(t, err)
	assert.True(t, res.IsError)
}

func TestMyAssetsListsWhatIOrMyTeamsOwnWithADiscoverLink(t *testing.T) {
	assets := &ownedAssets{assets: []*asset.Asset{tableAsset("a1", "orders", "Table", "PostgreSQL", "deprecated")}}
	tc := activityContext(stubPrincipal{})
	tc.assetService = assets
	tc.teamService = memberTeams{teams: []*Team{{ID: "t1", Name: "Billing"}}}
	out := must(t)(tc.getMyAssets(context.Background(), nil, MyAssetsInput{}))
	assert.Equal(t, []string{"t1"}, assets.teams)
	assert.Contains(t, out, "1 asset you or your teams (Billing) own:")
	assert.Contains(t, out, "- [orders](https://m.example/discover/table/postgresql/orders) (Table, PostgreSQL) [deprecated]\n  id: mrn://asset/table/postgresql/orders")
	assert.Contains(t, out, "See all 1 in Discover: https://m.example/discover?owner=stub%2Ct1")

	tc.teamService = memberTeams{}
	assets.assets = nil
	assert.Equal(t, "You don't own anything in Marmot, and you aren't in a team.", must(t)(tc.getMyAssets(context.Background(), nil, MyAssetsInput{})))
}

func TestStaleAssetsSayWhenAndByWhichPipeline(t *testing.T) {
	when := time.Now().Add(-72 * time.Hour)
	tc := activityContext(stubPrincipal{})
	tc.signals = stubStale{list: &assetsignal.StaleList{Total: 3, Assets: []assetsignal.StaleAsset{{ID: "a1", Name: "orders", MRN: "mrn://asset/table/postgresql/orders", Type: "Table", Providers: []string{"PostgreSQL"}, LastRefreshedAt: when, PipelineName: "warehouse"}}}}
	out := must(t)(tc.getStaleAssets(context.Background(), nil, StaleAssetsInput{Limit: 1}))
	assert.Contains(t, out, "3 assets are stale, longest unrefreshed first; showing 1 to 1:")
	assert.Contains(t, out, "- [orders](https://m.example/discover/table/postgresql/orders) (Table, PostgreSQL): last refreshed 3 days ago")
	assert.Contains(t, out, "by warehouse")
	assert.Contains(t, out, `get_stale_assets {"limit":1,"offset":1}`)

	tc.signals = stubStale{list: &assetsignal.StaleList{}}
	assert.Contains(t, must(t)(tc.getStaleAssets(context.Background(), nil, StaleAssetsInput{})), "No asset is stale")
}

func TestRecentItemsLinkEachKind(t *testing.T) {
	r := &stubRecent{items: []recent.Item{
		{Kind: recent.KindAsset, ID: "a1", Name: "orders", Type: "Table", Provider: "PostgreSQL", MRN: "mrn://asset/table/postgresql/orders", ViewedAt: time.Now()},
		{Kind: recent.KindAsset, ID: "k1", Name: "Refund policy", Type: "Policy", ViewedAt: time.Now()},
		{Kind: recent.KindGlossaryTerm, ID: "g1", Name: "MRR", ViewedAt: time.Now()},
		{Kind: recent.KindDataProduct, ID: "d1", Name: "Revenue", ViewedAt: time.Now()},
		{Kind: recent.KindSavedQuery, ID: "q1", Name: "Weekly orders", ViewedAt: time.Now()},
	}}
	tc := activityContext(stubPrincipal{})
	tc.activity.Recent = r
	out := must(t)(tc.getRecentItems(context.Background(), nil, RecentInput{}))
	assert.Equal(t, "stub", r.user)
	assert.Contains(t, out, "- [orders](https://m.example/discover/table/postgresql/orders) (Table, PostgreSQL), viewed within the hour\n  id: mrn://asset/table/postgresql/orders")
	assert.Contains(t, out, "- [Refund policy](https://m.example/knowledge/k1) (Policy)")
	assert.Contains(t, out, "- [MRR](https://m.example/glossary/g1) (glossary term)")
	assert.Contains(t, out, "- [Revenue](https://m.example/products/d1) (data product)")
	assert.Contains(t, out, "- [Weekly orders](https://m.example/query) (saved query)")

	tc.principal = serviceAccount{}
	assert.Contains(t, must(t)(tc.getRecentItems(context.Background(), nil, RecentInput{})), "Only people have recently viewed items")
}

type serviceAccount struct{ stubPrincipal }

func (serviceAccount) Type() auth.PrincipalType { return auth.PrincipalTypeServiceAccount }

func TestCatalogMetricsCountAndLinkToDiscover(t *testing.T) {
	assets := &ownedAssets{assets: []*asset.Asset{tableAsset("a1", "orders", "Table", "PostgreSQL")}}
	tc := activityContext(stubPrincipal{permissions: map[string]bool{"metrics:view": true}})
	tc.assetService = assets
	tc.activity.Metrics = stubMetrics{top: []metrics.AssetCount{{AssetID: "a1", AssetName: "orders", AssetType: "Table", AssetProvider: "PostgreSQL", Count: 42}, {AssetID: "gone", AssetName: "old", AssetType: "Table", Count: 1}}}
	out := must(t)(tc.getCatalogMetrics(context.Background(), nil, MetricsInput{Top: 1}))
	assert.Contains(t, out, "120 assets in the catalog. 60 of 120 (50%) have an owner.")
	assert.Contains(t, out, "By type:\n- [Table](https://m.example/discover?kind=asset&types=Table): 100\n- and 1 more")
	assert.Contains(t, out, "By provider:\n- [PostgreSQL](https://m.example/discover?kind=asset&providers=PostgreSQL): 90")
	assert.Contains(t, out, "Most viewed in the last 30 days:\n- [orders](https://m.example/discover/table/postgresql/orders) (Table, PostgreSQL): 42 views\n- old (Table): 1 view")
	assert.Contains(t, out, "Metrics page: https://m.example/metrics")
}

func TestDiscoverLinkResolvesTheOwnerAndCounts(t *testing.T) {
	fs := &fakeSearch{results: []*search.Result{assetResult("a1", "orders", "Table", "PostgreSQL"), assetResult("a2", "users", "Table", "PostgreSQL")}}
	tc := activityContext(stubPrincipal{})
	tc.searchService = fs
	tc.teamService = memberTeams{teams: []*Team{{ID: "t1", Name: "Billing"}}}

	out := must(t)(tc.discoverLink(context.Background(), nil, DiscoverLinkInput{Kind: "asset", Types: []string{"Table"}, Owner: "Billing"}))
	want := "https://m.example/discover?kind=asset&owner=t1&types=Table"
	assert.Contains(t, out, "[See all 2 in Discover]("+want+")")
	assert.Contains(t, out, "url: "+want)
	require.Len(t, fs.got, 1)
	assert.Equal(t, []string{"t1"}, fs.got[0].Owners)

	out = must(t)(tc.discoverLink(context.Background(), nil, DiscoverLinkInput{Query: `@provider: "postgresql"`}))
	assert.Contains(t, out, "(https://m.example/discover?q=%40provider%3A+%22postgresql%22)")
	assert.Equal(t, `@provider: "postgresql"`, fs.got[1].Query, "a query of fields is counted")

	out = must(t)(tc.discoverLink(context.Background(), nil, DiscoverLinkInput{Tags: []string{"pii"}, Owner: "Nobody"}))
	assert.Contains(t, out, `No team or person "Nobody" was found`)

	out = must(t)(tc.discoverLink(context.Background(), nil, DiscoverLinkInput{Query: "orders"}))
	assert.Contains(t, out, "[See all in Discover](https://m.example/discover?q=orders)", "word searches are not counted")

	res, _, err := tc.discoverLink(context.Background(), nil, DiscoverLinkInput{Query: `@nosuch: "x"`})
	require.NoError(t, err)
	assert.True(t, res.IsError)
	assert.Contains(t, resultText(t, res), "could not be read")
}

func TestSearchOffersTheWholeListInDiscover(t *testing.T) {
	fs := &fakeSearch{}
	for i := 0; i < 15; i++ {
		fs.results = append(fs.results, assetResult("a"+string(rune('a'+i)), "orders", "Table", "PostgreSQL"))
	}
	tc := &ToolContext{searchService: fs, rootURL: root, principal: stubPrincipal{}}
	limit := 5
	text, out := must2[SearchOutput](t)(tc.search(context.Background(), nil, SearchInput{Kinds: []string{"asset"}, Types: []string{"Table"}, Limit: &limit}))
	assert.Equal(t, "https://m.example/discover?kind=asset&types=Table", out.DiscoverURL)
	assert.Contains(t, text, "See all 15 in Discover: https://m.example/discover?kind=asset&types=Table")

	limit = 50
	_, out = must2[SearchOutput](t)(tc.search(context.Background(), nil, SearchInput{Limit: &limit}))
	assert.Empty(t, out.DiscoverURL, "no link when everything is shown")
}

func TestMdLinkEscapes(t *testing.T) {
	assert.Equal(t, `[a \[b\]](https://x/y%28z%29)`, mdLink("a [b]", "https://x/y(z)"))
	assert.Equal(t, "plain", mdLink("plain", ""))
	assert.Equal(t, "(unnamed)", mdLink(" ", ""))
}

// What a channel is told is read by others, so nothing that is the asker's alone is offered there.
func TestToolsAboutTheCallerAreNotOfferedInAChannel(t *testing.T) {
	s := NewServer(&ownedAssets{}, nil, nil, nil, nil, nil, nil, nil, &config.Config{}, nil, nil, nil).
		WithActivity(Activity{Runs: &stubRuns{}, Schedules: stubSchedules{}, Recent: &stubRecent{}, Metrics: stubMetrics{}}).
		WithTasks(&stubTasks{}, &stubChanges{})
	list := func(asker auth.Principal, audience ...string) []string {
		team := stubPrincipal{permissions: map[string]bool{}}
		for _, p := range audience {
			team.permissions[p] = true
		}
		return toolNames(t, s, auth.Narrow(asker, team))
	}
	admin := person{stubPrincipal{admin: true, permissions: map[string]bool{"assets:view": true, "ingestion:view": true, "metrics:view": true, "tasks:view": true, "tasks:read": true}}}
	names := list(admin, "assets:view", "ingestion:view", "tasks:view")
	assert.Contains(t, names, "get_runs")
	for _, name := range []string{"get_my_attention", "get_recent_items", "get_catalog_metrics", "list_tasks", "list_task_runs"} {
		assert.NotContains(t, names, name)
	}
	assert.Contains(t, list(admin, "tasks:view", "tasks:read"), "list_task_runs")
	assert.Contains(t, toolNames(t, s, admin), "get_my_attention")
}

// Ask Marmot's model passes a refusal on to the person, who can do nothing with a permission's name. An outside client still hears it.
func TestARefusalToTheAssistantNamesNoPermission(t *testing.T) {
	tc := activityContext(stubPrincipal{})
	ours, _, err := tc.getCatalogMetrics(origin.WithAssistant(context.Background()), nil, MetricsInput{})
	require.NoError(t, err)
	assert.Contains(t, resultText(t, ours), "The user may not see how the catalog is used.")
	assert.NotContains(t, resultText(t, ours), "metrics:view")
	other, _, err := tc.getCatalogMetrics(context.Background(), nil, MetricsInput{})
	require.NoError(t, err)
	assert.Contains(t, resultText(t, other), "metrics:view")
}
