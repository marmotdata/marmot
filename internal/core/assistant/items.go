package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/core/consolepages"
)

// maxItems bounds one show_items list: a panel of rows, not a report.
const maxItems = 20

// itemKinds are the kinds of thing show_items can show, in the order its schema lists them.
var itemKinds = []string{"pipeline", "asset", "agent", "agent_run", "change", "run", "glossary_term", "data_product", "team", "knowledge"}

// kindName is what a kind of thing is in plain words, such as "Agent run", for one that has no name.
func kindName(kind string) string {
	words := strings.ReplaceAll(kind, "_", " ")
	if words == "" {
		return ""
	}
	return strings.ToUpper(words[:1]) + words[1:]
}

// itemRef is one thing the model asks to show: its kind and id, and what it read about it when the thing's own record has no status or time.
type itemRef struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Status string `json:"status,omitempty"`
	Time   string `json:"time,omitempty"`
	// name is what a read called it, when it should be shown only if the answer names it
	name string
	// listed marks a search hit: shown when the answer names it, or when the answer names none of what the turn found and so is about the list
	listed bool
}

// Item is one row show_items shows, built on the server from what the person may read, never from the model's words: its name, the plugin behind it for a logo, a status pill when it needs attention, a time and the page it links to.
type Item struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Type is an asset's type, which also says which kind of knowledge an entry is.
	Type string `json:"type,omitempty"`
	// Detail is a short second line, such as the agent a run or a change belongs to.
	Detail   string     `json:"detail,omitempty"`
	Provider string     `json:"provider,omitempty"`
	State    string     `json:"state,omitempty"`
	At       *time.Time `json:"at,omitempty"`
	Href     string     `json:"href"`
} // @name AssistantItem

// pillStates are the status pill's states. Only those that need attention are shown, so the ones that are the expected outcome, such as succeeded, are left out.
var pillStates = map[string]bool{
	"partial": true, "failed": true, "running": true, "queued": true, "stale": true, "denied": true,
	"cancelled": true, "pending": true, "historical": true, "review-due": true, "proposed": true, "draft": true, "overdue": true,
}

// pillState is a status word as a pill's state, or empty when it needs none.
func pillState(s string) string {
	s = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), "_", "-")
	switch s {
	case "error", "errored", "failure":
		s = "failed"
	case "in-progress", "claimed", "executing", "approving":
		s = "running"
	case "waiting", "awaiting-approval", "needs-approval":
		s = "proposed"
	}
	if pillStates[s] {
		return s
	}
	return ""
}

// showItems resolves what the model asked to show, as the person, keeping only what they may see, at most maxItems of it.
func showItems(ctx context.Context, tr *transport, refs []itemRef) (shown []Item, dropped int) {
	seen := map[string]bool{}
	for _, ref := range refs {
		if len(shown) >= maxItems {
			dropped++
			continue
		}
		ref.Kind = strings.TrimSpace(ref.Kind)
		ref.ID = strings.TrimSpace(ref.ID)
		key := ref.Kind + "\x00" + ref.ID
		if ref.ID == "" || seen[key] {
			dropped++
			continue
		}
		seen[key] = true
		it, ok := resolveItem(ctx, tr, ref)
		if !ok {
			dropped++
			continue
		}
		it.Kind = ref.Kind
		it.Name = truncate(oneLine(it.Name), 120)
		it.Detail = truncate(oneLine(it.Detail), 120)
		if it.Name == "" {
			it.Name = kindName(ref.Kind)
		}
		// The thing's own record decides its pill and time; what the model read fills in only where the record has none
		if it.State == "" && ref.Status != "" {
			it.State = pillState(ref.Status)
		}
		if it.At == nil && ref.Time != "" {
			if t, err := time.Parse(time.RFC3339, strings.TrimSpace(ref.Time)); err == nil {
				it.At = &t
			}
		}
		if _, ok := cleanPath(it.Href); !ok {
			it.Href = ""
		}
		shown = append(shown, it)
	}
	return shown, dropped
}

// itemResolvers read one thing of a kind that a build adds to itemKinds, as the person, from its id already escaped for a path. False means it is not there or not theirs to see.
var itemResolvers = map[string]func(ctx context.Context, tr *transport, id string) (Item, bool){}

func resolveItem(ctx context.Context, tr *transport, ref itemRef) (Item, bool) {
	id := url.PathEscape(ref.ID)
	switch ref.Kind {
	case "pipeline":
		var s pipelineRecord
		if !getJSON(ctx, tr, "/api/v1/ingestion/schedules/"+id, &s) || s.ID == "" {
			return Item{}, false
		}
		return Item{Name: s.Name, Provider: s.PluginID, State: jobState(deref(s.LastRunStatus)), At: s.LastRunAt, Href: pipelineHref(s.ID)}, true

	case "run":
		return resolveRun(ctx, tr, id)

	case "asset", "knowledge":
		a, ok := resolveAsset(ctx, tr, ref.ID)
		if !ok {
			return Item{}, false
		}
		it := Item{Name: deref(a.Name), Type: a.Type}
		if ref.Kind == "knowledge" {
			var e struct {
				Status    string     `json:"status"`
				State     string     `json:"state"`
				ReviewDue bool       `json:"review_due"`
				UpdatedAt *time.Time `json:"updated_at"`
			}
			if !getJSON(ctx, tr, "/api/v1/knowledge/entries/"+url.PathEscape(a.ID), &e) {
				return Item{}, false
			}
			switch {
			case e.ReviewDue:
				it.State = "review-due"
			case e.State == "historical":
				it.State = "historical"
			case strings.EqualFold(e.Status, "draft"):
				it.State = "draft"
			}
			it.At = e.UpdatedAt
			it.Href = "/knowledge/" + url.PathEscape(a.ID)
			return it, true
		}
		if len(a.Providers) > 0 {
			it.Provider = strings.ToLower(a.Providers[0])
		}
		if a.MRN != nil {
			it.Href = assetPage(*a.MRN)
		}
		return it, true

	case "agent":
		var t struct {
			ID      string          `json:"id"`
			Name    string          `json:"name"`
			LastRun *agentRunRecord `json:"last_run"`
		}
		if !getJSON(ctx, tr, "/api/v1/tasks/"+id, &t) || t.ID == "" {
			return Item{}, false
		}
		it := Item{Name: t.Name, Href: consolepages.Agent(t.ID)}
		if t.LastRun != nil {
			it.State, it.At = t.LastRun.state(), t.LastRun.at()
		}
		return it, true

	case "agent_run":
		var r agentRunRecord
		if !getJSON(ctx, tr, "/api/v1/task-runs/"+id, &r) || r.ID == "" {
			return Item{}, false
		}
		return Item{Name: r.TaskName, State: r.state(), At: r.at(), Href: consolepages.AgentRun(r.TaskID, r.ID)}, true

	case "change":
		var c struct {
			ID         string    `json:"id"`
			TaskName   string    `json:"task_name"`
			Summary    string    `json:"summary"`
			Action     string    `json:"action"`
			ToolTitle  string    `json:"tool_title"`
			Status     string    `json:"status"`
			ProposedAt time.Time `json:"proposed_at"`
		}
		if !getJSON(ctx, tr, "/api/v1/actions/"+id, &c) || c.ID == "" {
			return Item{}, false
		}
		return Item{Name: firstOf(c.Summary, c.ToolTitle, c.Action), Detail: c.TaskName, State: changeState(c.Status), At: firstTime(&c.ProposedAt), Href: "/actions/" + url.PathEscape(c.ID)}, true

	case "glossary_term":
		var g namedRecord
		if !getJSON(ctx, tr, "/api/v1/glossary/"+id, &g) || g.ID == "" {
			return Item{}, false
		}
		return Item{Name: g.Name, Href: "/glossary/" + url.PathEscape(g.ID)}, true

	case "data_product":
		var d namedRecord
		if !getJSON(ctx, tr, "/api/v1/products/"+id, &d) || d.ID == "" {
			return Item{}, false
		}
		return Item{Name: d.Name, Href: "/products/" + url.PathEscape(d.ID)}, true

	case "team":
		var t namedRecord
		if !getJSON(ctx, tr, "/api/v1/teams/"+id, &t) || t.ID == "" {
			return Item{}, false
		}
		return Item{Name: t.Name, Href: "/settings/teams/" + url.PathEscape(t.ID)}, true
	}
	if resolve, ok := itemResolvers[ref.Kind]; ok {
		return resolve(ctx, tr, id)
	}
	return Item{}, false
}

type namedRecord struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type pipelineRecord struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	PluginID      string     `json:"plugin_id"`
	LastRunAt     *time.Time `json:"last_run_at"`
	LastRunStatus *string    `json:"last_run_status"`
}

type assetRecord struct {
	ID        string   `json:"id"`
	Name      *string  `json:"name"`
	Type      string   `json:"type"`
	Providers []string `json:"providers"`
	MRN       *string  `json:"mrn"`
}

// resolveAsset reads an asset by its id or its MRN.
func resolveAsset(ctx context.Context, tr *transport, ref string) (*assetRecord, bool) {
	id := ref
	if strings.HasPrefix(ref, "mrn://") {
		var r struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		}
		if !getJSON(ctx, tr, "/api/v1/mrn/resolve?"+url.Values{"mrn": {ref}}.Encode(), &r) || r.ID == "" || (r.Kind != "" && r.Kind != "asset") {
			return nil, false
		}
		id = r.ID
	}
	var a assetRecord
	if !getJSON(ctx, tr, "/api/v1/assets/"+url.PathEscape(id), &a) || a.ID == "" {
		return nil, false
	}
	return &a, true
}

// resolveRun reads a pipeline run: a scheduled job, or a run a plugin reported, whose pipeline is then found by name for its page and logo.
func resolveRun(ctx context.Context, tr *transport, id string) (Item, bool) {
	var job struct {
		ScheduleID   *string    `json:"schedule_id"`
		PipelineName string     `json:"pipeline_name"`
		Status       string     `json:"status"`
		StartedAt    *time.Time `json:"started_at"`
		FinishedAt   *time.Time `json:"finished_at"`
		CreatedAt    time.Time  `json:"created_at"`
	}
	if getJSON(ctx, tr, "/api/v1/ingestion/runs/"+id, &job) && job.PipelineName != "" {
		it := Item{Name: job.PipelineName, State: jobState(job.Status), At: firstTime(job.FinishedAt, job.StartedAt, &job.CreatedAt), Href: consolepages.Pipelines}
		if sid := deref(job.ScheduleID); sid != "" {
			var s pipelineRecord
			if getJSON(ctx, tr, "/api/v1/ingestion/schedules/"+url.PathEscape(sid), &s) {
				it.Provider = s.PluginID
			}
			it.Href = pipelineHref(sid)
		}
		return it, true
	}
	var run struct {
		PipelineName string     `json:"pipeline_name"`
		Status       string     `json:"status"`
		StartedAt    time.Time  `json:"started_at"`
		CompletedAt  *time.Time `json:"completed_at"`
	}
	if !getJSON(ctx, tr, "/api/v1/runs/"+id, &run) || run.PipelineName == "" {
		return Item{}, false
	}
	it := Item{Name: run.PipelineName, State: pillState(run.Status), At: firstTime(run.CompletedAt, &run.StartedAt), Href: consolepages.Pipelines}
	var list struct {
		Schedules []pipelineRecord `json:"schedules"`
	}
	if getJSON(ctx, tr, "/api/v1/ingestion/schedules?"+url.Values{"search": {run.PipelineName}, "limit": {"10"}}.Encode(), &list) {
		for _, s := range list.Schedules {
			if s.Name == run.PipelineName {
				it.Provider, it.Href = s.PluginID, pipelineHref(s.ID)
				break
			}
		}
	}
	return it, true
}

// jobState is a run's status as a pill: none for one that succeeded.
func jobState(status string) string {
	switch status {
	case "pending":
		return "queued"
	case "claimed", "running":
		return "running"
	case "failed", "cancelled":
		return status
	}
	return ""
}

// agentRunRecord is what a row shows of an agent's run.
type agentRunRecord struct {
	ID         string     `json:"id"`
	TaskID     string     `json:"task_id"`
	TaskName   string     `json:"task_name"`
	Status     string     `json:"status"`
	Outcome    string     `json:"outcome"`
	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

func (r *agentRunRecord) state() string {
	if r.Status == "succeeded" && r.Outcome == "partial" {
		return "partial"
	}
	return jobState(r.Status)
}

func (r *agentRunRecord) at() *time.Time { return firstTime(r.FinishedAt, r.StartedAt, &r.CreatedAt) }

// changeState is a change's status as a pill: proposed while it waits for approval, and none once it was made.
func changeState(status string) string {
	switch status {
	case "pending", "approving":
		return "proposed"
	case "executing":
		return "running"
	case "failed", "refused":
		return "failed"
	case "stale":
		return "stale"
	case "rejected":
		return "denied"
	}
	return ""
}

func firstTime(ts ...*time.Time) *time.Time {
	for _, t := range ts {
		if t != nil && !t.IsZero() {
			return t
		}
	}
	return nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// getJSON reads one of Marmot's own endpoints as the person into dst. A refusal or a miss reads as false: the person may not see it.
func getJSON(ctx context.Context, tr *transport, target string, dst any) bool {
	res, err := tr.do(ctx, http.MethodGet, target, nil)
	if err != nil || res.Status != http.StatusOK {
		return false
	}
	return json.Unmarshal(res.Body, dst) == nil
}

// itemsResult is what the model hears after show_items.
func itemsResult(shown, dropped int) spoken {
	if shown == 0 {
		return told("Nothing was shown: none of those could be found, or the person may not see them. Answer in words, without ids.")
	}
	var rows fixedWords = "rows are"
	if shown == 1 {
		rows = "row is"
	}
	msg := told("%s %s shown to the person under your answer, each with its name, status, time and a link.", shown, rows)
	if dropped > 0 {
		msg = msg.and(told(" %s were left out: not found, repeated, past the limit of %s, or not the person's to see.", dropped, maxItems))
	}
	return msg.and(told(" Do not list them again in words. Finish, or add one short sentence if something needs saying."))
}
