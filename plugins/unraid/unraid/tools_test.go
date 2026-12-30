package unraid

import (
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func request(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:test@example.com", Origin: "task_run:test"}
}

func run(t *testing.T, f *fakeUnraid, tool string, params map[string]any, out any) *pluginsdk.ToolResult {
	t.Helper()
	res, err := (&Source{}).ExecuteTool(t.Context(), f.config(), request(tool, params))
	require.NoError(t, err)
	clean(t, res)
	assert.True(t, res.Untrusted)
	require.NoError(t, json.Unmarshal(res.Output, out))
	return res
}

func refused(t *testing.T, f *fakeUnraid, tool string, params map[string]any, extra ...obj) error {
	t.Helper()
	_, err := (&Source{}).ExecuteTool(t.Context(), f.config(extra...), request(tool, params))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), canary)
	return err
}

func TestArrayStatus(t *testing.T) {
	const fine = "The array is started, and Unraid reports no problem with it or the disks it lists. Unraid's API leaves out a disk that is missing from a pool, so look at Unraid's Main page for that"
	const noFacts = "Marmot can't see Unraid's counts of missing disks, which its list leaves out, and of disks it can't mount"
	for name, tc := range map[string]struct {
		change   func(*fakeUnraid)
		answer   string
		problems []string
		notKnown []string
		summary  string
	}{
		"an ordinary home": {nil, answerNone, nil, nil, fine},
		"two parity disks": {func(f *fakeUnraid) {
			f.array()["parities"] = []obj{parityOf("parity"), parityOf("parity2")}
			f.vars()["mdNumDisabled"] = 0
		}, answerNone, nil, nil, fine},
		"no parity": {func(f *fakeUnraid) {
			f.array()["parities"] = []obj{}
			f.vars()["mdNumDisabled"] = 2
		}, answerNone, nil, nil, fine + ". Unraid lists no parity disk, so what is on a disk is lost when it fails. If there was one, it is missing"},
		"only pools": {func(f *fakeUnraid) {
			f.array()["parities"], f.array()["disks"] = []obj{}, []obj{}
			f.vars()["mdNumDisabled"] = 2
		}, answerNone, nil, nil, fine},
		// Unraid's API leaves out a disk that isn't there, so only the count tells.
		"a missing disk": {func(f *fakeUnraid) {
			f.array()["disks"] = []obj{diskOf("disk1")}
			f.vars()["mdNumDisabled"] = 2
		}, answerProblems, []string{"1 disk of the array is missing or disabled and not in Unraid's list"}, nil, ""},
		"missing before the start": {func(f *fakeUnraid) {
			f.array()["state"] = "DISABLE_DISK"
			f.vars()["mdNumMissing"] = 1
		}, answerProblems, []string{"The array is stopped, and it would start without a disk", "1 disk of the array is missing or disabled and not in Unraid's list"}, nil, ""},
		"a disabled disk": {func(f *fakeUnraid) {
			f.disk("disk2")["status"] = "DISK_DSBL"
			f.vars()["mdNumDisabled"] = 2
		}, answerProblems, []string{"disk2 is disabled"}, nil, "disk2 is disabled"},
		"no right to the count": {func(f *fakeUnraid) { f.refuse[partState] = denies }, answerUnknown, nil, []string{noFacts}, "No problem in what Marmot sees, but it can't rule one out: " + noFacts + ". " + poolLimit},
		"errors":                {func(f *fakeUnraid) { f.disk("disk1")["numErrors"] = "8" }, answerProblems, []string{"disk1 has 8 errors"}, nil, ""},
		"no count of errors":    {func(f *fakeUnraid) { f.disk("disk1")["numErrors"] = nil }, answerUnknown, nil, []string{"Unraid doesn't say how many errors disk1 has"}, ""},
		"no status":             {func(f *fakeUnraid) { f.disk("disk1")["status"] = nil }, answerUnknown, nil, []string{"Unraid doesn't say the status of disk1"}, ""},
		"hot disk":              {func(f *fakeUnraid) { f.disk("disk1")["temp"] = 45 }, answerProblems, []string{"disk1 is at 45 °C, and Unraid warns from 45 °C unless you changed that"}, nil, ""},
		"warm SSD":              {func(f *fakeUnraid) { f.disk("cache")["temp"] = 59 }, answerNone, nil, nil, fine},
		"hot SSD":               {func(f *fakeUnraid) { f.disk("cache")["temp"] = 60 }, answerProblems, []string{"cache is at 60 °C, and Unraid warns from 60 °C unless you changed that"}, nil, ""},
		"no temperature":        {func(f *fakeUnraid) { f.disk("cache")["temp"] = nil }, answerNone, nil, []string{"Unraid doesn't say the temperature of cache"}, fine},
		"stopped":               {func(f *fakeUnraid) { f.array()["state"] = "STOPPED" }, answerProblems, []string{"The array is stopped"}, nil, "The array is stopped"},
		"check found errors":    {func(f *fakeUnraid) { f.data["parityHistory"].([]obj)[0]["errors"] = 3 }, answerProblems, []string{"The last parity check of 2026-12-01 found 3 errors"}, nil, ""},
		"check failed":          {func(f *fakeUnraid) { f.data["parityHistory"].([]obj)[0]["status"] = "FAILED" }, answerProblems, []string{"The last parity check of 2026-12-01 failed"}, nil, ""},
		"no history":            {func(f *fakeUnraid) { f.data["parityHistory"] = nil }, answerUnknown, nil, []string{"Unraid doesn't say how the last parity check ended"}, ""},
		"never checked": {func(f *fakeUnraid) {
			f.data["parityHistory"] = nil
			f.array()["parityCheckStatus"].(obj)["status"] = "NEVER_RUN"
		}, answerNone, nil, nil, fine},
		// A server without an array may say STOPPED or something else for it, and Unraid's page goes by the state of the file systems.
		"only pools, no array": {func(f *fakeUnraid) {
			f.array()["parities"], f.array()["disks"], f.array()["state"] = []obj{}, []obj{}, "STOPPED"
			f.vars()["mdNumDisabled"] = 0
		}, answerNone, nil, nil, fine},
		"starting":              {func(f *fakeUnraid) { f.vars()["fsState"] = "Starting" }, answerProblems, []string{"The array is starting"}, nil, ""},
		"stopped but valid":     {func(f *fakeUnraid) { f.vars()["fsState"] = "Stopped" }, answerProblems, []string{"The array is stopped"}, nil, ""},
		"maintenance":           {func(f *fakeUnraid) { f.vars()["startMode"] = "Maintenance" }, answerProblems, []string{"The array is in maintenance mode"}, nil, ""},
		"no state of the disks": {func(f *fakeUnraid) { f.vars()["fsState"] = nil }, answerUnknown, nil, []string{noFacts}, ""},
		"a disk that can't be mounted": {func(f *fakeUnraid) {
			f.disk("disk2")["fsType"], f.disk("disk2")["fsSize"], f.vars()["fsNumUnmountable"] = "auto", 0, 1
		}, answerProblems, []string{"Unraid can't mount 1 disk, so the files on it can't be reached. Those without a file system Marmot can see: disk2"}, nil, ""},
		"a pool that can't be mounted": {func(f *fakeUnraid) {
			f.disk("cache")["fsSize"], f.vars()["fsNumUnmountable"] = 0, 2
		}, answerProblems, []string{"Unraid can't mount 2 disks, so the files on them can't be reached. Those without a file system Marmot can see: cache"}, nil, ""},
		"a disk without a size":   {func(f *fakeUnraid) { f.disk("disk2")["fsSize"] = 0 }, answerUnknown, nil, []string{"Unraid doesn't say how big the file system of disk2 is, so it may not be mounted"}, ""},
		"no count of unmountable": {func(f *fakeUnraid) { f.vars()["fsNumUnmountable"] = nil }, answerUnknown, nil, []string{"Unraid doesn't say whether there are disks it can't mount"}, ""},
		"check cancelled":         {func(f *fakeUnraid) { f.data["parityHistory"].([]obj)[0]["status"] = "CANCELLED" }, answerNone, nil, nil, fine + ". The last parity check was cancelled"},
		// Unraid makes this of a history file that is empty.
		"history without a date": {func(f *fakeUnraid) {
			f.data["parityHistory"] = []obj{{"date": nil, "duration": nil, "status": "FAILED", "errors": 0}}
		}, answerUnknown, nil, []string{"Unraid doesn't say how the last parity check ended"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := home(t)
			if tc.change != nil {
				tc.change(f)
			}
			var out arrayAnswer
			res := run(t, f, toolArray, nil, &out)
			assert.Equal(t, tc.answer, out.Answer)
			assert.Equal(t, append([]string{}, tc.problems...), out.Problems)
			assert.Equal(t, append(append([]string{}, tc.notKnown...), poolLimit), out.NotKnown)
			if tc.summary != "" {
				assert.Equal(t, tc.summary, res.Summary)
			}
			assert.Equal(t, "Tower", res.Target)
		})
	}

	f := home(t)
	f.array()["parityCheckStatus"] = obj{"status": "RUNNING", "date": nil, "progress": 42}
	var out arrayAnswer
	run(t, f, toolArray, nil, &out)
	assert.Equal(t, "a check or rebuild is running at 42%", out.Parity.Now)
	assert.Equal(t, "2026-12-01", out.Parity.LastDate)
	assert.Equal(t, "not measured while the disk is at rest", out.Disks[2].Temperature)

	// STARTED alone doesn't say that the disks are mounted.
	f.refuse[partState] = denies
	run(t, f, toolArray, nil, &out)
	assert.Equal(t, "unknown", out.State)
	assert.Empty(t, out.Problems)
	was := f.array()["disks"]
	f.array()["parities"], f.array()["disks"], f.array()["state"] = []obj{}, []obj{}, "STOPPED"
	run(t, f, toolArray, nil, &out)
	assert.Equal(t, "unknown", out.State)
	f.array()["disks"] = was
	run(t, f, toolArray, nil, &out)
	assert.Equal(t, "stopped", out.State)

	f.refuse[partDisks] = denies
	assert.Equal(t, codes.FailedPrecondition, status.Code(refused(t, f, toolArray, nil)))
	assert.ErrorContains(t, refused(t, home(t), toolArray, nil, obj{"leave_out": []string{"disks"}}), "left out in the plugin's settings")
}

func TestContainerStatus(t *testing.T) {
	f := home(t)
	f.data["docker"].(obj)["containers"] = append(f.containers(),
		containerOf("loop", "EXITED", "Restarting (1) 3 seconds ago"), containerOf("sick", "RUNNING", "Up 1 hour (unhealthy)"), containerOf("paused", "PAUSED", "Up 1 hour (Paused)"))
	var out containersAnswer
	res := run(t, f, toolContainers, nil, &out)
	assert.Equal(t, []string{"backup starts by itself with the server but is exited now", "loop keeps restarting", "sick fails its own health check"}, out.Problems)
	assert.Equal(t, "2 of 6 containers are running, 1 with an update. backup starts by itself with the server but is exited now. loop keeps restarting. sick fails its own health check", res.Summary)
	require.Len(t, out.Containers, 6)
	assert.Equal(t, containerAnswer{Name: "backup", State: "exited", Status: "Exited (1) 2 hours ago", Image: "example/backup:latest", AutoStart: true, Update: "no"}, out.Containers[0])
	assert.Equal(t, answerUnknown, out.Containers[2].Update)
	assert.Len(t, out.NotKnown, 1)

	res = run(t, f, toolContainers, map[string]any{"name": "Plex"}, &out)
	assert.Equal(t, []string{"32400:32400/tcp"}, out.Containers[0].Ports)
	assert.Equal(t, []string{"appdata", "media"}, out.Containers[0].Shares)
	assert.Equal(t, "plex is running, healthy", res.Summary)
	assert.Equal(t, kindContainer, res.TargetKind)

	err := refused(t, f, toolContainers, map[string]any{"name": "jellyfin"})
	assert.Equal(t, codes.NotFound, status.Code(err))
	assert.ErrorContains(t, err, "It has backup, loop")

	f.refuse[partShares] = denies
	out = containersAnswer{}
	run(t, f, toolContainers, map[string]any{"name": "plex"}, &out)
	assert.Equal(t, []string{"the key may not read the shares, which needs the right to read SHARE"}, out.NotRead)

	f.refuse[partContainers] = [2]string{"INTERNAL_SERVER_ERROR", "connect ECONNREFUSED /var/run/docker.sock"}
	assert.ErrorContains(t, refused(t, f, toolContainers, nil), "Docker isn't running")
}

func TestShareUsage(t *testing.T) {
	f := home(t)
	var out sharesAnswer
	res := run(t, f, toolShares, nil, &out)
	assert.Equal(t, "disk2 is 98% full, with 80.0 GB left", res.Summary)
	assert.Equal(t, []spaceAnswer{{Name: "isos", Free: "2.1 TB", Full: "74%"}, {Name: "media", Free: "2.1 TB", Full: "74%", Used: []string{"plex"}}, {Name: "appdata", Free: "600 GB", Full: "40%", Used: []string{"backup", "plex"}}}, out.Shares)
	require.Len(t, out.Disks, 4)
	assert.Equal(t, spaceAnswer{Name: "disk2", Role: "data", Free: "80.0 GB", Full: "98%"}, out.Disks[0])

	// A limit set for the disk itself counts instead, and 0 turns it off.
	f.disk("disk2")["critical"], f.disk("disk1")["critical"] = 0, 50
	run(t, f, toolShares, nil, &out)
	assert.Equal(t, []string{"disk1 is 50% full, with 2.0 TB left"}, out.Problems)

	res = run(t, f, toolShares, map[string]any{"name": "Appdata"}, &out)
	assert.Equal(t, "appdata has 600 GB free, and the disks it may use are 40% full", res.Summary)
	assert.Equal(t, kindShare, res.TargetKind)
	assert.Equal(t, codes.NotFound, status.Code(refused(t, f, toolShares, map[string]any{"name": "photos"})))

	f.data["shares"].([]obj)[0]["free"] = nil
	f.disk("disk1")["critical"] = nil
	res = run(t, f, toolShares, nil, &out)
	assert.Equal(t, "Nothing is nearly full. Unraid doesn't say how full it is for media", res.Summary)

	f.array()["state"] = "STOPPED"
	assert.ErrorContains(t, refused(t, f, toolShares, nil), "while the array is stopped")
}

// A share is used by the containers with a folder of it, and those with a folder above the shares can use it too.
func TestContainersAboveTheShares(t *testing.T) {
	f := home(t)
	f.data["docker"].(obj)["containers"] = []obj{
		containerOf("files", "RUNNING", "Up 1 hour", obj{"mounts": []obj{bind("/mnt/user/"), bind("/mnt/user/media")}}), containerOf("backup", "RUNNING", "Up 1 hour", obj{"mounts": []obj{bind("/mnt/cache")}}),
		containerOf("root", "RUNNING", "Up 1 hour", obj{"mounts": []obj{bind("/")}}), containerOf("usb", "RUNNING", "Up 1 hour", obj{"mounts": []obj{bind("/mnt/disks")}}),
	}
	var out sharesAnswer
	run(t, f, toolShares, map[string]any{"name": "media"}, &out)
	assert.Equal(t, []string{"files"}, out.Shares[0].Used)
	assert.Equal(t, []string{"backup", "root"}, out.Shares[0].Reach)
	var one containersAnswer
	run(t, f, toolContainers, map[string]any{"name": "files"}, &one)
	assert.Equal(t, []string{"/mnt/user"}, one.Containers[0].Above)
}

func TestSpaceThatIsNotKnown(t *testing.T) {
	f := home(t)
	f.data["shares"] = []obj{shareOf("new", 0, 0), shareOf("packed", 1000, 0)}
	f.disk("disk2")["fsSize"], f.disk("cache")["fsSize"] = 0, nil
	var out sharesAnswer
	res := run(t, f, toolShares, nil, &out)
	assert.Equal(t, "The disks packed may use are 100% full, with 0 B left. Unraid doesn't say how full it is for new, disk2, cache", res.Summary)
	assert.Equal(t, spaceAnswer{Name: "new", Free: "unknown", Full: "unknown"}, out.Shares[1])
	for _, s := range discoverFake(t, f).Statistics {
		assert.NotContains(t, s.AssetMRN, ".new")
	}
}

func TestToolsWhenCapitalsDiffer(t *testing.T) {
	f := home(t)
	f.data["docker"].(obj)["containers"] = []obj{containerOf("Web", "RUNNING", "Up 1 hour"), containerOf("web", "EXITED", "Exited (0) 1 hour ago")}
	for asked, says := range map[string]string{"web": "web is exited", "Web": "Web is running", "WEB": "Web is running"} {
		var out containersAnswer
		assert.Equal(t, says, run(t, f, toolContainers, map[string]any{"name": asked}, &out).Summary)
		assert.Len(t, out.Containers, 1)
	}
}

func TestToolRequests(t *testing.T) {
	f := home(t)
	_, err := (&Source{}).PlanTool(t.Context(), f.config(), request(toolArray, nil))
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Error(t, refused(t, f, "restart_container", nil))
	assert.Equal(t, codes.Unauthenticated, status.Code(refused(t, f, toolArray, nil, obj{"api_key": "wrong"})))
	for _, tool := range (&Source{}).Tools() {
		assert.Equal(t, pluginsdk.RiskRead, tool.Risk)
	}
}
