//go:build e2e

package docker

import (
	"context"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/fakes/model"
	"github.com/marmotdata/marmot/test/e2e/harness"
)

// change is the part of a proposed change the test reads.
type change struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Version string `json:"version"`
	Error   string `json:"error"`
	RunID   string `json:"run_id"`
	Action  string `json:"action"`
}

// testAgent takes a container in trouble all the way: Marmot's own watcher tells an agent on a scripted model, the agent reads the container's status and asks to restart it, nothing happens until a person approves, and then the container is well.
func testAgent(t *testing.T, c *harness.Client, host string) {
	docker := func(args ...string) string {
		return strings.TrimSpace(fx.Exec(t, "dind", nil, append([]string{"docker"}, args...)...))
	}
	health := func() string { return docker("inspect", "fragile", "--format", "{{.State.Health.Status}}") }
	// It is sick while /sick is there, and starts without it.
	docker("run", "-d", "--name", "fragile", "--stop-timeout", "0", "--health-cmd", "test ! -e /sick", "--health-interval", "1s", "--health-retries", "2", "home/db:1", "sh", "-c", "rm -f /sick; sleep 100000")

	models := model.Start(t)
	name := harness.UniqueName("e2e-docker-worker")
	worker := models.Model(name)
	var conn, agent struct {
		ID string `json:"id"`
	}
	// What a tool returned goes only to a model that may have personal and confidential data, as a local one may.
	c.JSON(t, http.MethodPost, "/api/v1/models", map[string]any{"name": name, "protocol": "openai", "base_url": models.URL, "location": "local", "model": name, "context_tokens": 200000, "api_key": "a-key"}, http.StatusCreated, &conn)
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/models/"+conn.ID, nil) })

	p := c.CreatePipeline(t, harness.UniqueName("e2e-docker-agent"), "docker", map[string]any{"host": host, "zone": harness.UniqueName("e2e-docker-agent"), "tools": map[string]any{"containers": []string{"fragile"}}})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	path := "/api/v1/pipeline-tools/" + p.ID
	c.JSON(t, http.MethodPut, path, map[string]any{
		"tools":    []string{"container_status", "restart_container"},
		"triggers": map[string]any{"container_trouble": map[string]any{"params": map[string]any{"for_minutes": 1, "containers": []string{"fragile"}}}},
	}, http.StatusOK, nil)
	harness.Until(t, 2*time.Minute, "the runner serving the tools", func() bool {
		var now struct {
			Tools []struct {
				Name    string `json:"name"`
				On      bool   `json:"on"`
				Serving bool   `json:"serving"`
			} `json:"tools"`
		}
		c.JSON(t, http.MethodGet, path, nil, http.StatusOK, &now)
		n := 0
		for _, one := range now.Tools {
			if one.On && one.Serving {
				n++
			}
		}
		return n == 2
	})

	c.JSON(t, http.MethodPost, "/api/v1/tasks", map[string]any{
		"name": harness.UniqueName("e2e-docker-nurse"), "prompt": "Find out what is wrong and ask to restart the container if that may help.", "model_connection_id": conn.ID,
		"trigger": map[string]any{"type": "event", "on": map[string]any{"source_kind": "plugin", "plugin": "docker", "events": []string{"container_trouble"}, "sources": []string{p.Name}}},
		"actions": []map[string]any{{"source": p.Name, "action": "container_status"}, {"source": p.Name, "action": "restart_container"}},
	}, http.StatusCreated, &agent)
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/tasks/"+agent.ID, nil) })
	worker.Script(
		model.Use("observe", map[string]any{"source": p.Name, "action": "container_status", "params": map[string]any{"name": "fragile"}}),
		model.Use("propose_action", map[string]any{"source": p.Name, "action": "restart_container", "params": map[string]any{"name": "fragile"}, "reason": "Its health check fails.", "evidence": []string{"o1"}}),
		model.Use("submit_result", map[string]any{"outcome": "completed", "summary": "fragile is unhealthy. I asked to restart it."}),
	)

	started := docker("inspect", "fragile", "--format", "{{.State.StartedAt}}")
	docker("exec", "fragile", "touch", "/sick")
	var run struct {
		ID         string     `json:"id"`
		Status     string     `json:"status"`
		Trigger    string     `json:"trigger"`
		Error      string     `json:"error"`
		FinishedAt *time.Time `json:"finished_at"`
	}
	harness.Until(t, 4*time.Minute, "the container in trouble starting a run that ends", func() bool {
		var list struct {
			Runs []struct {
				ID string `json:"id"`
			} `json:"runs"`
		}
		c.JSON(t, http.MethodGet, "/api/v1/tasks/"+agent.ID+"/runs", nil, http.StatusOK, &list)
		if len(list.Runs) == 0 {
			return false
		}
		c.JSON(t, http.MethodGet, "/api/v1/task-runs/"+list.Runs[0].ID, nil, http.StatusOK, &run)
		return run.FinishedAt != nil
	})
	sent := worker.Sent()
	if run.Status != "succeeded" || run.Trigger != "event" || len(sent) != 3 {
		for _, one := range sent {
			t.Logf("the model was told: %s", one.Told())
		}
		t.Fatalf("the run, started by %s, ended %s after %d requests: %s", run.Trigger, run.Status, len(sent), run.Error)
	}
	for i, wants := range [][]string{{"container_trouble", "fragile", "unhealthy"}, {"unhealthy"}, {"approval"}} {
		for _, want := range wants {
			if !strings.Contains(sent[i].Told(), want) {
				t.Errorf("request %d does not tell the model of %q: %s", i+1, want, sent[i].Told())
			}
		}
	}

	var list struct {
		Actions []change `json:"actions"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/actions"+harness.Q("status", "pending", "limit", "100"), nil, http.StatusOK, &list)
	i := slices.IndexFunc(list.Actions, func(a change) bool { return a.RunID == run.ID })
	if i < 0 || list.Actions[i].Action != "restart_container" {
		t.Fatalf("the run asked for no restart: %+v", list.Actions)
	}
	if now := docker("inspect", "fragile", "--format", "{{.State.StartedAt}}"); now != started || health() != "unhealthy" {
		t.Fatalf("before anybody approved, the container started at %s, not %s, and is %s", now, started, health())
	}

	// Somebody else than who made the agent.
	ada := c.NewPerson(t, harness.UniqueName("e2e-docker-ada"), "admin")
	var asked, done change
	ada.JSON(t, http.MethodGet, "/api/v1/actions/"+list.Actions[i].ID, nil, http.StatusOK, &asked)
	ada.JSON(t, http.MethodPost, "/api/v1/actions/"+asked.ID+"/approve", map[string]string{"version": asked.Version}, http.StatusOK, &done)
	if done.Status != "succeeded" {
		t.Fatalf("the approved change is %s: %s", done.Status, done.Error)
	}
	if now := docker("inspect", "fragile", "--format", "{{.State.StartedAt}}"); now == started || health() != "healthy" {
		t.Errorf("after the approval the container started at %s and is %s", now, health())
	}

	testFullFilter(t, c, host, p.ID)
}

// testFullFilter takes all the calls for events the filter holds but the one that pipeline first has, and adds a pipeline that watches too. That restarts the runner, so either of the two may get the place: the other has to say why it cannot watch, and to stop saying so once it can. The added one watches through a relay, which then goes away and comes back as a filter that is stopped and started does.
func testFullFilter(t *testing.T, c *harness.Client, host, first string) {
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	held := 0
	for range 20 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+strings.TrimPrefix(host, "tcp://")+"/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode != http.StatusOK {
			break
		}
		held++
	}
	if held == 0 || held == 20 {
		t.Fatalf("the filter held %d calls", held)
	}
	filter := strings.TrimPrefix(host, "tcp://")
	address, hangUp := relay(t, "127.0.0.1:0", filter)
	p := c.CreatePipeline(t, harness.UniqueName("e2e-docker-ninth"), "docker", map[string]any{"host": "tcp://" + address, "zone": harness.UniqueName("e2e-docker-ninth")})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	c.JSON(t, http.MethodPut, "/api/v1/pipeline-tools/"+p.ID, map[string]any{"tools": []string{}, "triggers": map[string]any{"container_trouble": map[string]any{"params": map[string]any{}}}}, http.StatusOK, nil)
	problems := func() []string {
		var out []string
		for _, id := range []string{first, p.ID} {
			var now struct {
				Triggers []struct {
					Problem string `json:"problem"`
				} `json:"triggers"`
			}
			c.JSON(t, http.MethodGet, "/api/v1/pipeline-tools/"+id, nil, http.StatusOK, &now)
			if now.Triggers[0].Problem != "" {
				out = append(out, now.Triggers[0].Problem)
			}
		}
		return out
	}
	harness.Until(t, 2*time.Minute, "one of the pipelines saying that the filter has no watcher left", func() bool {
		now := problems()
		return len(now) == 1 && strings.HasPrefix(now[0], "The Docker filter serves 8 watchers at a time")
	})
	leave()
	harness.Until(t, 3*time.Minute, "both pipelines watching once there is room", func() bool { return len(problems()) == 0 })

	time.Sleep(20 * time.Second)
	hangUp()
	harness.Until(t, 2*time.Minute, "the pipeline whose filter stopped saying so", func() bool {
		now := problems()
		return len(now) == 1 && strings.HasPrefix(now[0], "Docker does not answer at tcp://"+address)
	})
	_, hangUp = relay(t, address, filter)
	defer hangUp()
	harness.Until(t, 3*time.Minute, "it watching again", func() bool { return len(problems()) == 0 })
}

// relay passes connections on to another address until hangUp, which also ends those that are open.
func relay(t *testing.T, listen, to string) (address string, hangUp func()) {
	t.Helper()
	l, err := net.Listen("tcp", listen)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = in.Close() }()
				out, err := net.Dial("tcp", to)
				if err != nil {
					return
				}
				defer func() { _ = out.Close() }()
				defer context.AfterFunc(ctx, func() { _, _ = in.Close(), out.Close() })()
				go func() { _, _ = io.Copy(out, in) }()
				_, _ = io.Copy(in, out)
			}()
		}
	}()
	return l.Addr().String(), func() {
		cancel()
		_ = l.Close()
	}
}
