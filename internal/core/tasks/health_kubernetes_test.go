package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/health"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

const clusterSource = "homelab"

// fakeCluster is a Kubernetes source beside the Grafana one.
type fakeCluster struct {
	*fakeGrafana
	says    string
	down    bool
	lacksIt bool
	calls   []pluginserve.ToolCall
}

func (c *fakeCluster) ServedTools(ctx context.Context, source string) (*pluginserve.ServedTools, bool, error) {
	if source != clusterSource {
		return c.fakeGrafana.ServedTools(ctx, source)
	}
	name := "list_unhealthy"
	if c.lacksIt {
		name = "workload_status"
	}
	m := []pluginsdk.ToolSpec{{
		Name: name, Version: 1, Title: "List", Description: "What is unhealthy", Targets: []pluginsdk.TargetKind{"kubernetes/cluster"},
		Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		Params: []pluginsdk.ToolParam{{Name: "limit", Description: "Most", Type: pluginsdk.ParamInt, Min: 1, Max: 400}},
	}}
	return &pluginserve.ServedTools{Manifest: m, ManifestDigest: pluginsdk.ManifestDigest(m),
		Policy: pluginserve.PolicySummary{ToolsAllowed: true, Tools: []pluginserve.ToolSummary{{Name: name, Read: true}}}}, true, nil
}

func (c *fakeCluster) ExecuteTool(ctx context.Context, call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
	if call.Source != clusterSource {
		return c.fakeGrafana.ExecuteTool(ctx, call)
	}
	c.calls = append(c.calls, call)
	if c.down {
		return nil, nil, errors.New("the cluster is down")
	}
	return &pluginsdk.ToolResult{Output: json.RawMessage(c.says), Untrusted: true}, &pluginserve.ToolReceipt{Status: "verified"}, nil
}

func newClusterHarness(t *testing.T, closed closedAssets, tool string) (*healthHarness, *fakeCluster) {
	t.Helper()
	h := newHealthHarness(t, closed)
	h.switchAlerts(t, false)
	c := &fakeCluster{fakeGrafana: h.grafana, says: `{"unhealthy": []}`}
	h.exec(t, `INSERT INTO ingestion_schedules (name, plugin_id, cron_expression) VALUES ($1, 'kubernetes', '')`, clusterSource)
	h.exec(t, `INSERT INTO pipeline_tools (schedule_id, tools) SELECT id, $2 FROM ingestion_schedules WHERE name = $1`, clusterSource, []string{tool})
	h.rebuild(c, fakeBox{})
	h.svc.health = h.store
	return h, c
}

// brought says that the cluster's own pipeline put an asset into the catalog.
func (h *healthHarness) brought(t *testing.T, ids ...string) {
	t.Helper()
	h.exec(t, `INSERT INTO asset_schedules (asset_id, schedule_id) SELECT unnest($2::text[]), id FROM ingestion_schedules WHERE name = $1`, clusterSource, ids)
}

func TestHealthOfAWorkloadIsWhatKubernetesSays(t *testing.T) {
	h, c := newClusterHarness(t, nil, "list_unhealthy")
	h.workload(t, "api", "Deployment", "east", "payments", "api", nil)
	h.workload(t, "nightly", "CronJob", "east", "payments", "nightly", nil)
	// The same names in a cluster that another pipeline brought
	h.workload(t, "elsewhere", "Deployment", "west", "payments", "api", nil)
	h.brought(t, "api", "nightly")
	c.says = `{"unhealthy": [
		{"kind": "deployment", "namespace": "payments", "name": "api", "condition": "crash_looping", "reason": "CrashLoopBackOff"},
		{"kind": "deployment", "namespace": "payments", "name": "api", "condition": "oom_killed", "reason": "OOMKilled", "since": "` + startedAt + `"},
		{"kind": "deployment", "namespace": "payments", "name": "api", "condition": "made_up"},
		{"kind": "cronjob", "namespace": "payments", "name": "nightly", "condition": "job_failed", "reason": "BackoffLimitExceeded", "since": "` + startedAt + `"},
		{"kind": "daemonset", "namespace": "payments", "name": "log", "condition": "crash_looping"},
		{"kind": "node", "name": "n1", "condition": "node_unhealthy", "reason": "NotReady", "since": "` + startedAt + `"},
		{"kind": "node", "name": "n1", "condition": "node_unhealthy", "reason": "DiskPressure", "since": "` + startedAt + `"}]}`
	h.poll(t)
	first := h.clock
	if call := c.calls[0]; call.Request.Tool != "list_unhealthy" || call.Request.Identity != alertWatchIdentity || call.Request.Params["limit"] != int64(400) {
		t.Errorf("the read is Marmot's own and asks for all it can have: %+v", call.Request)
	}
	h.poll(t)

	r := h.report(t, operator, health.Ask{})
	if r.State != health.StateWrong || r.Total != 6 {
		t.Fatalf("each thing Kubernetes says is told once, in a word Marmot knows: %+v", r)
	}
	on := map[string]string{}
	for _, st := range r.Statements {
		on[st.Name+" "+st.Quote] = st.AssetID
		if st.Provider != "kubernetes" || st.Source != clusterSource {
			t.Errorf("it is the cluster that says so: %+v", st)
		}
		// 3. A time only where Kubernetes gives one
		if own := st.Since.Format(time.RFC3339) == startedAt; own != st.SinceKnown || !own && !st.Since.Equal(first) {
			t.Errorf("%s is since %s, known %t", st.Name, st.Since, st.SinceKnown)
		}
	}
	for name, id := range map[string]string{
		"deployment payments/api CrashLoopBackOff": "api", "deployment payments/api OOMKilled": "api", "cronjob payments/nightly BackoffLimitExceeded": "nightly",
		"daemonset payments/log ": "", "node n1 NotReady": "", "node n1 DiskPressure": "",
	} {
		if got, there := on[name]; !there || got != id {
			t.Errorf("%q is about %q, not %q (there %t)", name, id, got, there)
		}
	}
	if r := h.report(t, viewsAssets, health.Ask{AssetID: "api"}); r.Total != 2 || r.Statements[0].Name != "" || r.Statements[0].Quote != "" {
		t.Errorf("whoever sees the thing is told what is wrong, without the source's words: %+v", r)
	}

	// Gone from a whole read is no longer reported, once
	c.says = `{"unhealthy": [{"kind": "deployment", "namespace": "payments", "name": "api", "condition": "crash_looping"}]}`
	h.poll(t)
	ended := h.clock
	h.poll(t)
	r = h.report(t, viewsAssets, health.Ask{AssetID: "api", Ended: true})
	if r.Total != 2 || r.Statements[0].Code != health.CodeCrashLooping || !r.Statements[0].Since.Equal(first) || r.Statements[1].State != health.StateEnded || !r.Statements[1].EndedAt.Equal(ended) {
		t.Errorf("one holds since it was first read and the other ended at the read without it: %+v", r)
	}
}

func TestHealthOfAClusterThatIsReadInPartIsNotKnown(t *testing.T) {
	h, c := newClusterHarness(t, nil, "list_unhealthy")
	h.workload(t, "api", "Deployment", "", "payments", "api", nil)
	h.brought(t, "api")
	node := `{"kind": "node", "name": "n1", "condition": "node_unhealthy", "reason": "NotReady"}`
	api := `{"kind": "deployment", "namespace": "payments", "name": "api", "condition": "crash_looping"}`
	c.says = `{"unhealthy": [` + node + `,` + api + `]}`
	h.poll(t)

	// The right to nodes is taken away: what was said of them is neither wrong now nor over, but not known
	c.says = `{"unhealthy": [` + api + `], "not_read": ["nodes", "anything"]}`
	for range 4 {
		h.poll(t)
	}
	r := h.report(t, operator, health.Ask{Ended: true})
	if r.Total != 2 || r.Statements[0].AssetID != "api" || r.Statements[1].Code != health.CodeNodeUnhealthy || r.Statements[1].State != health.StateNotKnown {
		t.Errorf("a node that can't be read any more isn't right again: %+v", r.Statements)
	}
	for _, src := range r.Sources {
		if src.Source == clusterSource && (src.State != health.StateRead || len(src.NotRead) != 1 || src.NotRead[0] != health.Nodes) {
			t.Errorf("the source says that nodes aren't read: %+v", src)
		}
	}

	c.says = `{"unhealthy": [], "truncated": true}`
	h.poll(t)
	if r := h.report(t, operator, health.Ask{Ended: true}); r.Total != 2 || r.Statements[0].EndedAt != nil || r.Statements[1].EndedAt != nil {
		t.Errorf("a read that was cut ends nothing: %+v", r.Statements)
	}
	h.workload(t, "web", "Deployment", "", "payments", "web", nil)
	if r := h.report(t, viewsAssets, health.Ask{AssetID: "web"}); r.State != health.StateNotKnown {
		t.Errorf("nor does it say that another thing is fine: %+v", r)
	}
	c.down = true
	for range 5 {
		h.poll(t)
	}
	if r := h.report(t, viewsAssets, health.Ask{AssetID: "api"}); r.State != health.StateNotKnown {
		t.Errorf("a cluster that doesn't answer is not known: %+v", r)
	}
}

func TestHealthReadsNoClusterThatNobodySwitchedOn(t *testing.T) {
	for name, set := range map[string]func(*fakeCluster) string{
		// Live data was on before the plugin had the tool
		"other reads are on":  func(*fakeCluster) string { return "workload_status" },
		"the plugin is older": func(c *fakeCluster) string { c.lacksIt = true; return "list_unhealthy" },
	} {
		h, c := newClusterHarness(t, nil, "none")
		h.exec(t, `UPDATE pipeline_tools SET tools = $2 WHERE schedule_id = (SELECT id FROM ingestion_schedules WHERE name = $1)`, clusterSource, []string{set(c)})
		h.workload(t, "api", "Deployment", "", "payments", "api", nil)
		h.brought(t, "api")
		h.poll(t)
		if r := h.report(t, viewsAssets, health.Ask{AssetID: "api"}); r.State != health.StateNotRead || len(c.calls) != 0 {
			t.Errorf("%s: %d reads, %+v", name, len(c.calls), r)
		}
	}
}

// Only an answer that is a list says that what it lacks is over.
func TestHealthEndsNothingForAnAnswerWithoutAList(t *testing.T) {
	for _, says := range []string{`{}`, `null`, `{"unhealthy": null}`, `{"total": 3, "untrusted": true}`, `{"unhealthy": [], "total": 3}`} {
		h, c := newClusterHarness(t, nil, "list_unhealthy")
		h.workload(t, "api", "Deployment", "", "payments", "api", nil)
		h.brought(t, "api")
		c.says = `{"unhealthy": [{"kind": "deployment", "namespace": "payments", "name": "api", "condition": "crash_looping"}]}`
		h.poll(t)
		c.says = says
		h.poll(t)
		if r := h.report(t, viewsAssets, health.Ask{AssetID: "api", Ended: true}); r.Total != 1 || r.Statements[0].EndedAt != nil {
			t.Errorf("%s ends nothing: %+v", says, r.Statements)
		}
	}
}

// Read with other settings, such as fewer namespaces or another cluster, a source no longer says anything of what it said before.
func TestHealthTakesNothingForOverBecauseTheSettingsChanged(t *testing.T) {
	h, c := newClusterHarness(t, nil, "list_unhealthy")
	h.workload(t, "api", "Deployment", "", "payments", "api", nil)
	h.workload(t, "web", "Deployment", "", "shop", "web", nil)
	h.brought(t, "api", "web")
	api := `{"kind": "deployment", "namespace": "payments", "name": "api", "condition": "crash_looping"}`
	web := `{"kind": "deployment", "namespace": "shop", "name": "web", "condition": "crash_looping"}`
	c.says = `{"unhealthy": [` + api + `,` + web + `]}`
	h.poll(t)
	first := h.clock
	h.exec(t, `UPDATE ingestion_schedules SET config = '{"tools": {"namespaces": ["shop"]}}' WHERE name = $1`, clusterSource)
	c.says = `{"unhealthy": [` + web + `]}`
	h.poll(t)
	if r := h.report(t, operator, health.Ask{Ended: true}); r.Total != 1 || r.Statements[0].AssetID != "web" || !r.Statements[0].Since.Equal(first) {
		t.Errorf("what isn't read any more is forgotten, and the rest goes on: %+v", r.Statements)
	}
	c.says = `{"unhealthy": []}`
	h.poll(t)
	if r := h.report(t, operator, health.Ask{Ended: true}); r.Total != 1 || r.Statements[0].State != health.StateEnded {
		t.Errorf("with the same settings what is gone is no longer reported: %+v", r.Statements)
	}
}

// Nothing of a cluster is read while everything is stopped, nor kept once its pipeline is deleted.
func TestHealthOfAClusterThatIsStoppedOrDeleted(t *testing.T) {
	h, c := newClusterHarness(t, nil, "list_unhealthy")
	h.workload(t, "api", "Deployment", "", "payments", "api", nil)
	h.brought(t, "api")
	c.says = `{"unhealthy": [{"kind": "deployment", "namespace": "payments", "name": "api", "condition": "crash_looping"}]}`
	h.poll(t)
	if _, err := h.actions.Pause(t.Context(), h.admin.Principal, "something is wrong"); err != nil {
		t.Fatal(err)
	}
	c.says = `{"unhealthy": []}`
	for range 5 {
		h.poll(t)
	}
	if r := h.report(t, viewsAssets, health.Ask{AssetID: "api"}); len(c.calls) != 1 || r.State != health.StateNotKnown || r.Total != 1 {
		t.Errorf("%d reads, and what was wrong is not known: %+v", len(c.calls), r)
	}
	h.exec(t, `DELETE FROM ingestion_schedules WHERE name = $1`, clusterSource)
	h.poll(t)
	if r := h.report(t, operator, health.Ask{Ended: true}); r.State != health.StateNotRead || r.Total != 0 {
		t.Errorf("a deleted pipeline says nothing: %+v", r)
	}
}

// A thing whose reason changes is still the same thing said, since when it began.
func TestHealthOfAReasonThatChangesHasNotEnded(t *testing.T) {
	h, c := newClusterHarness(t, nil, "list_unhealthy")
	h.workload(t, "api", "Deployment", "", "payments", "api", nil)
	h.brought(t, "api")
	say := func(condition, reason, message string) {
		c.says = `{"unhealthy": [{"kind": "deployment", "namespace": "payments", "name": "api", "condition": "` + condition + `", "reason": "` + reason + `", "message": "` + message + `"}], "total": 1}`
		h.poll(t)
	}
	var first time.Time
	for _, tc := range []struct{ code, reason, message, told string }{
		{health.CodeUnschedulable, "Unschedulable", "0/1 nodes are available: 1 Insufficient memory.", "0/1 nodes are available: 1 Insufficient memory."},
		{health.CodeUnschedulable, "Unschedulable", "0/2 nodes are available: 2 Insufficient memory.", "0/2 nodes are available: 2 Insufficient memory."},
		{health.CodeUnschedulable, "Unschedulable", "", "Unschedulable"},
	} {
		say(tc.code, tc.reason, tc.message)
		if first.IsZero() {
			first = h.clock
		}
		r := h.report(t, operator, health.Ask{Ended: true})
		if r.State != health.StateWrong || r.Total != 1 || r.Statements[0].Code != tc.code || r.Statements[0].Quote != tc.told || r.Statements[0].EndedAt != nil || !r.Statements[0].Since.Equal(first) {
			t.Errorf("%q is one thing said since the first read: %+v", tc.told, r.Statements)
		}
	}
	for _, code := range []string{health.CodeConfigError, health.CodeNotStarting} {
		say(code, "Waiting", "")
		if r := h.report(t, viewsAssets, health.Ask{AssetID: "api"}); r.State != health.StateWrong || r.Total != 1 || r.Statements[0].Code != code {
			t.Errorf("Marmot knows the word %s: %+v", code, r.Statements)
		}
	}
}
