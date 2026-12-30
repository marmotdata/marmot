package mcp

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetsignal"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/consolepages"
	"github.com/marmotdata/marmot/internal/core/discoverlink"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/recent"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/plugin"
)

// These tools answer the questions people ask Marmot's Home and Ask Marmot about their own work, such as what needs them, which pipelines failed and what they own, as compact lists with names and links to each item's page in place of the panel's rows and buttons.

// RunLister lists pipeline runs, as the runs API does.
type RunLister interface {
	ListRunsWithFilters(ctx context.Context, pipelines, statuses []string, limit, offset int) ([]*plugin.Run, int, []string, error)
}

// ScheduleReader reads pipelines and their scheduled job runs.
type ScheduleReader interface {
	ListJobRuns(ctx context.Context, scheduleID *string, status *string, limit, offset int) ([]*runs.JobRun, int, error)
	SearchSchedules(ctx context.Context, filter runs.ScheduleFilter) ([]*runs.Schedule, int, error)
}

// RecentLister lists what a person opened recently in the UI.
type RecentLister interface {
	List(ctx context.Context, userID string, kinds []string, limit int) ([]recent.Item, error)
}

// MetricsReader reads the catalog's counts and most viewed assets.
type MetricsReader interface {
	GetTotalAssets(ctx context.Context) (int64, error)
	GetAssetsByType(ctx context.Context) (map[string]int64, error)
	GetAssetsByProvider(ctx context.Context) (map[string]int64, error)
	GetAssetsOwned(ctx context.Context) (int64, int64, error)
	GetTopAssets(ctx context.Context, timeRange metrics.TimeRange, limit int) ([]metrics.AssetCount, error)
}

// StaleLister lists the assets whose pipeline stopped refreshing them; the signals passed to WithSignals provide it when they can.
type StaleLister interface {
	ListStale(ctx context.Context, limit, offset int) (*assetsignal.StaleList, error)
}

// AttentionItem is one thing waiting on the caller, as Home's inbox lists it.
type AttentionItem struct {
	Kind          string
	ID            string
	Title         string
	State         string
	Since         time.Time
	Due           *time.Time
	TaskID        string
	AssetID       string
	ScheduleID    string
	ConnectionID  string
	Provider      string
	KnowledgeKind string
}

// AttentionReader is a build's own inbox, such as Cloud's, which also holds proposals, connections and chat routing. Without one the tool reads knowledge and pipelines itself.
type AttentionReader interface {
	Attention(ctx context.Context, p auth.Principal) ([]AttentionItem, int, error)
}

// Activity holds the services behind the activity tools. A nil service leaves its tool out.
type Activity struct {
	Runs      RunLister
	Schedules ScheduleReader
	Recent    RecentLister
	Metrics   MetricsReader
	Attention AttentionReader
}

// WithActivity gives the server the services behind get_my_attention, get_runs, get_recent_items and get_catalog_metrics.
func (s *Server) WithActivity(a Activity) *Server {
	s.activity = a
	return s
}

// may reports whether the caller holds a permission across the whole catalog: from their own roles, or from the access the request resolved, which also counts access policies.
func (tc *ToolContext) may(ctx context.Context, resource, action string) bool {
	if tc.principal == nil {
		return false
	}
	if tc.principal.IsAdmin() || tc.principal.HasPermission(resource, action) {
		return true
	}
	return common.HasPermission(ctx, resource, action)
}

// pageURL is an absolute link to one of Marmot's pages, or empty when the root URL is unknown.
func (tc *ToolContext) pageURL(path string) string {
	if tc.rootURL == "" || path == "" {
		return ""
	}
	return tc.rootURL + path
}

// mdLink renders a name as a Markdown link to its page, or the name alone when there is no page.
func mdLink(name, href string) string {
	name = strings.TrimSpace(oneLine(name))
	if name == "" {
		name = "(unnamed)"
	}
	label := strings.NewReplacer("[", "\\[", "]", "\\]").Replace(name)
	if href == "" {
		return label
	}
	return "[" + label + "](" + strings.NewReplacer("(", "%28", ")", "%29", " ", "%20").Replace(href) + ")"
}

// whenText is a time as "3 hours ago (2026-12-04 14:03 UTC)", which reads the same to a model and a person.
func whenText(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return fmt.Sprintf("%s (%s)", ago(t), t.UTC().Format("2006-01-02 15:04 UTC"))
}

const (
	attentionDescription = `What needs the user's attention in Marmot right now, most urgent first: knowledge they own that is due a review, in draft or in review, and failed pipelines they or their teams own, plus on Marmot Cloud the proposals waiting for their approval and connections that need signing in again. Each item links to where it is dealt with.

Use when the user asks what needs them, what is waiting on them, what they should look at, or for a morning check-in.`

	runsDescription = `List pipeline runs, newest first, with each run's status, when it ran, what it changed and, for a failed run, why it failed. Give pipeline (a pipeline name) to see one pipeline's runs and status (running, completed, failed or cancelled) to see only those; status failed also lists scheduled runs that failed before the plugin started.

Use when the user asks whether ingestion worked, what failed overnight, why a pipeline is failing or when an asset was last refreshed by its pipeline.`

	myAssetsDescription = `List the assets the user owns, directly or through a team they are in, newest first, each with its type, provider and a link to its page, and a link to see them all in Discover.

Use when the user asks what they or their teams own, or for "my tables", "my dashboards" and the like. To filter what they own by type or words, use search with owner me.`

	staleAssetsDescription = `List assets whose pipeline has stopped refreshing them: those not refreshed for more than twice their pipeline's schedule interval, longest first, each with when it was last refreshed and by which pipeline.

Use when the user asks what is out of date, stale or no longer updating in the catalog. Assets no enabled pipeline refreshes are never stale.`

	recentDescription = `List what the user opened most recently in Marmot's UI: assets, glossary terms, data products and saved queries, newest first, each with a link back to it.

Use when the user refers to something they were looking at a moment ago, such as "that table I had open" or "the term I was reading", or asks what they viewed recently.`

	metricsDescription = `Read catalog metrics: how many assets there are, by type and by provider, how many have an owner, and the most viewed assets over the last days (default 30).

Use when the user asks how big the catalog is, what it is made of, how much is owned or what people look at most. For counts of a filtered set, use search with limit 0.`

	discoverLinkDescription = `Make a link to Marmot's Discover page with filters (kind, types, providers, tags, owner) or a query in Marmot's query language, such as @type: "table" AND @provider: "kafka", and count what it lists. Returns an absolute URL to give the user.

Use when the user wants to browse or share a list in Marmot rather than read it here, or when a list is too long to show in full.`
)

type AttentionInput struct {
	Limit int `json:"limit,omitempty" jsonschema:"Items to list, 1 to 25. Default 25"`
}

type RunsInput struct {
	Pipeline string `json:"pipeline,omitempty" jsonschema:"Only this pipeline's runs, by its name"`
	Status   string `json:"status,omitempty" jsonschema:"Only runs in this state: running, completed, failed or cancelled"`
	Limit    int    `json:"limit,omitempty" jsonschema:"Runs to list, 1 to 50. Default 20"`
}

type MyAssetsInput struct {
	Limit  int `json:"limit,omitempty" jsonschema:"Assets to list, 1 to 50. Default 20"`
	Offset int `json:"offset,omitempty" jsonschema:"Assets to skip, for the next page. Default 0"`
}

type StaleAssetsInput struct {
	Limit  int `json:"limit,omitempty" jsonschema:"Assets to list, 1 to 50. Default 20"`
	Offset int `json:"offset,omitempty" jsonschema:"Assets to skip, for the next page. Default 0"`
}

type RecentInput struct {
	Limit int `json:"limit,omitempty" jsonschema:"Items to list, 1 to 50. Default 10"`
}

type MetricsInput struct {
	Days int `json:"days,omitempty" jsonschema:"How many days back the most viewed assets count from, 1 to 365. Default 30"`
	Top  int `json:"top,omitempty" jsonschema:"How many types, providers and most viewed assets to list, 1 to 25. Default 10"`
}

type DiscoverLinkInput struct {
	Kind      string   `json:"kind,omitempty" jsonschema:"Only this kind: asset, knowledge, glossary_term, data_product or team"`
	Types     []string `json:"types,omitempty" jsonschema:"Only assets of these types, such as Table or Dashboard"`
	Providers []string `json:"providers,omitempty" jsonschema:"Only assets from these providers, such as PostgreSQL or Kafka"`
	Tags      []string `json:"tags,omitempty" jsonschema:"Only assets carrying these tags"`
	Owner     string   `json:"owner,omitempty" jsonschema:"Only what this team or person owns: a team name, username, email, ID, or me"`
	Query     string   `json:"query,omitempty" jsonschema:"Words, or a query in Marmot's query language such as @type: \"table\" AND @tag: \"pii\""`
}

// toolEntry is one tool to offer a caller: its name, for the instructions, and how to add it.
type toolEntry struct {
	name string
	add  func(*mcpsdk.Server)
}

func entry[In any](tool *mcpsdk.Tool, h mcpsdk.ToolHandlerFor[In, any]) toolEntry {
	return toolEntry{name: tool.Name, add: func(s *mcpsdk.Server) { mcpsdk.AddTool(s, tool, h) }}
}

// activityTools are the activity tools this caller may use. A tool whose service this build lacks, or whose route the caller may not read, is left out, so an agent never sees a tool it would be refused.
func (s *Server) activityTools(ctx context.Context, tc *ToolContext) []toolEntry {
	var out []toolEntry
	// In a channel the answer is read by others, so what is the caller's own, their inbox and what they viewed, is left out.
	alone := !auth.IsNarrowed(tc.principal)
	if alone && (s.activity.Attention != nil || s.knowledgeService != nil || s.activity.Schedules != nil) {
		out = append(out, entry(&mcpsdk.Tool{Name: "get_my_attention", Title: "What needs me", Description: attentionDescription, Annotations: readOnlyTool, InputSchema: flatSchema[AttentionInput]()}, tc.getMyAttention))
	}
	if s.activity.Runs != nil && tc.may(ctx, "ingestion", "view") {
		out = append(out, entry(&mcpsdk.Tool{Name: "get_runs", Title: "Pipeline runs", Description: runsDescription, Annotations: readOnlyTool, InputSchema: flatSchema[RunsInput]()}, tc.getRuns))
	}
	if s.assetService != nil {
		out = append(out, entry(&mcpsdk.Tool{Name: "get_my_assets", Title: "What I own", Description: myAssetsDescription, Annotations: readOnlyTool, InputSchema: flatSchema[MyAssetsInput]()}, tc.getMyAssets))
	}
	if _, ok := s.signals.(StaleLister); ok {
		out = append(out, entry(&mcpsdk.Tool{Name: "get_stale_assets", Title: "Stale assets", Description: staleAssetsDescription, Annotations: readOnlyTool, InputSchema: flatSchema[StaleAssetsInput]()}, tc.getStaleAssets))
	}
	if alone && s.activity.Recent != nil {
		out = append(out, entry(&mcpsdk.Tool{Name: "get_recent_items", Title: "Recently viewed", Description: recentDescription, Annotations: readOnlyTool, InputSchema: flatSchema[RecentInput]()}, tc.getRecentItems))
	}
	if s.activity.Metrics != nil && tc.may(ctx, "metrics", "view") {
		out = append(out, entry(&mcpsdk.Tool{Name: "get_catalog_metrics", Title: "Catalog metrics", Description: metricsDescription, Annotations: readOnlyTool, InputSchema: flatSchema[MetricsInput]()}, tc.getCatalogMetrics))
	}
	return append(out, entry(&mcpsdk.Tool{Name: "discover_link", Title: "Link to Discover", Description: discoverLinkDescription, Annotations: readOnlyTool, InputSchema: flatSchema[DiscoverLinkInput]()}, tc.discoverLink))
}

// activityInstructions names the activity tools offered, so a client reaches for them on the questions they answer.
func activityInstructions(tools []toolEntry) string {
	var names []string
	for _, t := range tools {
		if t.name != "discover_link" {
			names = append(names, t.name)
		}
	}
	line := "Use discover_link for long lists, and pass on the links answers give."
	if len(names) > 0 {
		line = "For the user's own work use " + strings.Join(names, ", ") + ". " + line
	}
	return line
}

// Attention states, from most to least urgent, as Home's inbox names them.
const (
	stateOverdue        = "overdue"
	stateFailed         = "failed"
	stateNeedsReconnect = "needs_reconnect"
	stateProposed       = "proposed"
	stateInReview       = "in_review"
	stateReviewDue      = "review_due"
	stateNotSetUp       = "not_set_up"
	stateDraft          = "draft"
)

// maxAttention bounds the inbox: it is a glance, as on Home.
const maxAttention = 25

func (tc *ToolContext) getMyAttention(ctx context.Context, _ *mcpsdk.CallToolRequest, in AttentionInput) (*mcpsdk.CallToolResult, any, error) {
	if tc.principal == nil {
		return toolError(codePermission, "Marmot doesn't know who is asking, so nothing can be waiting on them."), nil, nil
	}
	limit, _ := pageBounds(in.Limit, 0, maxAttention, maxAttention)
	var items []AttentionItem
	var total int
	var err error
	if tc.activity.Attention != nil {
		items, total, err = tc.activity.Attention.Attention(ctx, tc.principal)
	} else {
		items, err = tc.catalogAttention(ctx)
		total = len(items)
	}
	if err != nil {
		log.Warn().Err(err).Msg("MCP get_my_attention failed")
		return unavailable("read what needs you"), nil, nil
	}
	return textResult(tc.renderAttention(items, total, limit)), nil, nil
}

// catalogAttention is the inbox read from what every build has: knowledge the caller or their teams own that is due a review or not yet in force, and failed pipelines they or their teams own. Each source is read only when the caller may read it through its own route.
func (tc *ToolContext) catalogAttention(ctx context.Context) ([]AttentionItem, error) {
	var items []AttentionItem
	uid := ""
	if tc.principal.Type() == auth.PrincipalTypeUser {
		uid = tc.principal.ID()
	}
	var teamIDs []string
	if uid != "" && tc.teamService != nil {
		teams, err := tc.teamService.ListUserTeams(ctx, uid)
		if err != nil {
			return nil, err
		}
		for _, t := range teams {
			teamIDs = append(teamIDs, t.ID)
		}
	}
	if tc.knowledgeService != nil {
		got, err := tc.knowledgeAttention(ctx, teamIDs)
		if err != nil {
			return nil, err
		}
		items = append(items, got...)
	}
	if tc.activity.Schedules != nil && uid != "" && tc.may(ctx, "ingestion", "view") {
		failed, _, err := tc.activity.Schedules.SearchSchedules(ctx, runs.ScheduleFilter{Status: runs.JobStatusFailed, Limit: 100})
		if err != nil {
			return nil, err
		}
		for _, s := range failed {
			if s.OwnerType == nil || s.OwnerID == nil {
				continue
			}
			if !(*s.OwnerType == "user" && *s.OwnerID == uid) && !(*s.OwnerType == "team" && slices.Contains(teamIDs, *s.OwnerID)) {
				continue
			}
			since := s.CreatedAt
			if s.LastRunAt != nil {
				since = *s.LastRunAt
			}
			items = append(items, AttentionItem{Kind: "pipeline", ID: s.ID, Title: s.Name, State: stateFailed, Since: since, ScheduleID: s.ID, Provider: s.PluginID})
		}
	}
	slices.SortStableFunc(items, func(a, b AttentionItem) int {
		return cmp.Or(cmp.Compare(urgency(a.State), urgency(b.State)), a.Since.Compare(b.Since))
	})
	return items, nil
}

// knowledgeAttention is the caller's and their teams' entries due a review, overdue a month after, then those in draft, in review or proposed.
func (tc *ToolContext) knowledgeAttention(ctx context.Context, teamIDs []string) ([]AttentionItem, error) {
	owner := knowledge.ListFilter{OwnerID: tc.principal.ID(), TeamIDs: teamIDs, Limit: 10}
	due := owner
	due.ReviewDue, due.Sort = true, "review"
	dueList, _, err := tc.knowledgeService.List(ctx, due)
	if err != nil {
		return nil, err
	}
	pending := owner
	pending.Sort = "updated"
	for _, k := range knowledge.Kinds() {
		for _, s := range k.Statuses {
			if s.State == knowledge.StatePending && !slices.Contains(pending.Statuses, s.Value) {
				pending.Statuses = append(pending.Statuses, s.Value)
			}
		}
	}
	pendingList, _, err := tc.knowledgeService.List(ctx, pending)
	if err != nil {
		return nil, err
	}
	var out []AttentionItem
	seen := map[string]bool{}
	for _, e := range dueList {
		if e.State == knowledge.StateHistorical || e.ReviewBy == nil {
			continue
		}
		by, err := time.Parse("2006-01-02", *e.ReviewBy)
		if err != nil {
			continue
		}
		state := stateReviewDue
		if time.Since(by) > 30*24*time.Hour {
			state = stateOverdue
		}
		seen[e.AssetID] = true
		out = append(out, AttentionItem{Kind: "knowledge", ID: e.AssetID, Title: e.Name, State: state, Since: by, Due: &by, AssetID: e.AssetID, KnowledgeKind: e.Kind})
	}
	for _, e := range pendingList {
		if seen[e.AssetID] {
			continue
		}
		state := stateInReview
		switch e.Status {
		case stateDraft:
			state = stateDraft
		case stateProposed:
			state = stateProposed
		}
		out = append(out, AttentionItem{Kind: "knowledge", ID: e.AssetID, Title: e.Name, State: state, Since: e.UpdatedAt, AssetID: e.AssetID, KnowledgeKind: e.Kind})
	}
	return out, nil
}

// urgency ranks a state as Home does: broken or late first, then decisions, then the caller's own unfinished work.
func urgency(state string) int {
	switch state {
	case stateOverdue, stateFailed, stateNeedsReconnect:
		return 0
	case stateDraft:
		return 2
	default:
		return 1
	}
}

// attentionPath is where an item is dealt with, as Home links it.
func attentionPath(it AttentionItem) string {
	switch {
	case it.Kind == "proposal" && it.ID != "":
		return actions.Path(it.ID)
	case it.Kind == "knowledge" && it.AssetID != "":
		return "/knowledge/" + url.PathEscape(it.AssetID)
	case it.Kind == "pipeline" && it.ScheduleID != "":
		return consolepages.Pipeline(it.ScheduleID)
	case it.Kind == "connection" && it.ConnectionID != "":
		return "/settings/connections/" + url.PathEscape(it.ConnectionID)
	case it.Kind == "chat_routing":
		return "/agents"
	}
	return ""
}

// attentionWords says what an item is waiting for, in the words Home uses.
func attentionWords(it AttentionItem) string {
	what := it.Kind
	switch it.Kind {
	case "knowledge":
		what = strings.ToLower(it.KnowledgeKind)
		if what == "" {
			what = "knowledge entry"
		}
	case "proposal":
		what = "change an agent asks for"
	case "connection":
		what = "connection"
		if it.Provider != "" {
			what = it.Provider + " connection"
		}
	case "chat_routing":
		return "changes agents ask for reach you nowhere in chat; set where approvals go"
	}
	switch it.State {
	case stateOverdue:
		return what + ", review overdue"
	case stateFailed:
		return what + ", last run failed"
	case stateNeedsReconnect:
		return what + ", needs signing in again"
	case stateProposed:
		if it.Kind == "proposal" {
			return what + ", waiting for your approval"
		}
		return what + ", proposed"
	case stateInReview:
		return what + ", in review"
	case stateReviewDue:
		return what + ", due a review"
	case stateDraft:
		return what + ", draft"
	}
	return what
}

func (tc *ToolContext) renderAttention(items []AttentionItem, total, limit int) string {
	var b strings.Builder
	if len(items) == 0 {
		b.WriteString("Nothing needs you in Marmot right now.")
		if home := tc.pageURL("/"); home != "" {
			fmt.Fprintf(&b, " Home: %s", home)
		}
		return b.String()
	}
	if total < len(items) {
		total = len(items)
	}
	shown := items
	if len(shown) > limit {
		shown = shown[:limit]
	}
	if total == 1 {
		b.WriteString("1 thing needs you, most urgent first:")
	} else {
		fmt.Fprintf(&b, "%d things need you, most urgent first:", total)
	}
	for _, it := range shown {
		fmt.Fprintf(&b, "\n- %s: %s", mdLink(it.Title, tc.pageURL(attentionPath(it))), oneLine(attentionWords(it)))
		switch {
		case it.Due != nil && (it.State == stateReviewDue || it.State == stateOverdue):
			fmt.Fprintf(&b, ", due %s", it.Due.Format("2 January 2006"))
		case it.Due != nil && it.Kind == "proposal":
			fmt.Fprintf(&b, ", expires %s", whenText(*it.Due))
		case !it.Since.IsZero():
			fmt.Fprintf(&b, ", since %s", ago(it.Since))
		}
	}
	if len(shown) < total {
		fmt.Fprintf(&b, "\n\n%d more are on Home", total-len(shown))
		if home := tc.pageURL("/"); home != "" {
			fmt.Fprintf(&b, ": %s", home)
		}
		b.WriteString(".")
	}
	return b.String()
}

// runStatuses are the run states get_runs takes, with the words people use for them.
var runStatuses = map[string]string{
	"running": "running", "completed": "completed", "succeeded": "completed", "success": "completed", "successful": "completed",
	"failed": "failed", "failure": "failed", "error": "failed", "errored": "failed", "cancelled": "cancelled", "canceled": "cancelled",
}

// maxRunWarnings bounds the warnings listed under one run.
const maxRunWarnings = 3

// runRow is a pipeline run as get_runs lists it, from a plugin run or a scheduled job that never started its plugin.
type runRow struct {
	pipeline string
	status   string
	at       time.Time
	took     time.Duration
	err      string
	warnings []string
	changes  string
	path     string
	cli      bool
}

func (tc *ToolContext) getRuns(ctx context.Context, _ *mcpsdk.CallToolRequest, in RunsInput) (*mcpsdk.CallToolResult, any, error) {
	if !tc.may(ctx, "ingestion", "view") {
		return notAllowed(ctx, "see pipeline runs", "ingestion:view", ""), nil, nil
	}
	if tc.activity.Runs == nil {
		return unavailable("read pipeline runs"), nil, nil
	}
	limit, _ := pageBounds(in.Limit, 0, 20, 50)
	status := ""
	if s := strings.ToLower(strings.TrimSpace(in.Status)); s != "" {
		var ok bool
		if status, ok = runStatuses[s]; !ok {
			return toolError(codeInvalidArgument, fmt.Sprintf("Unknown status %q. Use running, completed, failed or cancelled.", in.Status)), nil, nil
		}
	}
	pipeline := strings.TrimSpace(in.Pipeline)
	var pipelines, statuses []string
	if pipeline != "" {
		pipelines = []string{pipeline}
	}
	if status != "" {
		statuses = []string{status}
	}
	list, total, known, err := tc.activity.Runs.ListRunsWithFilters(ctx, pipelines, statuses, limit, 0)
	if err != nil {
		log.Warn().Err(err).Msg("MCP get_runs failed")
		return unavailable("read pipeline runs"), nil, nil
	}
	// Like the runs and schedules endpoints, a caller who may view ingestion but not manage it reads errors with the connection detail taken out, from copies so the stored runs are untouched.
	viewerOnly := !tc.may(ctx, "ingestion", "manage")
	rows := make([]runRow, 0, len(list))
	for _, r := range list {
		if viewerOnly {
			c := *r
			runs.RedactRunForViewer(&c)
			r = &c
		}
		rows = append(rows, pluginRunRow(r))
	}
	// A scheduled run that failed before its plugin started reported no run, so failures are also read from the scheduler
	if (status == "" || status == "failed") && tc.activity.Schedules != nil {
		failed := runs.JobStatusFailed
		jobs, _, err := tc.activity.Schedules.ListJobRuns(ctx, nil, &failed, limit, 0)
		if err != nil {
			log.Debug().Err(err).Msg("MCP get_runs could not read scheduled job runs")
		}
		for _, j := range jobs {
			if j.PluginRunID != nil || (pipeline != "" && !strings.EqualFold(j.PipelineName, pipeline)) {
				continue
			}
			if viewerOnly {
				c := *j
				runs.RedactJobRunConfig(&c)
				j = &c
			}
			rows = append(rows, jobRunRow(j))
			total++
		}
	}
	slices.SortStableFunc(rows, func(a, b runRow) int { return b.at.Compare(a.at) })
	if len(rows) > limit {
		rows = rows[:limit]
	}

	var b strings.Builder
	what := "pipeline run"
	if status != "" {
		what = status + " " + what
	}
	of := ""
	if pipeline != "" {
		of = " of " + pipeline
	}
	if len(rows) == 0 {
		fmt.Fprintf(&b, "No %ss%s.", what, of)
		if pipeline != "" && !slices.ContainsFunc(known, func(k string) bool { return strings.EqualFold(k, pipeline) }) && len(known) > 0 {
			fmt.Fprintf(&b, " No pipeline is called %q; pipelines with runs include %s.", pipeline, oneLine(strings.Join(firstN(known, 10), ", ")))
		}
		return textResult(b.String()), nil, nil
	}
	fmt.Fprintf(&b, "%s%s, newest first", plural(total, what), of)
	if len(rows) < total {
		fmt.Fprintf(&b, "; showing the latest %d", len(rows))
	}
	b.WriteString(":")
	for _, r := range rows {
		fmt.Fprintf(&b, "\n- %s: %s %s", mdLink(r.pipeline, tc.pageURL(r.path)), oneLine(r.status), whenText(r.at))
		if r.took > 0 {
			fmt.Fprintf(&b, ", took %s", r.took.Round(time.Second))
		}
		if r.changes != "" {
			fmt.Fprintf(&b, "; %s", r.changes)
		}
		if r.cli {
			b.WriteString(" (run from the CLI or API)")
		}
		if r.err != "" {
			fmt.Fprintf(&b, "\n  error: %s", truncate(oneLine(r.err), 300))
		}
		for i, w := range r.warnings {
			if i == maxRunWarnings {
				fmt.Fprintf(&b, "\n  %s", plural(len(r.warnings)-i, "more warning"))
				break
			}
			fmt.Fprintf(&b, "\n  warning: %s", truncate(oneLine(w), 300))
		}
	}
	if u := tc.pageURL(consolepages.Pipelines); u != "" {
		fmt.Fprintf(&b, "\n\nAll pipelines and their runs: %s", u)
	}
	return textResult(b.String()), nil, nil
}

func pluginRunRow(r *plugin.Run) runRow {
	row := runRow{pipeline: r.PipelineName, status: string(r.Status), at: r.StartedAt, err: r.ErrorMessage}
	if r.CompletedAt != nil {
		row.at = *r.CompletedAt
		row.took = r.CompletedAt.Sub(r.StartedAt)
	}
	if r.Summary != nil {
		row.changes = changesText(r.Summary.AssetsCreated, r.Summary.AssetsUpdated, r.Summary.AssetsDeleted, r.Summary.LineageCreated)
		row.warnings = r.Summary.Warnings
	}
	if id, ok := strings.CutPrefix(r.Owner, "schedule:"); ok && id != "" {
		row.path = consolepages.Pipeline(id)
	} else {
		row.cli = true
	}
	return row
}

func jobRunRow(j *runs.JobRun) runRow {
	row := runRow{pipeline: j.PipelineName, status: "failed before its plugin started", at: j.CreatedAt, err: deref(j.ErrorMessage), path: consolepages.Pipeline(deref(j.ScheduleID))}
	if j.FinishedAt != nil {
		row.at = *j.FinishedAt
	}
	return row
}

// changesText is what a run changed, leaving out what it did not.
func changesText(created, updated, deleted, lineage int) string {
	var parts []string
	for _, p := range []struct {
		n    int
		what string
	}{{created, "created"}, {updated, "updated"}, {deleted, "deleted"}} {
		if p.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", p.n, p.what))
		}
	}
	s := ""
	if len(parts) > 0 {
		s = "assets " + strings.Join(parts, ", ")
	}
	if lineage > 0 {
		s = strings.TrimPrefix(s+fmt.Sprintf(", %d lineage edges", lineage), ", ")
	}
	return s
}

// plural is a count with its noun, such as "1 run" or "3 runs".
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func firstN(ss []string, n int) []string {
	if len(ss) > n {
		return ss[:n]
	}
	return ss
}

func (tc *ToolContext) getMyAssets(ctx context.Context, _ *mcpsdk.CallToolRequest, in MyAssetsInput) (*mcpsdk.CallToolResult, any, error) {
	if tc.principal == nil {
		return toolError(codePermission, "Marmot doesn't know who is asking, so it can't tell what they own."), nil, nil
	}
	limit, offset := pageBounds(in.Limit, in.Offset, 20, 50)
	owners := []string{tc.principal.ID()}
	var teamNames []string
	if tc.teamService != nil {
		teams, err := tc.teamService.ListUserTeams(ctx, tc.principal.ID())
		if err != nil {
			log.Warn().Err(err).Msg("MCP get_my_assets could not read teams")
			return unavailable("read your teams"), nil, nil
		}
		for _, t := range teams {
			owners = append(owners, t.ID)
			teamNames = append(teamNames, oneLine(t.Name))
		}
	}
	list, total, err := tc.assetService.GetMyAssets(ctx, tc.principal.ID(), owners[1:], limit, offset)
	if err != nil {
		log.Warn().Err(err).Msg("MCP get_my_assets failed")
		return unavailable("read what you own"), nil, nil
	}
	var b strings.Builder
	whose := "you own"
	if len(teamNames) > 0 {
		whose = "you or your teams (" + strings.Join(teamNames, ", ") + ") own"
	}
	if total == 0 {
		if len(teamNames) == 0 {
			return textResult("You don't own anything in Marmot, and you aren't in a team."), nil, nil
		}
		return textResult(fmt.Sprintf("Nothing in Marmot is owned by you or your teams (%s).", strings.Join(teamNames, ", "))), nil, nil
	}
	fmt.Fprintf(&b, "%s %s", plural(total, "asset"), whose)
	if len(list) < total {
		fmt.Fprintf(&b, "; showing %d to %d", offset+1, offset+len(list))
	}
	b.WriteString(":")
	held := tc.held(ctx, entryIDs(list))
	for _, a := range list {
		b.WriteString("\n" + tc.assetRow(a) + heldNote(held[a.ID]))
	}
	if link, err := discoverlink.Build(discoverlink.Input{Owners: owners}); err == nil {
		if u := tc.pageURL(link.Path); u != "" {
			fmt.Fprintf(&b, "\n\n%s: %s", discoverlink.Label(total), u)
		}
	}
	if offset+len(list) < total {
		writeNext(&b, step{"next page", "get_my_assets", map[string]any{"offset": offset + len(list), "limit": limit}})
	}
	return textResult(b.String()), nil, nil
}

// assetRow is one asset on an activity list: its name linked to its page, its type and provider, flags that matter, and its id for fetch.
func (tc *ToolContext) assetRow(a *asset.Asset) string {
	var b strings.Builder
	fmt.Fprintf(&b, "- %s (%s", mdLink(deref(a.Name), assetURL(tc.rootURL, a)), oneLine(a.Type))
	if len(a.Providers) > 0 {
		fmt.Fprintf(&b, ", %s", oneLine(a.Providers[0]))
	}
	b.WriteString(")")
	if deprecated(a) {
		b.WriteString(" [deprecated]")
	}
	fmt.Fprintf(&b, "\n  id: %s", oneLine(idFor(a)))
	return b.String()
}

func (tc *ToolContext) getStaleAssets(ctx context.Context, _ *mcpsdk.CallToolRequest, in StaleAssetsInput) (*mcpsdk.CallToolResult, any, error) {
	lister, ok := tc.signals.(StaleLister)
	if !ok {
		return unavailable("read stale assets"), nil, nil
	}
	limit, offset := pageBounds(in.Limit, in.Offset, 20, 50)
	list, err := lister.ListStale(ctx, limit, offset)
	if err != nil {
		log.Warn().Err(err).Msg("MCP get_stale_assets failed")
		return unavailable("read stale assets"), nil, nil
	}
	var b strings.Builder
	if list == nil || list.Total == 0 {
		return textResult("No asset is stale: every pipeline-refreshed asset was refreshed within twice its pipeline's schedule interval."), nil, nil
	}
	verb := "are"
	if list.Total == 1 {
		verb = "is"
	}
	fmt.Fprintf(&b, "%s %s stale, longest unrefreshed first", plural(list.Total, "asset"), verb)
	if len(list.Assets) < list.Total {
		fmt.Fprintf(&b, "; showing %d to %d", offset+1, offset+len(list.Assets))
	}
	b.WriteString(":")
	for _, s := range list.Assets {
		m := s.MRN
		a := &asset.Asset{ID: s.ID, Name: &s.Name, Type: s.Type, Providers: s.Providers, MRN: &m}
		fmt.Fprintf(&b, "\n- %s (%s", mdLink(s.Name, assetURL(tc.rootURL, a)), oneLine(s.Type))
		if len(s.Providers) > 0 {
			fmt.Fprintf(&b, ", %s", oneLine(s.Providers[0]))
		}
		fmt.Fprintf(&b, "): last refreshed %s", whenText(s.LastRefreshedAt))
		if s.PipelineName != "" {
			fmt.Fprintf(&b, " by %s", oneLine(s.PipelineName))
		}
		fmt.Fprintf(&b, "\n  id: %s", oneLine(idFor(a)))
	}
	if offset+len(list.Assets) < list.Total {
		writeNext(&b, step{"next page", "get_stale_assets", map[string]any{"offset": offset + len(list.Assets), "limit": limit}})
	}
	return textResult(b.String()), nil, nil
}

func (tc *ToolContext) getRecentItems(ctx context.Context, _ *mcpsdk.CallToolRequest, in RecentInput) (*mcpsdk.CallToolResult, any, error) {
	if tc.principal == nil || tc.principal.Type() != auth.PrincipalTypeUser {
		return textResult("Only people have recently viewed items, and this identity isn't a person's account."), nil, nil
	}
	if tc.activity.Recent == nil {
		return unavailable("read your recent items"), nil, nil
	}
	limit, _ := pageBounds(in.Limit, 0, 10, 50)
	// The MCP route already needs asset and glossary view, which is what the recent items route asks of each kind
	items, err := tc.activity.Recent.List(ctx, tc.principal.ID(), []string{recent.KindAsset, recent.KindGlossaryTerm, recent.KindDataProduct, recent.KindSavedQuery}, limit)
	if err != nil {
		log.Warn().Err(err).Msg("MCP get_recent_items failed")
		return unavailable("read your recent items"), nil, nil
	}
	if len(items) == 0 {
		return textResult("Nothing viewed recently: only what is opened in Marmot's UI is listed, not what agents read."), nil, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s viewed most recently, newest first:", plural(len(items), "item"))
	for _, it := range items {
		href, what := "", recentKindWords(it)
		switch it.Kind {
		case recent.KindAsset:
			m := it.MRN
			href = assetURL(tc.rootURL, &asset.Asset{ID: it.ID, Name: &it.Name, Type: it.Type, Providers: []string{it.Provider}, MRN: &m})
		case recent.KindGlossaryTerm:
			href = termURL(tc.rootURL, it.ID)
		case recent.KindDataProduct:
			href = productURL(tc.rootURL, it.ID)
		case recent.KindSavedQuery:
			href = tc.pageURL("/query")
		}
		fmt.Fprintf(&b, "\n- %s (%s), viewed %s", mdLink(it.Name, href), oneLine(what), ago(it.ViewedAt))
		if it.Kind == recent.KindAsset && it.MRN != "" {
			fmt.Fprintf(&b, "\n  id: %s", oneLine(it.MRN))
		}
	}
	return textResult(b.String()), nil, nil
}

func recentKindWords(it recent.Item) string {
	switch it.Kind {
	case recent.KindAsset:
		if it.Provider != "" {
			return it.Type + ", " + it.Provider
		}
		return it.Type
	case recent.KindGlossaryTerm:
		return "glossary term"
	case recent.KindDataProduct:
		return "data product"
	case recent.KindSavedQuery:
		return "saved query"
	}
	return it.Kind
}

func (tc *ToolContext) getCatalogMetrics(ctx context.Context, _ *mcpsdk.CallToolRequest, in MetricsInput) (*mcpsdk.CallToolResult, any, error) {
	if !tc.may(ctx, "metrics", "view") {
		return notAllowed(ctx, "see how the catalog is used", "metrics:view", ""), nil, nil
	}
	m := tc.activity.Metrics
	if m == nil {
		return unavailable("read catalog metrics"), nil, nil
	}
	days := in.Days
	if days <= 0 {
		days = 30
	}
	days = min(days, 365)
	top, _ := pageBounds(in.Top, 0, 10, 25)

	total, err := m.GetTotalAssets(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("MCP get_catalog_metrics failed")
		return unavailable("read catalog metrics"), nil, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s in the catalog.", plural(int(total), "asset"))
	if owned, all, err := m.GetAssetsOwned(ctx); err == nil && all > 0 {
		fmt.Fprintf(&b, " %d of %d (%d%%) have an owner.", owned, all, owned*100/all)
	}
	if byType, err := m.GetAssetsByType(ctx); err == nil && len(byType) > 0 {
		b.WriteString("\n\nBy type:")
		tc.writeCounts(&b, byType, top, func(v string) discoverlink.Input { return discoverlink.Input{Kind: "asset", Types: []string{v}} })
	}
	if byProvider, err := m.GetAssetsByProvider(ctx); err == nil && len(byProvider) > 0 {
		b.WriteString("\n\nBy provider:")
		tc.writeCounts(&b, byProvider, top, func(v string) discoverlink.Input {
			return discoverlink.Input{Kind: "asset", Providers: []string{v}}
		})
	}
	end := time.Now()
	viewed, err := m.GetTopAssets(ctx, metrics.TimeRange{Start: end.AddDate(0, 0, -days), End: end}, top)
	switch {
	case err != nil:
		log.Debug().Err(err).Msg("MCP get_catalog_metrics could not read the most viewed assets")
	case len(viewed) == 0:
		fmt.Fprintf(&b, "\n\nNo asset was viewed in the last %d days.", days)
	default:
		fmt.Fprintf(&b, "\n\nMost viewed in the last %d days:", days)
		for _, v := range viewed {
			href := ""
			if a, err := tc.assetService.Get(ctx, v.AssetID); err == nil && a != nil {
				href = assetURL(tc.rootURL, a)
			}
			fmt.Fprintf(&b, "\n- %s (%s", mdLink(v.AssetName, href), oneLine(v.AssetType))
			if v.AssetProvider != "" {
				fmt.Fprintf(&b, ", %s", oneLine(v.AssetProvider))
			}
			fmt.Fprintf(&b, "): %s", plural(int(v.Count), "view"))
		}
	}
	if u := tc.pageURL("/metrics"); u != "" {
		fmt.Fprintf(&b, "\n\nMetrics page: %s", u)
	}
	return textResult(b.String()), nil, nil
}

// writeCounts lists a breakdown largest first, each count linked to the Discover list it counts.
func (tc *ToolContext) writeCounts(b *strings.Builder, counts map[string]int64, top int, filter func(string) discoverlink.Input) {
	ints := make(map[string]int, len(counts))
	for k, v := range counts {
		ints[k] = int(v)
	}
	keys := byCount(ints)
	for i, k := range keys {
		if i == top {
			fmt.Fprintf(b, "\n- and %d more", len(keys)-top)
			break
		}
		href := ""
		if link, err := discoverlink.Build(filter(k)); err == nil {
			href = tc.pageURL(link.Path)
		}
		fmt.Fprintf(b, "\n- %s: %d", mdLink(k, href), ints[k])
	}
}

func (tc *ToolContext) discoverLink(ctx context.Context, _ *mcpsdk.CallToolRequest, in DiscoverLinkInput) (*mcpsdk.CallToolResult, any, error) {
	input := discoverlink.Input{Kind: in.Kind, Types: in.Types, Providers: in.Providers, Tags: in.Tags, Query: in.Query}
	var notes []string
	if o := strings.TrimSpace(in.Owner); o != "" {
		if id, _, ok := tc.resolveOwnerFilter(ctx, o); ok {
			input.Owners = []string{id}
		} else {
			notes = append(notes, fmt.Sprintf("No team or person %q was found, so the link is not limited to an owner.", o))
		}
	}
	link, err := discoverlink.Build(input)
	if link.Note != "" {
		notes = append(notes, link.Note)
	}
	if err != nil {
		msg := strings.TrimSpace(strings.Join(append(notes, capitalise(err.Error())+"."), " "))
		return toolError(codeInvalidArgument, msg), nil, nil
	}
	total, unread := 0, ""
	if link.Countable && tc.searchService != nil {
		filter := link.SearchFilter()
		filter.Viewer = tc.principal
		if resp, err := tc.searchService.Search(ctx, filter); err == nil && resp != nil {
			total, unread = resp.Total, unsearched(resp.DocumentsSearched, resp.Incomplete)
		}
	}
	u := tc.pageURL(link.Path)
	if u == "" {
		u = link.Path
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[%s](%s)\n\nurl: %s", discoverlink.Label(total), u, u)
	if link.Countable && total == 0 && tc.searchService != nil && unread == "" {
		b.WriteString("\n\nNothing matches these filters right now, so the page will be empty.")
	}
	if len(notes) > 0 {
		b.WriteString("\n\n" + strings.Join(notes, " "))
	}
	return textResult(b.String()), nil, nil
}
