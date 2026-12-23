package proxmox

import (
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// changeable is home with a token that may change its guests.
func changeable(t *testing.T) *fakeProxmox {
	f := home(t)
	old := checkEvery
	checkEvery = time.Millisecond
	t.Cleanup(func() { checkEvery = old })
	for _, r := range f.data["/cluster/resources"].([]obj) {
		delete(r, "hastate")
	}
	for _, id := range []string{"101", "102", "103", "104", "105", "9000"} {
		f.toolRights["/vms/"+id] = obj{"/vms/" + id: obj{privilegePower: 1}}
	}
	return f
}

func planOf(t *testing.T, f *fakeProxmox, tool, name string, extra ...obj) (*pluginsdk.ToolPlan, error) {
	t.Helper()
	before := len(f.posts)
	if extra == nil {
		extra = []obj{{"tools": obj{"token": toolsToken}}}
	}
	plan, err := (&Source{}).PlanTool(t.Context(), f.config(extra...), pluginsdk.ToolRequest{Tool: tool, Params: obj{"name": name}, Identity: "user:me@example.com", Origin: "task_run:1"})
	assert.Len(t, f.posts, before, "a plan changed something")
	if err != nil {
		assert.NotContains(t, err.Error(), toolsSecret)
		assert.NotContains(t, err.Error(), canary)
	}
	return plan, err
}

func run(t *testing.T, f *fakeProxmox, tool, name, precondition string) (*pluginsdk.ToolResult, error) {
	t.Helper()
	res, err := (&Source{}).ExecuteTool(t.Context(), f.config(obj{"tools": obj{"token": toolsToken}}), pluginsdk.ToolRequest{
		Tool: tool, Params: obj{"name": name}, Precondition: precondition, Identity: "user:me@example.com", Origin: "task_run:1",
	})
	if err != nil {
		assert.NotContains(t, err.Error(), toolsSecret)
		assert.NotContains(t, err.Error(), canary)
	}
	return res, err
}

func TestStopAndStartAgain(t *testing.T) {
	f := changeable(t)
	plan, err := planOf(t, f, toolStop, "docker")
	require.NoError(t, err)
	assert.Equal(t, "guest/101", plan.Target, "an event names a guest by its number, and Marmot compares the two")
	assert.Equal(t, kindGuest, plan.TargetKind)
	assert.Equal(t, "Shut down docker (101)", plan.Summary)
	assert.Equal(t, []string{"It starts at boot, so it runs again when its node restarts"}, plan.Warnings)
	assert.JSONEq(t, `{"state":"stopped"}`, string(plan.After))

	res, err := run(t, f, toolStop, "101", plan.Precondition)
	require.NoError(t, err)
	assert.Equal(t, []string{"/nodes/pve1/qemu/101/status/shutdown"}, f.posts)
	assert.Equal(t, "docker (101) is shut down", res.Summary)
	assert.Empty(t, res.Warnings)
	assert.Equal(t, &pluginsdk.ToolRequest{Tool: toolStart, Params: obj{"name": "101"}}, res.Undo)

	_, err = run(t, f, toolStop, "101", plan.Precondition)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "it is down already")

	plan, err = planOf(t, f, toolStart, "101")
	require.NoError(t, err)
	assert.Empty(t, plan.Warnings)
	res, err = run(t, f, toolStart, "101", plan.Precondition)
	require.NoError(t, err)
	assert.Contains(t, res.Summary, "docker (101) runs")
	assert.Equal(t, toolStop, res.Undo.Tool)
}

func TestRestart(t *testing.T) {
	f := changeable(t)
	plan, err := planOf(t, f, toolRestart, "102")
	require.NoError(t, err)
	res, err := run(t, f, toolRestart, "102", plan.Precondition)
	require.NoError(t, err)
	assert.Nil(t, res.Undo)
	assert.Equal(t, []string{"/nodes/pve1/lxc/102/status/shutdown", "/nodes/pve1/lxc/102/status/start"}, f.posts, "Proxmox's own reboot kills a slow container")

	// A container that goes down and can't be started again must not look as if nothing happened.
	f = changeable(t)
	f.fail["/nodes/pve1/lxc/102/status/start"] = 403
	plan, err = planOf(t, f, toolRestart, "102")
	require.NoError(t, err)
	_, err = run(t, f, toolRestart, "102", plan.Precondition)
	require.ErrorContains(t, err, "was shut down for the restart, but starting it again did not work")
	assert.Equal(t, codes.Aborted, status.Code(err))

	// The answer to the start is lost, and it is down when looked at: it may still be starting.
	f = changeable(t)
	f.fail["/nodes/pve1/lxc/102/status/start"] = 502
	plan, err = planOf(t, f, toolRestart, "102")
	require.NoError(t, err)
	_, err = run(t, f, toolRestart, "102", plan.Precondition)
	require.ErrorContains(t, err, "was shut down for the restart, and whether it started again is not known")
	assert.Equal(t, codes.Unknown, status.Code(err))

	// Proxmox starts a machine again only after the task has ended.
	f = changeable(t)
	looks := 0
	f.afterPost = func(_ string, state obj) { state["status"] = "stopped" }
	f.before = func(path string) {
		if len(f.posts) > 0 && path == "/nodes/pve1/qemu/101/status/current" {
			if looks++; looks == 3 {
				f.data[path].(obj)["status"] = "running"
			}
		}
	}
	plan, err = planOf(t, f, toolRestart, "101")
	require.NoError(t, err)
	res, err = run(t, f, toolRestart, "101", plan.Precondition)
	require.NoError(t, err)
	assert.Empty(t, res.Warnings)

	f = changeable(t)
	f.afterPost = func(_ string, state obj) { state["status"] = "stopped" }
	plan, err = planOf(t, f, toolRestart, "101")
	require.NoError(t, err)
	res, err = run(t, f, toolRestart, "101", plan.Precondition)
	require.NoError(t, err)
	assert.Equal(t, []string{"docker (101) shut down and is not running again after some 20 seconds"}, res.Warnings)
}

func TestWhatIsNeverChanged(t *testing.T) {
	entry := func(id string, key string, value any) func(f *fakeProxmox) {
		return func(f *fakeProxmox) {
			for _, r := range f.data["/cluster/resources"].([]obj) {
				if r["id"] == id {
					r[key] = value
				}
			}
		}
	}
	now := func(path, key string, value any) func(f *fakeProxmox) {
		return func(f *fakeProxmox) { f.data[path+"/status/current"].(obj)[key] = value }
	}
	const ct = "/nodes/pve1/lxc/102"
	for name, tc := range map[string]struct {
		tool, guest string
		change      func(f *fakeProxmox)
		code        codes.Code
		says        string
	}{
		"tagged":           {toolStop, "102", entry("lxc/102", "tags", "dns;Marmot-Protect"), codes.PermissionDenied, "which keeps tools away"},
		"tagged with more": {toolStop, "102", entry("lxc/102", "tags", "marmot-protected"), codes.PermissionDenied, "which keeps tools away"},
		"a template":       {toolStart, "9000", nil, codes.FailedPrecondition, "is a template"},
		"HA":               {toolStop, "101", entry("qemu/101", "hastate", "started"), codes.FailedPrecondition, "high availability"},
		"HA by its state":  {toolStop, "102", now(ct, "ha", obj{"managed": 1, "state": "started"}), codes.FailedPrecondition, "high availability"},
		"locked":           {toolStop, "102", now(ct, "lock", "backup"), codes.FailedPrecondition, "locked dns.home.example (102)"},
		"paused":           {toolStop, "103", func(f *fakeProxmox) { f.data["/nodes/pve2/qemu/103/status/current"].(obj)["qmpstatus"] = "paused" }, codes.FailedPrecondition, "is paused. Resume it"},
		"already down":     {toolRestart, "104", nil, codes.FailedPrecondition, "is stopped, so there is nothing to restart"},
		"already up":       {toolStart, "102", nil, codes.FailedPrecondition, "is running, so there is nothing to start"},
		"node down":        {toolStart, "104", func(f *fakeProxmox) { f.data["/cluster/status"].([]obj)[1]["online"] = 0 }, codes.FailedPrecondition, "is on pve2, which is down"},
		"no right":         {toolStop, "102", func(f *fakeProxmox) { f.toolRights["/vms/102"] = obj{} }, codes.PermissionDenied, "root@pam!marmot-tools may not change"},
		"only audit":       {toolStop, "102", func(f *fakeProxmox) { f.toolRights["/vms/102"] = obj{"/vms/102": auditor()} }, codes.PermissionDenied, "VM.PowerMgmt on /vms/102"},
		"unknown":          {toolStop, "999", nil, codes.NotFound, "no virtual machine or container"},
		"one of two":       {toolStop, "web", nil, codes.InvalidArgument, "Ask with the number"},
	} {
		f := changeable(t)
		if tc.change != nil {
			tc.change(f)
		}
		_, err := planOf(t, f, tc.tool, tc.guest)
		require.ErrorContains(t, err, tc.says, name)
		assert.Equal(t, tc.code, status.Code(err), name)
		_, err = run(t, f, tc.tool, tc.guest, "sha256:made-up@1")
		assert.Equal(t, tc.code, status.Code(err), name)
		assert.Empty(t, f.posts, name)
	}
	f := changeable(t)
	entry("lxc/102", "hastate", "ignored")(f)
	_, err := planOf(t, f, toolStop, "102")
	require.NoError(t, err, "Proxmox leaves it alone")
	_, err = planOf(t, f, toolStop, "102", obj{})
	require.ErrorContains(t, err, "changes need a second API token")
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
}

func TestAPlanHoldsOnlyForWhatItSaw(t *testing.T) {
	const at = "/nodes/pve1/lxc/102"
	for name, tc := range map[string]struct {
		move  func(f *fakeProxmox)
		holds bool
	}{
		"nothing":       {func(*fakeProxmox) {}, true},
		"a second":      {func(f *fakeProxmox) { f.data[at+"/status/current"].(obj)["uptime"] = 3601 }, true},
		"started again": {func(f *fakeProxmox) { f.data[at+"/status/current"].(obj)["uptime"] = 5 }, false},
		"edited":        {func(f *fakeProxmox) { f.data[at+"/config"].(obj)["digest"] = "other" }, false},
	} {
		f := changeable(t)
		plan, err := planOf(t, f, toolRestart, "102")
		require.NoError(t, err)
		tc.move(f)
		_, err = run(t, f, toolRestart, "102", plan.Precondition)
		if tc.holds {
			assert.NoError(t, err, name)
			continue
		}
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), name)
		assert.Empty(t, f.posts, name)
	}
}

func TestAChangeThatFailsIsSaid(t *testing.T) {
	do := func(f *fakeProxmox, tool, name string) (*pluginsdk.ToolResult, error) {
		plan, err := planOf(t, f, tool, name)
		require.NoError(t, err)
		return run(t, f, tool, name, plan.Precondition)
	}
	f := changeable(t)
	f.exit = "VM quit/powerdown failed - got timeout " + canary
	f.afterPost = func(string, obj) {}
	_, err := do(f, toolStop, "101")
	require.ErrorContains(t, err, "didn't shut down within about a minute and still runs")
	assert.Equal(t, codes.Aborted, status.Code(err))

	f.exit = "no space left on device " + canary
	_, err = do(f, toolStart, "105")
	require.ErrorContains(t, err, "could not start test (105), and it is stopped now: a disk or storage is full")

	f.exit = "OK"
	_, err = do(f, toolStart, "105")
	require.NoError(t, err)

	f.fail["/nodes/pve2/qemu/105/status/start"] = 403
	_, err = do(f, toolStart, "105")
	require.ErrorContains(t, err, "VM.PowerMgmt on that guest")
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
}

func TestAStorageThatComesFromTheGuest(t *testing.T) {
	f := changeable(t)
	f.data["/storage"].([]obj)[0]["server"] = "192.0.2.22"
	plan, err := planOf(t, f, toolStop, "102")
	require.NoError(t, err)
	assert.Equal(t, []string{"The storage nas comes from this guest and is gone while it is down"}, plan.Warnings)
	f.data["/storage"].([]obj)[0]["server"] = "Media.home.example"
	plan, err = planOf(t, f, toolRestart, "101")
	require.NoError(t, err)
	assert.Len(t, plan.Warnings, 1)
	plan, err = planOf(t, f, toolRestart, "103")
	require.NoError(t, err)
	assert.Equal(t, []string{"Its guest agent doesn't answer, so it shuts down only if the system in it reacts to the power button"}, plan.Warnings)
}

func TestWhereMarmotRuns(t *testing.T) {
	const (
		inVM = "flags : fpu hypervisor lahf_lm"
		bare = "flags : fpu lahf_lm"
		pve  = "7.0.4-1-pve"
		own  = "970 957 259:8 /var/lib/docker/containers/ab/hosts /etc/hosts rw,relatime - ext4 "
	)
	vm := func(id string, cores int) (*resource, *guestConfig) {
		var n number
		_ = n.UnmarshalJSON([]byte(id))
		return &resource{Type: kindVM, VMID: n, Status: "running"}, &guestConfig{Cores: number(cores), macs: []string{"bc:24:11:00:00:01"}}
	}
	ct := func(id string) (*resource, *guestConfig) {
		g, conf := vm(id, 4)
		g.Type = kindCT
		return g, conf
	}
	g4, c4 := vm("101", 4)
	g2, c2 := vm("103", 2)
	hot, hotConf := vm("105", 2)
	hotConf.Hotplug = "network,cpu"
	t1, tc1 := ct("102")
	for name, tc := range map[string]struct {
		m       machine
		surely  []string
		perhaps []string
	}{
		"a machine of its own":           {seeMachine(bare, "6.8.0-generic", "0-3", own+"/dev/sda1 rw", nil), nil, nil},
		"a virtual machine":              {seeMachine(inVM, "6.8.0-generic", "0-3", own+"/dev/sda1 rw", nil), nil, []string{"101", "105"}},
		"with its network":               {seeMachine(inVM, "6.8.0-generic", "0-3", "", []string{"bc:24:11:00:00:01"}), []string{"101", "102", "103", "105"}, nil},
		"a container on LVM":             {seeMachine(bare, pve, "0-3", own+"/dev/mapper/pve-vm--102--disk--0 rw", nil), []string{"102"}, nil},
		"a container on ZFS":             {seeMachine(bare, pve, "0-3", "1 2 0:9 / / rw - zfs rpool/data/basevol-9000-disk-0/subvol-102-disk-0 rw", nil), []string{"102"}, nil},
		"another container":              {seeMachine(bare, pve, "0-3", own+"/dev/mapper/pve-vm--1102--disk--0 rw", nil), nil, nil},
		"a container on a plain disk":    {seeMachine(bare, pve, "0-3", own+"/dev/loop0 rw", nil), nil, []string{"102"}},
		"on Proxmox with others mounted": {seeMachine(bare, pve, "0-3", "1 2 0:9 / /rpool/data/subvol-102-disk-0 rw - zfs rpool/data/subvol-102-disk-0 rw", nil), nil, []string{"102"}},
		"nothing can be seen":            {seeMachine("", "", "", "", nil), nil, []string{"101", "102", "103", "105"}},
	} {
		var surely, perhaps []string
		for _, g := range []struct {
			r *resource
			c *guestConfig
		}{{g4, c4}, {t1, tc1}, {g2, c2}, {hot, hotConf}} {
			switch s, p := tc.m.isIn(g.r, g.c, g.r.Status); {
			case s:
				surely = append(surely, g.r.id())
			case p:
				perhaps = append(perhaps, g.r.id())
			}
		}
		assert.Equal(t, tc.surely, surely, name)
		assert.Equal(t, tc.perhaps, perhaps, name)
	}
	assert.Equal(t, 3, countCPUs("0,2-3\n"))
	assert.Zero(t, countCPUs("x-y"))
}

func TestMarmotsOwnGuest(t *testing.T) {
	old := thisMachine
	t.Cleanup(func() { thisMachine = old })
	at := func(m machine) { thisMachine = func() machine { return m } }
	f := changeable(t)
	told := func(id string) obj { return obj{"tools": obj{"token": toolsToken, "marmot_guest": id}} }

	at(machine{container: "102"})
	_, err := planOf(t, f, toolStop, "102", told("-"))
	require.ErrorContains(t, err, "Marmot itself runs in it", "what is certain counts, whatever the setting says")
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	at(machine{maybeVM: true, cpus: 1})
	_, err = planOf(t, f, toolStop, "103")
	require.ErrorContains(t, err, "can't tell whether it runs in web (103)")
	_, err = planOf(t, f, toolStop, "103", told("103"))
	require.ErrorContains(t, err, "Marmot itself runs in it")
	for id, says := range map[string]string{"-": "outside Proxmox", "101": "runs in docker (101)"} {
		plan, err := planOf(t, f, toolStop, "103", told(id))
		require.NoError(t, err, id)
		assert.Contains(t, plan.Warnings[0], says, "whoever approves can see a slip")
	}
	at(machine{})
	_, err = planOf(t, f, toolStop, "103", told("999"))
	require.ErrorContains(t, err, "Proxmox has none with that number", "a slip is told also where Marmot can't be seen, as on a runner")
	at(machine{maybeVM: true, cpus: 64})
	_, err = planOf(t, f, toolStop, "103")
	assert.NoError(t, err, "Marmot sees more processors than the guest has")
	assert.Empty(t, f.posts)
}
