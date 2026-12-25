package docker

import (
	"net"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func mayChange(names ...string) obj { return obj{"tools": obj{"containers": names}} }

func planOf(t *testing.T, f *fakeDocker, tool, name string, extra ...obj) (*pluginsdk.ToolPlan, error) {
	t.Helper()
	before := len(f.posts)
	plan, err := (&Source{}).PlanTool(t.Context(), f.config(extra...), request(tool, obj{"name": name}))
	assert.Len(t, f.posts, before, "a plan changed something")
	return plan, err
}

func run(t *testing.T, f *fakeDocker, tool, name, precondition string) (*pluginsdk.ToolResult, error) {
	t.Helper()
	req := request(tool, obj{"name": name})
	req.Precondition = precondition
	return (&Source{}).ExecuteTool(t.Context(), f.config(mayChange("*")), req)
}

func quickly(t *testing.T) {
	old := checkEvery
	checkEvery = time.Millisecond
	t.Cleanup(func() { checkEvery = old })
}

func TestStopAndStartAgain(t *testing.T) {
	quickly(t)
	f := home(t)
	plan, err := planOf(t, f, toolStop, "media-db-1", mayChange("media"))
	require.NoError(t, err)
	assert.Equal(t, "container/media-db-1", plan.Target)
	assert.Equal(t, []string{"media-jellyfin-1 (running) depends on media-db-1"}, plan.Warnings)
	assert.JSONEq(t, `{"state":"exited"}`, string(plan.After))

	res, err := run(t, f, toolStop, "media-db-1", plan.Precondition)
	require.NoError(t, err)
	assert.Equal(t, []string{"/containers/c2/stop"}, f.posts)
	assert.Equal(t, "media-db-1 is stopped, with exit code 143", res.Summary)
	assert.Empty(t, res.Warnings)
	assert.Equal(t, &pluginsdk.ToolRequest{Tool: toolStart, Params: obj{"name": "media-db-1"}}, res.Undo)

	_, err = run(t, f, toolStop, "media-db-1", plan.Precondition)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "it is stopped already")

	plan, err = planOf(t, f, toolStart, "media-db-1", mayChange("media-db-1"))
	require.NoError(t, err)
	assert.Empty(t, plan.Warnings, "starting it troubles nobody")
	res, err = run(t, f, toolStart, "media-db-1", plan.Precondition)
	require.NoError(t, err)
	assert.Contains(t, res.Summary, "runs. It has no health check")
	assert.Equal(t, toolStop, res.Undo.Tool)
}

func TestRestartNamesWhoLosesTheNetwork(t *testing.T) {
	quickly(t)
	f := home(t)
	plan, err := planOf(t, f, toolRestart, "vpn", mayChange("*"))
	require.NoError(t, err)
	assert.Equal(t, "Restart vpn; it is down for a moment", plan.Summary)
	assert.Empty(t, string(plan.Before)+string(plan.After)+plan.Diff, "a restart shows a change of state")
	assert.Equal(t, []string{"torrent (exited) uses the network of vpn and loses it. It needs a restart of its own once vpn runs again"}, plan.Warnings)
	res, err := run(t, f, toolRestart, "vpn", plan.Precondition)
	require.NoError(t, err)
	assert.Nil(t, res.Undo)
	assert.Empty(t, string(res.Before)+string(res.After))
	assert.Equal(t, []string{"/containers/c3/restart"}, f.posts)
}

// What a plan says and which change of state it shows, by the state the container is in.
func TestHowAPlanReads(t *testing.T) {
	quickly(t)
	for _, c := range []struct{ tool, from, summary, before, after string }{
		{toolRestart, "running", "Restart vpn; it is down for a moment", "", ""},
		{toolRestart, "restarting", "Restart vpn, which keeps crashing", "", ""},
		{toolRestart, "paused", "Restart vpn; it is down for a moment", `{"state":"paused"}`, `{"state":"running"}`},
		{toolRestart, "exited", "vpn is stopped; this starts it", `{"state":"exited"}`, `{"state":"running"}`},
		{toolStart, "exited", "Start vpn", `{"state":"exited"}`, `{"state":"running"}`},
		{toolStop, "running", "Stop vpn", `{"state":"running"}`, `{"state":"exited"}`},
	} {
		f := home(t)
		f.containers[2]["State"].(obj)["Status"] = c.from
		plan, err := planOf(t, f, c.tool, "vpn", mayChange("*"))
		require.NoError(t, err)
		assert.Equal(t, []string{c.summary, c.before, c.after, ""}, []string{plan.Summary, string(plan.Before), string(plan.After), plan.Diff}, c.tool+" from "+c.from)
	}
	// One that does not come back shows what became of it.
	f := home(t)
	f.afterPost = func(c obj) { c["State"].(obj)["Status"] = "exited" }
	plan, err := planOf(t, f, toolRestart, "vpn", mayChange("*"))
	require.NoError(t, err)
	res, err := run(t, f, toolRestart, "vpn", plan.Precondition)
	require.NoError(t, err)
	assert.Equal(t, []string{`{"state":"running"}`, `{"state":"exited"}`}, []string{string(res.Before), string(res.After)})
}

// A container that crashes some time after each start reads as running for most of its loop.
func TestACrashLoopReadsTheSameWhileItRuns(t *testing.T) {
	summary := func(status string, restarts int, runs time.Duration) string {
		f := home(t)
		f.containers[2]["RestartCount"] = restarts
		state := f.containers[2]["State"].(obj)
		state["Status"], state["StartedAt"] = status, time.Now().Add(-runs).UTC().Format(time.RFC3339)
		plan, err := planOf(t, f, toolRestart, "vpn", mayChange("*"))
		require.NoError(t, err)
		return plan.Summary
	}
	const loop, well = "Restart vpn, which keeps crashing", "Restart vpn; it is down for a moment"
	assert.Equal(t, loop, summary("restarting", 14, 0))
	assert.Equal(t, loop, summary("running", 14, 15*time.Second))
	assert.Equal(t, well, summary("running", 0, 15*time.Second), "started by hand just now")
	assert.Equal(t, well, summary("running", 1, 240*time.Hour), "crashed once long ago")
}

func TestWhatIsNeverChanged(t *testing.T) {
	old := ownContainer
	t.Cleanup(func() { ownContainer = old })
	ownContainer = func() string { return "own" }

	f := home(t)
	on := func(network, ip string) obj { return obj{"Networks": obj{network: obj{"IPAddress": ip}}} }
	labels := func(service, needs string) map[string]string {
		return map[string]string{labelProject: "marmot", labelService: service, labelDependsOn: needs}
	}
	f.containers = append(f.containers,
		container("own", "renamed", "me/own-build:1", labels("app", "cache:service_started:false"), func(c obj) { c["NetworkSettings"] = on("house", "172.30.0.2") }),
		container("m2", "cache", "redis", labels("cache", "deep:service_healthy:true"), nil),
		container("m3", "deep", "busybox", labels("deep", ""), nil),
		container("m4", "db", "timescale/timescaledb", nil, func(c obj) {
			c["NetworkSettings"], c["Config"].(obj)["Env"] = on("house", "172.30.0.3"), []string{"PGDATA=/x"}
		}),
		container("m5", "other-db", "postgres:17", nil, func(c obj) { c["NetworkSettings"] = on("elsewhere", "172.31.0.3") }),
		container("m6", "filter", "ghcr.io/marmotdata/marmot:latest", nil, func(c obj) { c["NetworkSettings"] = on("docker", "172.32.0.9") }),
		container("m7", "neighbour", "nginx", nil, func(c obj) { c["NetworkSettings"] = on("house", "172.30.0.7") }),
		container("m8", "labelled", "nginx", map[string]string{labelTools: "False"}, nil),
		container("n1", "slip", "nginx", map[string]string{"Marmot.Tools": " no"}, nil),
		container("n2", "lent-db", "postgres", nil, func(c obj) { c["HostConfig"].(obj)["NetworkMode"], c["NetworkSettings"] = "container:own", obj{} }),
		container("n3", "behind-proxy", "nginx", nil, func(c obj) { c["HostConfig"].(obj)["NetworkMode"], c["NetworkSettings"] = "container:m10", obj{} }),
		container("n4", "one-off", "mirror.example.com/marmotdata/marmot", map[string]string{labelOneOff: "True"}, nil),
		container("m9", "gone-after", "nginx", nil, func(c obj) { c["HostConfig"].(obj)["AutoRemove"] = true }),
		container("m10", "proxy", "tecnativa/docker-socket-proxy", nil, func(c obj) { c["NetworkSettings"] = on("docker", "127.0.0.1") }),
	)
	for name, says := range map[string]string{
		"renamed": "Marmot itself runs in it", "cache": "Marmot needs it", "deep": "Marmot needs it", "db": "may be Marmot's database",
		"filter": "Marmot itself runs in it", "proxy": "Marmot reaches Docker through it", "labelled": "has the label marmot.tools", "slip": "has the label marmot.tools",
		"lent-db": "Marmot itself runs in it, or may", "behind-proxy": "Marmot reaches Docker through it", "one-off": "Marmot itself runs in it",
	} {
		_, err := planOf(t, f, toolRestart, name, mayChange("*", " "+name))
		require.ErrorContains(t, err, says, name)
		assert.Equal(t, codes.PermissionDenied, status.Code(err), name)
		_, err = run(t, f, toolRestart, name, "sha256:made-up")
		assert.Equal(t, codes.PermissionDenied, status.Code(err), name)
	}
	for _, name := range []string{"other-db", "neighbour", "gone-after"} {
		_, err := planOf(t, f, toolRestart, name, mayChange("*"))
		assert.NoError(t, err, name)
	}
	_, err := planOf(t, f, toolStop, "gone-after", mayChange("*"))
	assert.ErrorContains(t, err, "stopping it would delete it")

	// Nothing is allowed until somebody says so.
	for _, extra := range []obj{{}, mayChange(), mayChange("other", "")} {
		_, err := planOf(t, f, toolRestart, "neighbour", extra)
		assert.ErrorContains(t, err, "tools.containers does not let tools change neighbour")
	}
	assert.Empty(t, f.posts)
}

func TestAFilterThatPublishesItsPort(t *testing.T) {
	c := &containerInfo{}
	c.NetworkSettings.Ports = map[string][]portBinding{"2375/tcp": {{HostPort: "12375"}}}
	assert.True(t, (&marmot{remote: &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 12375}}).reachedThrough(c))
	assert.False(t, (&marmot{remote: &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 2375}}).reachedThrough(c))
	assert.False(t, (&marmot{}).reachedThrough(c))
}

func TestContainerIn(t *testing.T) {
	id := strings.Repeat("ab", 32)
	assert.Equal(t, id, containerIn("812 796 254:0 /home/me/.local/share/docker/containers/"+id+"/hosts /etc/hosts rw - ext4"))
	assert.Empty(t, containerIn("812 796 254:0 / / rw - ext4\n"))
	assert.Empty(t, containerIn("90 28 0:51 / /var/lib/docker/containers/"+id+"/mounts/shm rw - tmpfs shm rw"), "seen from the host")
}

func TestAPlanHoldsOnlyForWhatItSaw(t *testing.T) {
	for name, move := range map[string]func(c obj){
		"started again": func(c obj) { c["State"].(obj)["StartedAt"] = "2026-12-02T10:00:00Z" },
		"another one":   func(c obj) { c["Id"] = "c33" },
		"stopped":       func(c obj) { c["State"].(obj)["Status"] = "exited" },
	} {
		f := home(t)
		plan, err := planOf(t, f, toolRestart, "vpn", mayChange("*"))
		require.NoError(t, err)
		move(f.containers[2])
		_, err = run(t, f, toolRestart, "vpn", plan.Precondition)
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), name)
		assert.Empty(t, f.posts, name)
	}
}

// A crash loop starts anew every few seconds, and stopping it must still be possible.
func TestACrashLoopCanBeStopped(t *testing.T) {
	quickly(t)
	f := home(t)
	c := f.containers[1]
	plan, err := planOf(t, f, toolStop, "media-db-1", mayChange("*"))
	require.NoError(t, err)
	c["RestartCount"], c["State"] = 9, obj{"Status": "restarting", "ExitCode": 1, "StartedAt": "2026-12-03T10:00:00Z", "FinishedAt": "2026-12-03T10:00:01Z"}
	_, err = run(t, f, toolStop, "media-db-1", plan.Precondition)
	assert.NoError(t, err)
}

func TestAStartThatFailsIsSaid(t *testing.T) {
	quickly(t)
	for name, tc := range map[string]struct {
		after obj
		count int
		says  string
	}{
		"exits":     {obj{"Status": "exited", "ExitCode": 3}, 0, "stopped again, with exit code 3"},
		"loops":     {obj{"Status": "restarting", "ExitCode": 3}, 2, "keeps crashing"},
		"unhealthy": {obj{"Status": "running", "Health": obj{"Status": "unhealthy"}}, 0, "is unhealthy"},
		"slow":      {obj{"Status": "running", "Health": obj{"Status": "starting"}}, 0, "has not passed yet"},
	} {
		f := home(t)
		plan, err := planOf(t, f, toolRestart, "vpn", mayChange("*"))
		require.NoError(t, err)
		f.afterPost = func(c obj) { c["State"], c["RestartCount"] = tc.after, tc.count }
		res, err := run(t, f, toolRestart, "vpn", plan.Precondition)
		require.NoError(t, err, name)
		require.Len(t, res.Warnings, 1, name)
		assert.Contains(t, res.Warnings[0], tc.says)
	}
}

func TestAFilterThatOnlyReads(t *testing.T) {
	f := home(t)
	plan, err := planOf(t, f, toolRestart, "vpn", mayChange("*"))
	require.NoError(t, err)
	f.fail["/containers/c3/restart"] = refusal{403, canary}
	_, err = run(t, f, toolRestart, "vpn", plan.Precondition)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.ErrorContains(t, err, "--level lifecycle")
}

func TestTheRawSocketTakesNoChange(t *testing.T) {
	f := home(t)
	config, _, c, err := open(t.Context(), f.config(mayChange("*")))
	require.NoError(t, err)
	defer c.close()
	for _, socket := range []string{"/var/run/docker.sock", "/run//docker.sock"} {
		_, err = c.planChange(t.Context(), config, &endpoint{socket: socket}, request(toolRestart, obj{"name": "vpn"}))
		assert.ErrorContains(t, err, "marmot docker-proxy")
	}
	_, err = c.planChange(t.Context(), config, &endpoint{socket: "/run/user/1000/docker.sock"}, request(toolRestart, obj{"name": "vpn"}))
	assert.NoError(t, err)
}

// A process in a container that borrows a network finds the container that lends it, and cannot tell which of them it is in.
func TestMarmotBehindABorrowedNetwork(t *testing.T) {
	old := ownContainer
	t.Cleanup(func() { ownContainer = old })
	ownContainer = func() string { return "c3" }
	f := home(t)
	app := container("own", "app", "me/own-build", nil, func(c obj) { c["HostConfig"].(obj)["NetworkMode"] = "container:c3" })
	f.containers = append(f.containers, app)
	for _, name := range []string{"vpn", "app"} {
		_, err := planOf(t, f, toolRestart, name, mayChange("*"))
		assert.ErrorContains(t, err, "is never changed by Marmot", name)
	}
	_, err := planOf(t, f, toolStart, "torrent", mayChange("*"))
	assert.ErrorContains(t, err, "is never changed by Marmot", "it may be the one")

	// The filter beside it has Marmot's image, which must not clear the others.
	f.containers = append(f.containers, container("filter", "filter", "ghcr.io/marmotdata/marmot:1", nil, func(c obj) { c["HostConfig"].(obj)["NetworkMode"] = "container:c3" }))
	_, err = planOf(t, f, toolStop, "app", mayChange("*"))
	assert.ErrorContains(t, err, "is never changed by Marmot")

	// Not on its own network, the image is what tells, and what borrows from Marmot counts as on its networks.
	ownContainer = func() string { return "" }
	f.containers = append(f.containers, container("db", "db", "postgres:17", nil, func(c obj) { c["HostConfig"].(obj)["NetworkMode"], c["NetworkSettings"] = "container:c3", obj{} }))
	_, err = planOf(t, f, toolRestart, "db", mayChange("*"))
	assert.ErrorContains(t, err, "may be Marmot's database")
	_, err = planOf(t, f, toolRestart, "vpn", mayChange("*"))
	assert.ErrorContains(t, err, "Marmot needs it to run")
}

func TestThePlanFollowsTheChain(t *testing.T) {
	f := newFake(t)
	service := func(id, name, needs string, change func(c obj)) obj {
		return container(id, name, name, map[string]string{labelProject: "p", labelService: name, labelDependsOn: needs}, change)
	}
	f.containers = []obj{
		service("a", "db", "", nil), service("b", "api", "db:service_started:false", nil), service("c", "web", "api:service_started:false", nil),
		service("d", "debug", "", func(c obj) { c["HostConfig"].(obj)["PidMode"] = "container:a" }),
	}
	plan, err := planOf(t, f, toolStop, "db", mayChange("p"))
	require.NoError(t, err)
	assert.Equal(t, []string{"api (running) depends on db", "debug (running) shares the processes of db and stops with it. It has to be started again once db runs", "web (running) depends on api, and so on db"}, plan.Warnings)

	f.containers[0]["State"].(obj)["Status"] = "exited"
	_, err = planOf(t, f, toolRestart, "debug", mayChange("p"))
	assert.ErrorContains(t, err, "debug needs db, which is exited. Start that one first")
	f.containers = f.containers[1:]
	_, err = planOf(t, f, toolRestart, "debug", mayChange("p"))
	assert.ErrorContains(t, err, "tied to a container that no longer exists")
}

func TestAStartDockerRefuses(t *testing.T) {
	f := home(t)
	plan, err := planOf(t, f, toolRestart, "vpn", mayChange("*"))
	require.NoError(t, err)
	f.fail["/containers/c3/restart"] = refusal{500, canary}
	f.containers[2]["State"].(obj)["Error"] = "Bind for 0.0.0.0:80 failed: port is already allocated " + canary
	_, err = run(t, f, toolRestart, "vpn", plan.Precondition)
	assert.ErrorContains(t, err, "Docker could not restart vpn, which is running now: a port it publishes is already in use")
	assert.NotContains(t, err.Error(), canary)
}

// Nobody should approve a change that the filter will not let through.
func TestAFilterThatOnlyReadsRefusesAtThePlan(t *testing.T) {
	f := home(t)
	f.readOnly = true
	for tool, name := range map[string]string{toolRestart: "vpn", toolStop: "vpn", toolStart: "torrent"} {
		_, err := planOf(t, f, tool, name, mayChange("*"))
		assert.ErrorContains(t, err, "the filter in front of Docker allows only reading. Start it with --level lifecycle", tool)
		assert.NotContains(t, err.Error(), canary)
	}
}

// An agent that has only this one tool can help a container that stopped too.
func TestRestartOfAStoppedContainerStartsIt(t *testing.T) {
	quickly(t)
	f := home(t)
	running, err := planOf(t, f, toolRestart, "vpn", mayChange("*"))
	require.NoError(t, err)
	f.containers[2]["State"].(obj)["Status"] = "exited"
	plan, err := planOf(t, f, toolRestart, "vpn", mayChange("*"))
	require.NoError(t, err)
	assert.Equal(t, "vpn is stopped; this starts it", plan.Summary)
	assert.Empty(t, plan.Warnings, "nobody loses a network that is not there")
	assert.JSONEq(t, `{"state":"exited"}`, string(plan.Before))

	_, err = run(t, f, toolRestart, "vpn", running.Precondition)
	assert.ErrorContains(t, err, errStale.Error(), "what was approved was a restart of a running one")
	res, err := run(t, f, toolRestart, "vpn", plan.Precondition)
	require.NoError(t, err)
	assert.Contains(t, res.Summary, "vpn runs")
	assert.Equal(t, []string{"/containers/c3/restart"}, f.posts)
}
