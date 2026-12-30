//go:build e2e

package plugintools

import (
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/fakes/model"
	"github.com/marmotdata/marmot/test/e2e/harness"
)

var k3s = &harness.Fixture{Dir: filepath.Join(harness.Root(), "suites", "plugin-tools", "cluster"), Project: harness.ProjectName("suite-plugin-tools-k3s")}

// cluster is a pipeline of the kubernetes plugin on a k3s in a container, which the plugin reaches as the account charts/marmot-kubernetes-tools makes.
type cluster struct {
	bin, plugins string
	env          []string
	// runs holds the runner's lock and waits is where people are.
	runs, waits *server
	admin       *harness.Client
	alice       *harness.Person
	// keeper is the model of the agent alice runs by hand, and watcher that of the one the cluster starts.
	keeper, watcher *model.Model
	pipeline        *harness.Pipeline
	scaler, watch   string
	changed         int
}

const (
	kubernetesPipeline = "homelab"
	runnerAccount      = "marmot-runner"
)

// TestKubernetes takes a real plugin's tools from what an agent asks for to a changed cluster and back, with approvals, a plan someone overtook and a namespace the settings leave out. Meanwhile an unhealthy workload starts an agent, once, on two servers, and still once after the server that watched the cluster is killed.
//
// The cluster is a container of the test's own. kubectl runs inside it, and TestMain sets KUBECONFIG to a file with no cluster in it for everything the tests start, so nothing here can reach one the developer uses.
func TestKubernetes(t *testing.T) {
	t.Parallel()
	c := openCluster(t)
	for _, step := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"the pipeline runs as the same account", c.catalogued},
		{"an agent's scaling is planned, approved, run and undone", c.scaleAndUndo},
		{"a plan somebody overtook runs nothing", c.overtaken},
		{"a namespace the settings leave out is refused", c.outOfReach},
		{"an unhealthy workload starts an agent once, whichever server watches", c.unhealthy},
		{"what the cluster says is wrong is told while it holds", c.wrong},
		{"the records hold", c.records},
	} {
		if !t.Run(step.name, step.run) {
			return
		}
	}
}

func openCluster(t *testing.T) *cluster {
	target := harness.LoadTarget(t)
	harness.RequireLocal(t, target)
	dir := t.TempDir()
	chart := toolsChart(t, "shop", "ops")
	fx.Up(t)
	k3s.Up(t)
	kubectl(t, k3s.File(t, "seed.yaml"), "apply", "-f", "-")
	kubectl(t, chart, "apply", "-f", "-")
	harness.Until(t, time.Minute, "the runner's account having its access", func() bool {
		for _, ns := range []string{"shop", "ops"} {
			if can(t, "patch", "deployments", ns) != "yes" || can(t, "watch", "pods", ns) != "yes" {
				return false
			}
		}
		return true
	})
	host := "https://127.0.0.1:" + k3s.Port(t, "k3s", 6443)
	requireLoopback(t, host)

	c := &cluster{bin: target.Bin, plugins: filepath.Join(dir, "plugins")}
	if err := os.Mkdir(c.plugins, 0o755); err != nil {
		t.Fatal(err)
	}
	buildIn(t, filepath.Join(harness.Root(), "..", "..", "plugins", "kubernetes"), filepath.Join(c.plugins, "marmot-plugin-kubernetes"))
	fx.Exec(t, "db", nil, "createdb", "-U", "marmot", "kubernetes")
	c.env = append(settings("127.0.0.1", fx.Port(t, "db", 5432), "kubernetes", newKey(t)), "MARMOT_PLUGINS_DIR="+c.plugins)
	c.runs, c.waits = newServer(t, "first", dir, c.env), newServer(t, "second", dir, c.env)
	c.runs.start(t, c.bin)
	c.waits.start(t, c.bin)

	c.admin = signInFirstAdmin(t, c.waits.url)
	models := model.Start(t)
	c.keeper, c.watcher = models.Model("talker"), models.Model("watcher")
	connect(t, c.admin, models.URL)
	watcher := connectModel(t, c.admin, models.URL, "watcher")

	c.pipeline = c.admin.CreatePipeline(t, kubernetesPipeline, "kubernetes", map[string]any{
		"host": host, "ca_certificate": k3s.Exec(t, "k3s", nil, "cat", "/var/lib/rancher/k3s/server/tls/server-ca.crt"),
		"token":      strings.TrimSpace(kubectl(t, nil, "-n", "marmot", "create", "token", runnerAccount, "--duration=2h")),
		"namespaces": []string{"shop", "ops"},
		"tools":      map[string]any{"namespaces": []string{"shop", "ops"}},
	})
	c.admin.JSON(t, http.MethodPut, "/api/v1/pipeline-tools/"+c.pipeline.ID, map[string]any{
		"tools": []string{"workload_status", "scale", "list_unhealthy"},
		// shop is left out, since its workloads are as unhealthy as any here.
		"triggers": map[string]any{"workload_unhealthy": map[string]any{"params": map[string]any{"namespaces": []string{"ops"}, "for_minutes": 1}}},
	}, http.StatusOK, nil)
	serving(t, c.admin, c.pipeline.ID, "workload_status", "scale")
	if stateOf(t, c.waits, c.admin).Status == "leading" {
		c.runs, c.waits = c.waits, c.runs
		c.admin = on(t, c.waits, c.admin)
	}
	// Made through the server that stays up, since the test kills the other and she is deleted where she was made.
	c.alice = c.admin.NewPerson(t, "alice", "user", "analyst")
	// Saved now rather than before, since an agent whose tools are off is saved paused.
	c.scaler = c.save(t, "Shop keeper", map[string]any{"type": "manual"}, "", "workload_status", "scale")
	c.watch = c.save(t, "Ops watcher", map[string]any{"type": "event", "on": map[string]any{
		"source_kind": "plugin", "plugin": "kubernetes", "events": []string{"workload_unhealthy"}, "sources": []string{kubernetesPipeline},
	}}, watcher, "workload_status")
	// It takes a minute and a half to be reported, so it starts to be unhealthy now.
	c.breakWorkload(t, "importer")
	return c
}

// toolsChart renders the chart an administrator installs for the runner, which asks nothing of a cluster.
func toolsChart(t *testing.T, namespaces ...string) []byte {
	t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skipf("%s helm is not installed: %v", harness.InfraPrefix, err)
	}
	cmd := exec.Command(helm, "template", "marmot-tools", filepath.Join(harness.Root(), "..", "..", "charts", "marmot-kubernetes-tools"),
		"--namespace", "marmot", "--set", "serviceAccount.name="+runnerAccount, "--set", "discovery.enabled=true", "--set", "namespaces={"+strings.Join(namespaces, ",")+"}")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("rendering the tools chart: %v", err)
	}
	return out
}

func requireLoopback(t *testing.T, address string) {
	t.Helper()
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	if ip := net.ParseIP(u.Hostname()); ip == nil || !ip.IsLoopback() {
		t.Fatalf("the cluster is at %s, which is not this machine: this test changes workloads and refuses to run", address)
	}
}

// kubectl runs as the administrator of the test's cluster, inside its container.
func kubectl(t *testing.T, stdin []byte, args ...string) string {
	t.Helper()
	return k3s.Exec(t, "k3s", stdin, append([]string{"kubectl", "--kubeconfig=/etc/rancher/k3s/k3s.yaml"}, args...)...)
}

// can says whether the runner's account may do something. kubectl fails when it may not, which is an answer here.
func can(t *testing.T, verb, resource, namespace string) string {
	t.Helper()
	return strings.TrimSpace(k3s.Exec(t, "k3s", nil, "sh", "-c", fmt.Sprintf(
		"kubectl --kubeconfig=/etc/rancher/k3s/k3s.yaml auth can-i %s %s -n %s --as=system:serviceaccount:marmot:%s || true", verb, resource, namespace, runnerAccount)))
}

// breakWorkload makes a deployment in ops that stays without its one replica, and has the watching agent's model ready to look at it once.
func (c *cluster) breakWorkload(t *testing.T, name string) {
	t.Helper()
	look, end := statusOf("ops", name), ended("I looked at it.")
	c.watcher.Script(model.Use(look.Tool, look.Input), model.Use(end.Tool, end.Input))
	kubectl(t, nil, "-n", "ops", "create", "deployment", name, "--image=nginx:1.27")
}

// save saves an agent for alice that may use the tools named.
func (c *cluster) save(t *testing.T, name string, trigger map[string]any, model string, tools ...string) string {
	t.Helper()
	bindings := []map[string]any{}
	for _, tool := range tools {
		bindings = append(bindings, map[string]any{"source": kubernetesPipeline, "action": tool})
	}
	in := map[string]any{"name": name, "prompt": "Keep the workloads right.", "trigger": trigger, "actions": bindings}
	if model != "" {
		in["model_connection_id"] = model
	}
	var a struct {
		ID string `json:"id"`
	}
	c.alice.JSON(t, http.MethodPost, "/api/v1/tasks", in, http.StatusCreated, &a)
	return a.ID
}

func statusOf(namespace, name string) model.Call {
	return model.Call{Tool: "observe", Input: map[string]any{"source": kubernetesPipeline, "action": "workload_status", "params": map[string]any{"kind": "deployment", "namespace": namespace, "name": name}}}
}

func ended(summary string) model.Call {
	return model.Call{Tool: "submit_result", Input: map[string]any{"outcome": "completed", "summary": summary}}
}

// askToScale runs alice's agent, which looks at web in shop and asks to scale a deployment. It returns the run and what the model was told when it asked.
func (c *cluster) askToScale(t *testing.T, namespace, name string, replicas int) (run, told string) {
	t.Helper()
	for _, call := range []model.Call{
		statusOf("shop", "web"),
		{Tool: "propose_action", Input: map[string]any{
			"source": kubernetesPipeline, "action": "scale", "reason": "The shop is busy.", "evidence": []string{"o1"},
			"params": map[string]any{"kind": "deployment", "namespace": namespace, "name": name, "replicas": replicas},
		}},
		ended("I asked for the change."),
	} {
		c.keeper.Script(model.Use(call.Tool, call.Input))
	}
	before := len(c.keeper.Sent())
	run = runAgent(t, c.alice.Client, c.scaler)
	sent := c.keeper.Sent()[before:]
	if len(sent) != 3 || !strings.Contains(sent[1].Told(), `"web"`) {
		t.Fatalf("the agent did not read the workload: %d requests", len(sent))
	}
	return run, sent[2].Told()
}

type deployment struct {
	Metadata struct {
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	Spec struct {
		Replicas int `json:"replicas"`
	} `json:"spec"`
}

func read(t *testing.T, namespace, name string) deployment {
	t.Helper()
	var d deployment
	if err := json.Unmarshal([]byte(kubectl(t, nil, "-n", namespace, "get", "deployment", name, "-o", "json")), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func wantReplicas(t *testing.T, namespace, name string, want int, when string) deployment {
	t.Helper()
	d := read(t, namespace, name)
	if d.Spec.Replicas != want {
		t.Fatalf("%s: %s/%s has %d replicas, want %d", when, namespace, name, d.Spec.Replicas, want)
	}
	return d
}

// planned checks that a plan shows the replicas before and after.
func planned(t *testing.T, p change, before, after int) {
	t.Helper()
	var was, will deployment
	if err := json.Unmarshal(p.Plan.Before, &was); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(p.Plan.After, &will); err != nil {
		t.Fatal(err)
	}
	if was.Spec.Replicas != before || will.Spec.Replicas != after || len(p.Plan.Warnings) != 0 || p.Target != "deployment/shop/web" {
		t.Fatalf("the plan for %s goes from %s to %s with warnings %q, want web in shop from %d to %d replicas", p.Target, p.Plan.Before, p.Plan.After, p.Plan.Warnings, before, after)
	}
}

func (c *cluster) catalogued(t *testing.T) {
	harness.RequireSucceeded(t, c.admin.RunPipeline(t, c.pipeline.ID, 2*time.Minute))
	got := c.admin.Do(t, http.MethodGet, "/api/v1/assets/search"+harness.Q("q", "web", "limit", "10"), nil)
	if !strings.Contains(string(got.Body), "shop-web") {
		t.Errorf("web in shop is not in the catalog: %s", got.Body)
	}
}

func (c *cluster) scaleAndUndo(t *testing.T) {
	run, _ := c.askToScale(t, "shop", "web", 4)
	p := asked(t, c.admin, run, "scale")
	planned(t, p, 2, 4)
	if d := wantReplicas(t, "shop", "web", 2, "before anyone approved"); d.Metadata.Annotations["marmot.io/origin"] != "" {
		t.Fatalf("the plan left a mark on the cluster: %v", d.Metadata.Annotations)
	}
	// Pods come and go between a plan and its approval, all the more on a workload in trouble. That is in the status, and nothing the plan showed.
	kubectl(t, nil, "-n", "shop", "patch", "deployment", "web", "--subresource=status", "--type=merge", "-p", `{"status":{"conditions":[{"type":"Progressing","status":"True","reason":"ReplicaSetUpdated"}]}}`)
	succeeded(t, approve(t, c.admin, p, ""))
	d := wantReplicas(t, "shop", "web", 4, "after the approval")
	if got := d.Metadata.Annotations; got["marmot.io/origin"] != "task_run:"+run || got["marmot.io/actor"] != "user:alice" {
		t.Errorf("the deployment does not say who changed it: %v", got)
	}

	var undo change
	c.admin.JSON(t, http.MethodPost, "/api/v1/actions/"+p.ID+"/undo", nil, http.StatusCreated, &undo)
	planned(t, undo, 4, 2)
	wantReplicas(t, "shop", "web", 4, "before the undo was approved")
	succeeded(t, approve(t, c.admin, undo, ""))
	wantReplicas(t, "shop", "web", 2, "after the undo")
	if now := look(t, c.admin, p.ID); now.Status != "undone" {
		t.Errorf("the change is %s after its undo", now.Status)
	}
	c.changed += 2

	var events struct {
		Entries []struct {
			Kind string `json:"kind"`
		} `json:"events"`
	}
	r := c.admin.Do(t, http.MethodGet, "/api/v1/actions/"+p.ID+"/events", nil)
	r.Decode(t, &events)
	var kinds []string
	for _, e := range events.Entries {
		kinds = append(kinds, e.Kind)
	}
	if want := []string{"proposed", "approval_opened", "approved", "executing", "succeeded", "undone"}; !slices.Equal(kinds, want) {
		t.Errorf("the change log has %v for the change, want %v: %s", kinds, want, r.Body)
	}
}

func (c *cluster) overtaken(t *testing.T) {
	run, _ := c.askToScale(t, "shop", "web", 6)
	p := asked(t, c.admin, run, "scale")
	kubectl(t, nil, "-n", "shop", "scale", "deployment", "web", "--replicas=3")
	got := approve(t, c.admin, p, "")
	if got.Status != "stale" || !got.Can.Replan.Allowed {
		t.Fatalf("a change planned from 2 replicas on a deployment with 3: %+v", got)
	}
	wantReplicas(t, "shop", "web", 3, "after a plan somebody overtook")

	var again change
	c.admin.JSON(t, http.MethodPost, "/api/v1/actions/"+p.ID+"/replan", nil, http.StatusOK, &again)
	planned(t, again, 3, 6)
	succeeded(t, approve(t, c.admin, again, ""))
	wantReplicas(t, "shop", "web", 6, "after the new plan was approved")
	c.changed++
}

func (c *cluster) outOfReach(t *testing.T) {
	run, told := c.askToScale(t, "payments", "ledger", 0)
	// The plugin refuses by its own setting, before the cluster has to.
	for _, part := range []string{`namespace "payments"`, "tools.namespaces"} {
		if !strings.Contains(told, part) {
			t.Errorf("the agent was told %q, want %q in it", told, part)
		}
	}
	var list struct {
		Actions []change `json:"actions"`
	}
	c.admin.JSON(t, http.MethodGet, "/api/v1/actions"+harness.Q("limit", "100"), nil, http.StatusOK, &list)
	for _, one := range list.Actions {
		if one.Origin == "task_run:"+run && one.Status != "refused" {
			t.Errorf("a change outside the settings is %s", one.Status)
		}
	}
	wantReplicas(t, "payments", "ledger", 2, "after a refusal")
}

type eventRun struct {
	ID         string     `json:"id"`
	Status     string     `json:"status"`
	Trigger    string     `json:"trigger"`
	Error      string     `json:"error"`
	FinishedAt *time.Time `json:"finished_at"`
	Detail     struct {
		Alerts []struct {
			Target struct {
				Namespace string `json:"namespace"`
				Name      string `json:"name"`
			} `json:"target"`
		} `json:"alerts"`
	} `json:"trigger_detail"`
}

// started waits until the watching agent has had want runs, all ended, and returns the workloads they were started for, oldest first.
func (c *cluster) started(t *testing.T, want int) []string {
	t.Helper()
	var runs []eventRun
	harness.Until(t, 4*time.Minute, fmt.Sprintf("the watching agent having run %d times", want), func() bool {
		var list struct {
			Runs []eventRun `json:"runs"`
		}
		c.alice.JSON(t, http.MethodGet, "/api/v1/tasks/"+c.watch+"/runs", nil, http.StatusOK, &list)
		runs = list.Runs
		return len(runs) >= want && !slices.ContainsFunc(runs, func(r eventRun) bool { return r.FinishedAt == nil })
	})
	var out []string
	for _, r := range slices.Backward(runs) {
		c.alice.JSON(t, http.MethodGet, "/api/v1/task-runs/"+r.ID, nil, http.StatusOK, &r)
		if r.Status != "succeeded" {
			t.Errorf("a run the cluster started ended %s: %s", r.Status, r.Error)
		}
		names := map[string]bool{}
		for _, a := range r.Detail.Alerts {
			names[a.Target.Namespace+"/"+a.Target.Name] = true
		}
		out = append(out, strings.Join(slices.Sorted(maps.Keys(names)), " "))
	}
	return out
}

func (c *cluster) unhealthy(t *testing.T) {
	if got := c.started(t, 1); !slices.Equal(got, []string{"ops/importer"}) {
		t.Fatalf("the watching agent was started for %q", got)
	}
	killed := time.Now()
	c.runs.kill(t)
	harness.Until(t, time.Minute, "the other server running the tools", func() bool {
		now := stateOf(t, c.waits, c.admin)
		return now.Status == "leading" && now.Healthy
	})
	t.Logf("the other server took over after %s", time.Since(killed).Round(100*time.Millisecond))
	serving(t, c.admin, c.pipeline.ID, "workload_status", "scale")
	// The new watch knows nothing of the old one's reports, so it reports importer again no later than this one, which became unhealthy after it.
	c.breakWorkload(t, "exporter")
	if got := c.started(t, 2); !slices.Equal(got, []string{"ops/importer", "ops/exporter"}) {
		t.Fatalf("the watching agent was started for %q", got)
	}
	sent := c.watcher.Sent()
	if len(sent) != 4 {
		t.Fatalf("the watching agent's model had %d requests, want two for each run", len(sent))
	}
	for i, name := range []string{"importer", "exporter"} {
		if !strings.Contains(sent[2*i].Everything(), name) || !strings.Contains(sent[2*i+1].Told(), `"`+name+`"`) {
			t.Errorf("the agent was not told of %s, or could not look at it", name)
		}
	}
}

// wrong has a deployment miss its deadline and then get what it asked for. Nodes stay unread, since the chart's role doesn't grant them.
func (c *cluster) wrong(t *testing.T) {
	type statement struct {
		Code       string     `json:"code"`
		State      string     `json:"state"`
		Name       string     `json:"name"`
		Since      time.Time  `json:"since"`
		SinceKnown bool       `json:"since_known"`
		EndedAt    *time.Time `json:"ended_at"`
	}
	var report struct {
		State      string      `json:"state"`
		Statements []statement `json:"statements"`
		Sources    []struct {
			Source  string   `json:"source"`
			State   string   `json:"state"`
			NotRead []string `json:"not_read"`
		} `json:"sources"`
	}
	kubectl(t, []byte(`{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": "stalled", "namespace": "shop"}, "spec": {"progressDeadlineSeconds": 2,
		"selector": {"matchLabels": {"app": "stalled"}}, "template": {"metadata": {"labels": {"app": "stalled"}}, "spec": {"containers": [{"name": "app", "image": "nginx:1.27"}]}}}}`), "apply", "-f", "-")
	harness.RequireSucceeded(t, c.admin.RunPipeline(t, c.pipeline.ID, 2*time.Minute))
	var found struct {
		Assets []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"assets"`
	}
	c.admin.JSON(t, http.MethodGet, "/api/v1/assets/search"+harness.Q("q", "stalled", "limit", "10"), nil, http.StatusOK, &found)
	i := slices.IndexFunc(found.Assets, func(a struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}) bool {
		return a.Name == "shop/stalled"
	})
	if i < 0 {
		t.Fatalf("stalled is not in the catalog: %+v", found.Assets)
	}
	told := func(state string) func() bool {
		return func() bool {
			report.State, report.Statements, report.Sources = "", nil, nil
			c.admin.JSON(t, http.MethodGet, "/api/v1/health-statements"+harness.Q("asset_id", found.Assets[i].ID, "ended", "true"), nil, http.StatusOK, &report)
			return report.State == state
		}
	}
	harness.Until(t, 3*time.Minute, "the deployment being told as wrong", told("wrong"))
	if len(report.Statements) != 1 || report.Statements[0].Code != "rollout_stuck" || report.Statements[0].Name != "deployment shop/stalled" || !report.Statements[0].SinceKnown || report.Statements[0].EndedAt != nil {
		t.Fatalf("the cluster says that a rollout is stuck, and Marmot %+v", report.Statements)
	}
	for _, src := range report.Sources {
		if src.Source == kubernetesPipeline && (src.State != "read" || !slices.Equal(src.NotRead, []string{"nodes"})) {
			t.Errorf("the account may not list nodes, and the source says %+v", src)
		}
	}
	kubectl(t, nil, "-n", "shop", "scale", "deployment", "stalled", "--replicas=0")
	harness.Until(t, 3*time.Minute, "the deployment no longer being reported", told("nothing_reported"))
	if len(report.Statements) != 1 || report.Statements[0].State != "ended" || report.Statements[0].EndedAt == nil {
		t.Errorf("what is no longer reported is told as ended: %+v", report.Statements)
	}
}

func (c *cluster) records(t *testing.T) {
	verifyRecords(t, c.bin, c.plugins, c.env, c.admin, c.waits)

	changes, reports := 0, map[string]int{}
	files, err := filepath.Glob(filepath.Join(c.plugins, "audit", "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(raw)) {
			var e struct {
				Event       string `json:"event"`
				Tool        string `json:"tool"`
				Target      string `json:"target"`
				Error       string `json:"error"`
				Fingerprint string `json:"fingerprint"`
			}
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				t.Fatal(err)
			}
			switch {
			case e.Event == "tool_execute" && e.Tool == "scale" && e.Target == "deployment/shop/web" && e.Error == "":
				changes++
			case e.Event == "trigger":
				reports[e.Fingerprint]++
			}
		}
	}
	if changes != c.changed {
		t.Errorf("the audit log has %d changes to web, want %d", changes, c.changed)
	}
	// Both servers reported importer, so its one run was Marmot's doing and not for want of a second report.
	if got := slices.Sorted(maps.Values(reports)); !slices.Equal(got, []int{1, 2}) {
		t.Errorf("the unhealthy workloads were reported %v times, want one of them once and the other by both servers", got)
	}
}
