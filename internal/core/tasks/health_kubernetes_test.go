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

	// The right to nodes is taken away: nothing is said of them, neither that they are wrong nor that it is over
	c.says = `{"unhealthy": [` + api + `], "not_read": ["nodes", "anything"]}`
	h.poll(t)
	r := h.report(t, operator, health.Ask{Ended: true})
	if r.Total != 1 || r.Statements[0].AssetID != "api" {
		t.Errorf("only what is read is told: %+v", r.Statements)
	}
	for _, src := range r.Sources {
		if src.Source == clusterSource && (src.State != health.StateRead || len(src.NotRead) != 1 || src.NotRead[0] != health.Nodes) {
			t.Errorf("the source says that nodes aren't read: %+v", src)
		}
	}

	c.says = `{"unhealthy": [], "truncated": true}`
	h.poll(t)
	if r := h.report(t, operator, health.Ask{Ended: true}); r.Total != 1 || r.Statements[0].EndedAt != nil {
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
