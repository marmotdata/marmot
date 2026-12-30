//go:build e2e

package plugintools

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/fakes/model"
	"github.com/marmotdata/marmot/test/e2e/harness"
)

// graf is the Grafana that trusts TestIdentity's Marmot.
var graf = &harness.Fixture{Dir: filepath.Join(harness.Root(), "suites", "plugin-tools", "grafana"), Project: harness.ProjectName("suite-plugin-tools-grafana")}

// watched is what the subtests of TestIdentity share.
type watched struct {
	srv     *server
	plugins string
	// admin asks in chat and over MCP. alice is another, whose reads are counted apart.
	admin *harness.Client
	alice *harness.Person
	// reader is a service account that may view and use tools, and nothing else.
	reader  *harness.Client
	model   *model.Model
	grafana string
	// signsIn signs in with Marmot's identity, stored with a token of a Grafana service account.
	signsIn, stored *harness.Pipeline
}

var reads = []string{"list_datasources", "query_metrics", "query_logs", "list_alerts"}

// TestIdentity has a pipeline sign in to a real Grafana with Marmot's identity and uses its tools in chat, over MCP and from an agent.
func TestIdentity(t *testing.T) {
	t.Parallel()
	w := openGrafana(t)
	for _, step := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"every read answers the same in chat and over MCP", w.sameAnswers},
		{"a service account that may only view and use tools finds its way", w.findsItsWay},
		{"an agent reads", w.agentReads},
		{"calls at once", w.atOnce},
		{"events stay off and say why", w.noEvents},
		{"a token beside the identity", w.twoSignIns},
		{"a runner that was killed", w.killedRunner},
		{"a pipeline changed since a change was asked for", w.changedPipeline},
		{"a renamed pipeline", w.renamedPipeline},
		{"a Grafana that refuses the token", w.refusedToken},
		{"no token is written anywhere", w.noTokenAnywhere},
	} {
		if !t.Run(step.name, step.run) {
			return
		}
	}
}

func openGrafana(t *testing.T) *watched {
	target := harness.LoadTarget(t)
	harness.RequireLocal(t, target)
	fx.Up(t)
	fx.Exec(t, "db", nil, "createdb", "-U", "marmot", "identity")
	dir := t.TempDir()
	w := &watched{plugins: filepath.Join(dir, "plugins"), grafana: "http://127.0.0.1:" + reach(t, graf, "grafana", "3000")}
	if err := os.Mkdir(w.plugins, 0o755); err != nil {
		t.Fatal(err)
	}
	buildIn(t, filepath.Join(harness.Root(), "..", "..", "plugins", "grafana"), filepath.Join(w.plugins, "marmot-plugin-grafana"))
	env := append(settings("127.0.0.1", fx.Port(t, "db", 5432), "identity", newKey(t)), "MARMOT_PLUGINS_DIR="+w.plugins)
	w.srv = newServer(t, "identity", dir, env)
	w.srv.start(t, target.Bin)
	w.admin = signInFirstAdmin(t, w.srv.url)

	// Grafana reads the keys when it starts.
	keys := w.admin.Do(t, http.MethodGet, "/.well-known/jwks.json", nil)
	if keys.Status != http.StatusOK || !strings.Contains(string(keys.Body), `"kid"`) {
		t.Fatalf("Marmot's keys: %d %s", keys.Status, keys.Body)
	}
	file := filepath.Join(dir, "jwks.json")
	if err := os.WriteFile(file, keys.Body, 0o644); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"E2E_MARMOT_KEYS": file, "E2E_MARMOT_ISSUER": w.srv.url, "E2E_GRAFANA_ORIGIN": w.grafana} {
		if err := os.Setenv(k, v); err != nil {
			t.Fatal(err)
		}
	}
	graf.Up(t)
	w.seed(t)

	w.alice = w.admin.NewPerson(t, "alice", "admin")
	w.reader = viewer(t, w.admin)
	models := model.Start(t)
	w.model = models.Model("talker")
	connect(t, w.admin, models.URL)

	var account struct {
		ID int64 `json:"id"`
	}
	var token struct {
		Key string `json:"key"`
	}
	w.api(t, http.MethodPost, "/api/serviceaccounts", `{"name":"marmot","role":"Viewer"}`, &account)
	w.api(t, http.MethodPost, fmt.Sprintf("/api/serviceaccounts/%d/tokens", account.ID), `{"name":"marmot"}`, &token)
	w.signsIn = w.admin.CreatePipeline(t, "metrics", "grafana", map[string]any{"host": w.grafana, "audience": w.grafana, "tools": map[string]any{"folders": []string{"shop"}}})
	w.stored = w.admin.CreatePipeline(t, "metrics-stored", "grafana", map[string]any{"host": w.grafana, "api_key": token.Key})
	switchTools(t, w.admin, w.signsIn.ID, append([]string{"silence_alert"}, reads...)...)
	switchTools(t, w.admin, w.stored.ID, reads...)
	serving(t, w.admin, w.signsIn.ID, append([]string{"silence_alert"}, reads...)...)
	serving(t, w.admin, w.stored.ID, reads...)
	return w
}

// reach listens on a port of this machine and hands each connection to one of a container's, whose network has no way here.
func reach(t *testing.T, f *harness.Fixture, service, port string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				cmd := exec.Command("docker", "compose", "-p", f.Project, "-f", filepath.Join(f.Dir, "compose.yml"), "exec", "-T", service, "nc", "127.0.0.1", port)
				in, err := cmd.StdinPipe()
				if err != nil {
					return
				}
				cmd.Stdout = conn
				if cmd.Start() != nil {
					return
				}
				go func() { _, _ = io.Copy(in, conn); _ = in.Close(); _ = cmd.Process.Kill() }()
				_ = cmd.Wait()
			}()
		}
	}()
	_, p, _ := net.SplitHostPort(l.Addr().String())
	return p
}

// call sends a request to Grafana as its admin.
func (w *watched) call(t *testing.T, method, path, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, w.grafana+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("admin", "admin")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

func (w *watched) api(t *testing.T, method, path, body string, out any) {
	t.Helper()
	status, raw := w.call(t, method, path, body)
	if status >= 300 {
		t.Fatalf("%s %s: %d %s", method, path, status, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s %s: %v: %s", method, path, err, raw)
		}
	}
}

// seed gives Grafana its data sources, a rule that always fires and 200 log lines.
func (w *watched) seed(t *testing.T) {
	t.Helper()
	w.api(t, http.MethodPost, "/api/datasources", `{"uid":"prom","name":"Metrics","type":"prometheus","access":"proxy","url":"http://prometheus:9090","isDefault":true}`, nil)
	w.api(t, http.MethodPost, "/api/datasources", `{"uid":"loki","name":"Logs","type":"loki","access":"proxy","url":"http://loki:3100"}`, nil)
	w.api(t, http.MethodPost, "/api/folders", `{"uid":"shop","title":"Shop"}`, nil)
	w.api(t, http.MethodPut, "/api/v1/provisioning/folder/shop/rule-groups/orders", `{"title":"orders","folderUid":"shop","interval":10,"rules":[{"uid":"orders-late","title":"Orders late","folderUID":"shop","ruleGroup":"orders","condition":"A","for":"0s","noDataState":"NoData","execErrState":"Error","labels":{"team":"shop"},"annotations":{"summary":"Orders wait"},"data":[{"refId":"A","relativeTimeRange":{"from":0,"to":0},"datasourceUid":"__expr__","model":{"refId":"A","type":"math","expression":"1 > 0"}}]}]}`, nil)

	now := time.Now().Add(-time.Minute).UnixNano()
	var lines []string
	for i := range 200 {
		lines = append(lines, fmt.Sprintf(`["%d","order %03d failed: %s"]`, now+int64(i), i, strings.Repeat("no stock ", 20)))
	}
	push := `{"streams":[{"stream":{"app":"orders"},"values":[` + strings.Join(lines, ",") + `]}]}`
	// Grafana passes no writes on, so its container sends them, once Loki takes some.
	graf.Exec(t, "grafana", []byte(push), "sh", "-c", `cat > /tmp/push.json; for i in $(seq 90); do wget -q -O - --header 'Content-Type: application/json' --post-file /tmp/push.json http://loki:3100/loki/api/v1/push && exit 0; sleep 1; done; exit 1`)
	harness.Until(t, 2*time.Minute, "Prometheus scraping, Loki answering and the alert firing", func() bool {
		_, up := w.call(t, http.MethodGet, "/api/datasources/proxy/uid/prom/api/v1/query?query=up", "")
		_, logs := w.call(t, http.MethodGet, "/api/datasources/proxy/uid/loki/loki/api/v1/query_range?query=%7Bapp%3D%22orders%22%7D", "")
		_, alerts := w.call(t, http.MethodGet, "/api/alertmanager/grafana/api/v2/alerts", "")
		return strings.Contains(string(up), `"1"]`) && strings.Contains(string(logs), "order 199") && strings.Contains(string(alerts), "Orders late")
	})
}

// viewer is a service account that connects with an API key, as somebody's own agent does.
func viewer(t *testing.T, admin *harness.Client) *harness.Client {
	t.Helper()
	var role, account struct {
		ID string `json:"id"`
	}
	var key struct {
		Key string `json:"key"`
	}
	admin.JSON(t, http.MethodPost, "/api/v1/roles", map[string]any{"name": "tool-reader", "description": "Views and uses tools", "permission_keys": []string{"assets:view", "glossary:view", "teams:view", "pages:view", "tool:use"}}, http.StatusOK, &role)
	made := admin.Do(t, http.MethodPost, "/api/v1/service-accounts", map[string]any{"name": "agents", "role_ids": []string{role.ID}})
	made.Decode(t, &account)
	made = admin.Do(t, http.MethodPost, "/api/v1/service-accounts/"+account.ID+"/api-keys", map[string]any{"name": "agents"})
	made.Decode(t, &key)
	if key.Key == "" {
		t.Fatalf("the service account got no key: %d %s", made.Status, made.Body)
	}
	c := harness.NewClientAt(t, admin.T.URL, "")
	c.T.APIKey = key.Key
	return c
}

// moment is a time as the answers of Marmot, Grafana, Prometheus and Loki write it.
var moment = regexp.MustCompile(`\d{4}-\d\d-\d\d[T ][0-9:.]+(Z|[+-]\d\d:\d\d)?|\b1[0-9]{9}(\.\d+)?\b`)

func still(s string) string { return moment.ReplaceAllString(s, "<time>") }

// inChat has c ask Ask Marmot, whose scripted model makes the one call, and returns what that model was told.
func (w *watched) inChat(t *testing.T, c *harness.Client, args map[string]any) string {
	t.Helper()
	before := len(w.model.Sent())
	w.model.Script(model.Use("run_action", args), model.Say("That is what it says."))
	if got := c.Do(t, http.MethodPost, "/api/v1/assistant/messages", map[string]string{"text": "What does Grafana say?"}); got.Status != http.StatusOK {
		t.Fatalf("the chat was answered %d %s", got.Status, got.Body)
	}
	sent := w.model.Sent()[before:]
	if len(sent) != 2 {
		t.Fatalf("the chat's model had %d requests, want 2", len(sent))
	}
	return sent[1].Told()
}

// sameAnswers makes every read in chat, over MCP as the same person and over MCP as a service account that may only view and use tools. A read that one of them can make and another cannot fails here, and so does one with other limits or another refusal.
func (w *watched) sameAnswers(t *testing.T) {
	for _, test := range []struct {
		name, tool string
		params     map[string]any
		refused    bool
		want       []string
	}{
		{"data sources", "list_datasources", nil, false, []string{`"prom"`, `"loki"`}},
		{"a metric", "query_metrics", map[string]any{"datasource": "prom", "query": "up"}, false, []string{"localhost:9090", `"1"`}},
		{"logs up to the limit", "query_logs", map[string]any{"datasource": "Logs", "query": `{app="orders"}`, "limit": 2}, false, []string{"order 199", "order 198"}},
		{"more logs than are shown", "query_logs", map[string]any{"datasource": "loki", "query": `{app="orders"}`}, false, []string{"order 199", "The answer was longer and is cut here"}},
		{"alerts", "list_alerts", nil, false, []string{"Orders late", "Orders wait"}},
		{"a query Prometheus refuses", "query_metrics", map[string]any{"datasource": "prom", "query": "up{"}, true, []string{"parse error"}},
		{"a range over the limit", "query_metrics", map[string]any{"datasource": "prom", "query": "up", "range_minutes": 3000}, true, []string{"max_range_hours"}},
		{"a parameter left out", "query_logs", map[string]any{"datasource": "loki"}, true, []string{"query"}},
		{"a tool that is off", "expire_silence", nil, true, []string{"switched off", "You can switch it on in its Tools tab."}},
	} {
		t.Run(test.name, func(t *testing.T) {
			args := map[string]any{"pipeline": w.signsIn.Name, "tool": test.tool}
			if test.params != nil {
				args["params"] = test.params
			}
			theirs := mcp(t, w.admin, "run_action", args)
			if theirs.failed != test.refused {
				t.Fatalf("over MCP, failed is %t: %s", theirs.failed, theirs.text)
			}
			for _, want := range test.want {
				if !strings.Contains(theirs.text, want) {
					t.Errorf("over MCP, no %q in: %s", want, theirs.text)
				}
			}
			// The person is an administrator, so what the service account is to ask one for, they are told they can do
			same := strings.Replace(theirs.text, " You can switch it on", " An administrator can switch it on", 1)
			if key := mcp(t, w.reader, "run_action", args); key.failed != theirs.failed || still(key.text) != still(same) {
				t.Errorf("a service account over MCP is told\n%s\nand a person\n%s", key.text, theirs.text)
			}
			if chat := w.inChat(t, w.admin, args); !strings.Contains(still(chat), strings.TrimSpace(still(theirs.text))) {
				t.Errorf("in chat the answer is\n%s\nand over MCP\n%s", chat, theirs.text)
			}
		})
	}
	for tool, args := range map[string]map[string]any{"find_actions": {"pipeline": w.signsIn.Name}, "describe_action": {"pipeline": w.signsIn.Name, "tool": "query_logs"}} {
		person, key := mcp(t, w.admin, tool, args), mcp(t, w.reader, tool, args)
		if person != key || person.failed || !strings.Contains(person.text, "query_logs") {
			t.Errorf("%s answers a service account\n%s\nand a person\n%s", tool, key.text, person.text)
		}
	}
	// The pipeline with a stored token is used as before.
	for _, tool := range []string{"list_datasources", "list_alerts"} {
		if got := mcp(t, w.alice.Client, "run_action", map[string]any{"pipeline": w.stored.Name, "tool": tool}); got.failed {
			t.Errorf("%s with a stored token: %s", tool, got.text)
		}
	}
	if users := w.users(t); !strings.Contains(users, "pipeline:metrics") || strings.Contains(users, "metrics-stored") {
		t.Errorf("Grafana's users: %s", users)
	}
}

// findsItsWay is told no pipeline's name: the service account finds it, though it may not see pipelines, and then reads.
func (w *watched) findsItsWay(t *testing.T) {
	if got := w.reader.Do(t, http.MethodGet, "/api/v1/ingestion/schedules", nil); got.Status != http.StatusForbidden {
		t.Fatalf("it may see pipelines: %d %s", got.Status, got.Body)
	}
	var found string
	list := mcp(t, w.reader, "find_actions", map[string]any{})
	for _, line := range strings.Split(list.text, "\n") {
		if name, ok := strings.CutPrefix(line, "- "); ok && name == w.signsIn.Name {
			found = name
		}
	}
	if list.failed || found == "" {
		t.Fatalf("find_actions does not name %s: %s", w.signsIn.Name, list.text)
	}
	for tool, read := range map[string]struct {
		params map[string]any
		want   string
	}{
		"query_metrics": {map[string]any{"datasource": "prom", "query": "up"}, "localhost:9090"},
		"query_logs":    {map[string]any{"datasource": "loki", "query": `{app="orders"}`, "limit": 1}, "order 199"},
	} {
		if got := mcp(t, w.reader, "run_action", map[string]any{"pipeline": found, "tool": tool, "params": read.params}); got.failed || !strings.Contains(got.text, read.want) {
			t.Errorf("%s: %s", tool, got.text)
		}
	}
}

func (w *watched) users(t *testing.T) string {
	t.Helper()
	_, raw := w.call(t, http.MethodGet, "/api/users", "")
	return string(raw)
}

func (w *watched) agentReads(t *testing.T) {
	var agent struct {
		ID string `json:"id"`
	}
	bindings := []map[string]any{}
	for _, tool := range reads {
		bindings = append(bindings, map[string]any{"source": w.signsIn.Name, "action": tool})
	}
	w.alice.JSON(t, http.MethodPost, "/api/v1/tasks", map[string]any{"name": "On call", "prompt": "Say what is wrong.", "trigger": map[string]string{"type": "manual"}, "actions": bindings}, http.StatusCreated, &agent)
	observe := func(tool string, params map[string]any) model.Step {
		return model.Use("observe", map[string]any{"source": w.signsIn.Name, "action": tool, "params": params})
	}
	w.model.Script(observe("list_alerts", map[string]any{}), observe("query_metrics", map[string]any{"datasource": "prom", "query": "up"}),
		observe("query_logs", map[string]any{"datasource": "loki", "query": `{app="orders"}`, "limit": 1}), observe("list_datasources", map[string]any{}),
		model.Use("submit_result", map[string]any{"outcome": "completed", "summary": "Orders wait."}))
	before := len(w.model.Sent())
	runAgent(t, w.alice.Client, agent.ID)
	sent := w.model.Sent()[before:]
	if len(sent) != 5 {
		t.Fatalf("the agent's model had %d requests, want 5", len(sent))
	}
	for i, want := range []string{"Orders late", "localhost:9090", "order 199", "loki"} {
		if told := sent[i+1].Told(); !strings.Contains(told, want) {
			t.Errorf("the agent was not told of %q: %s", want, told)
		}
	}
}

// read makes one read as alice.
func (w *watched) read(t *testing.T, pipeline string) said {
	t.Helper()
	return mcp(t, w.alice.Client, "run_action", map[string]any{"pipeline": pipeline, "tool": "query_metrics", "params": map[string]any{"datasource": "prom", "query": "up"}})
}

func (w *watched) atOnce(t *testing.T) {
	var wg sync.WaitGroup
	answers := make([]said, 4)
	for i := range answers {
		wg.Go(func() { answers[i] = w.read(t, w.signsIn.Name) })
	}
	wg.Wait()
	for _, got := range answers {
		if got.failed || !strings.Contains(got.text, "localhost:9090") {
			t.Errorf("one of several at once: %s", got.text)
		}
	}
}

func (w *watched) noEvents(t *testing.T) {
	const why = "signs in with Marmot's own identity, which lasts 5 minutes"
	problem := func(pipeline string) string {
		var now struct {
			Triggers []struct {
				Problem string `json:"problem"`
			} `json:"triggers"`
		}
		w.admin.JSON(t, http.MethodGet, "/api/v1/pipeline-tools/"+pipeline, nil, http.StatusOK, &now)
		if len(now.Triggers) != 1 {
			t.Fatalf("%d triggers", len(now.Triggers))
		}
		return now.Triggers[0].Problem
	}
	if got := problem(w.signsIn.ID); !strings.Contains(got, why) {
		t.Errorf("the event says %q", got)
	}
	if got := problem(w.stored.ID); got != "" {
		t.Errorf("the event of the pipeline with a stored token says %q", got)
	}
	got := w.admin.Do(t, http.MethodPut, "/api/v1/pipeline-tools/"+w.signsIn.ID, map[string]any{"tools": reads, "triggers": map[string]any{"alert_firing": map[string]any{"params": map[string]any{}}}})
	if got.Status < 400 || got.Status >= 500 || !strings.Contains(string(got.Body), why) {
		t.Errorf("switching the event on was answered %d %s", got.Status, got.Body)
	}
}

// children are the processes a process started.
func children(t *testing.T, pid int) []int {
	t.Helper()
	files, _ := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/children", pid))
	var out []int
	for _, f := range files {
		raw, _ := os.ReadFile(f)
		for _, one := range strings.Fields(string(raw)) {
			if n, err := strconv.Atoi(one); err == nil {
				out = append(out, n)
			}
		}
	}
	return out
}

func (w *watched) killedRunner(t *testing.T) {
	before := children(t, w.srv.cmd.Process.Pid)
	if len(before) == 0 {
		t.Fatal("the server has no runner")
	}
	for _, pid := range before {
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
	}
	harness.Until(t, 2*time.Minute, "the next runner answering", func() bool { return !w.read(t, w.signsIn.Name).failed })
}

// twoSignIns has settings that a run of the pipeline is refused with too.
func (w *watched) twoSignIns(t *testing.T) {
	p := w.admin.CreatePipeline(t, "both", "grafana", map[string]any{"host": w.grafana, "audience": w.grafana, "api_key": "glsa_not-a-real-one"})
	got := w.admin.Do(t, http.MethodPut, "/api/v1/pipeline-tools/"+p.ID, map[string]any{"tools": reads, "triggers": map[string]any{}})
	if got.Status < 400 || got.Status >= 500 || !strings.Contains(string(got.Body), "a setting of another sign-in, api_key,") || strings.Contains(string(got.Body), "glsa_") {
		t.Errorf("switching tools on was answered %d %s", got.Status, got.Body)
	}
	w.admin.JSON(t, http.MethodDelete, "/api/v1/ingestion/schedules/"+p.ID, nil, http.StatusNoContent, nil)
}

func (w *watched) silences(t *testing.T) int {
	t.Helper()
	var all []json.RawMessage
	w.api(t, http.MethodGet, "/api/alertmanager/grafana/api/v2/silences", "", &all)
	return len(all)
}

func (w *watched) changedPipeline(t *testing.T) {
	ask := func() change {
		t.Helper()
		got := mcp(t, w.alice.Client, "run_action", map[string]any{"pipeline": w.signsIn.Name, "tool": "silence_alert", "params": map[string]any{"rule_uid": "orders-late", "duration_minutes": 10, "comment": "e2e"}, "reason": "We know."})
		id := regexp.MustCompile(`action_id: ([0-9a-f-]{36})`).FindStringSubmatch(got.text)
		if got.failed || id == nil {
			t.Fatalf("asking for a silence: %s", got.text)
		}
		return look(t, w.admin, id[1])
	}
	first := ask()
	if n := w.silences(t); n != 0 {
		t.Fatalf("Grafana has %d silences before anybody approved one", n)
	}
	w.admin.RepointPipeline(t, w.signsIn, func(config map[string]any) {
		config["tools"] = map[string]any{"folders": []string{"shop"}, "max_log_lines": 50}
	})
	harness.Until(t, 90*time.Second, "the runner having the pipeline's settings", func() bool { return !w.read(t, w.signsIn.Name).failed })
	got := w.admin.Do(t, http.MethodPost, "/api/v1/actions/"+first.ID+"/approve", map[string]string{"version": first.Version})
	if now := look(t, w.admin, first.ID); now.Status == "succeeded" || w.silences(t) != 0 {
		t.Fatalf("approved after its pipeline changed, it is %s (%d %s)", now.Status, got.Status, got.Body)
	}
	succeeded(t, approve(t, w.admin, ask(), ""))
	if n := w.silences(t); n != 1 {
		t.Errorf("Grafana has %d silences, want the one approved", n)
	}
}

func (w *watched) renamedPipeline(t *testing.T) {
	path := "/api/v1/ingestion/schedules/" + w.signsIn.ID
	var now map[string]any
	w.admin.JSON(t, http.MethodGet, path, nil, http.StatusOK, &now)
	w.admin.JSON(t, http.MethodPut, path, map[string]any{"name": "metrics-renamed", "plugin_id": now["plugin_id"], "config": now["config"], "cron_expression": "", "enabled": false}, http.StatusOK, nil)
	harness.Until(t, 2*time.Minute, "the renamed pipeline answering", func() bool { return !w.read(t, "metrics-renamed").failed })
	if users := w.users(t); !strings.Contains(users, "pipeline:metrics-renamed") {
		t.Errorf("Grafana's users: %s", users)
	}
	old := fmt.Sprintf("There is no pipeline %q that you can use.", w.signsIn.Name)
	if got := w.read(t, w.signsIn.Name); !got.failed || !strings.Contains(got.text, old) || strings.Contains(got.text, "switched off") {
		t.Errorf("the old name: %s", got.text)
	}
	if got := mcp(t, w.reader, "run_action", map[string]any{"pipeline": w.signsIn.Name, "tool": "list_alerts", "params": map[string]any{}}); !strings.HasSuffix(strings.TrimSpace(got.text), old+" Check its name, or ask an administrator.") {
		t.Errorf("the old name, for someone who may not see pipelines: %s", got.text)
	}
}

// refusedToken signs in at another name of the same Grafana, which refuses a token that is not for its own.
func (w *watched) refusedToken(t *testing.T) {
	other := strings.Replace(w.grafana, "127.0.0.1", "localhost", 1)
	p := w.admin.CreatePipeline(t, "elsewhere", "grafana", map[string]any{"host": other, "audience": other})
	switchTools(t, w.admin, p.ID, reads...)
	serving(t, w.admin, p.ID, reads...)
	if got := w.read(t, p.Name); !got.failed || !strings.Contains(got.text, "Failed to verify JWT") || !strings.Contains(got.text, `Marmot signed in as "pipeline:elsewhere"`) {
		t.Errorf("a Grafana that refuses the token: %s", got.text)
	}
}

var aToken = regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.(eyJ[A-Za-z0-9_-]+)`)

// noTokenAnywhere looks for a pipeline's token in the database, the server's log, which has the plugin's errors, the runner's audit log and all the model was sent.
func (w *watched) noTokenAnywhere(t *testing.T) {
	var audit bytes.Buffer
	files, _ := filepath.Glob(filepath.Join(w.plugins, "audit", "*.jsonl"))
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		audit.Write(raw)
	}
	logged, err := os.ReadFile(w.srv.log)
	if err != nil {
		t.Fatal(err)
	}
	var sent strings.Builder
	for _, r := range w.model.Sent() {
		sent.WriteString(r.Everything())
	}
	if n := bytes.Count(audit.Bytes(), []byte("\n")); n < 20 {
		t.Errorf("the audit log has %d lines", n)
	}
	for where, text := range map[string]string{
		"the database": fx.Exec(t, "db", nil, "pg_dump", "-U", "marmot", "--data-only", "identity"), "the server's log": string(logged), "the audit log": audit.String(), "the model": sent.String(),
	} {
		if len(text) == 0 {
			t.Errorf("%s is empty", where)
		}
		lines := bufio.NewScanner(strings.NewReader(text))
		lines.Buffer(nil, 64<<20)
		for lines.Scan() {
			for _, found := range aToken.FindAllStringSubmatch(lines.Text(), -1) {
				claims, _ := base64.RawURLEncoding.DecodeString(found[1])
				t.Errorf("%s has a token with %s", where, claims)
			}
		}
	}
}
