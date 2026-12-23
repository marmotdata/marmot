package proxmox

import (
	"encoding/json"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func execute(t *testing.T, f *fakeProxmox, tool string, params map[string]any) (*pluginsdk.ToolResult, error) {
	t.Helper()
	res, err := (&Source{}).ExecuteTool(t.Context(), f.config(), pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:me@example.com", Origin: "task_run:1"})
	if err != nil {
		assert.NotContains(t, err.Error(), canary)
		return nil, err
	}
	data, err := json.Marshal(res)
	require.NoError(t, err)
	assert.NotContains(t, string(data), canary)
	assert.NotContains(t, string(data), secret)
	assert.True(t, res.Untrusted)
	return res, nil
}

func read[T any](t *testing.T, f *fakeProxmox, tool string, params map[string]any) (T, *pluginsdk.ToolResult) {
	t.Helper()
	res, err := execute(t, f, tool, params)
	require.NoError(t, err)
	var out T
	require.NoError(t, json.Unmarshal(res.Output, &out))
	return out, res
}

func TestManifest(t *testing.T) {
	specs := (&Source{}).Tools()
	require.NoError(t, pluginsdk.ValidateManifest(specs))
	for _, s := range specs {
		assert.True(t, s.ReadOnly(), s.Name)
		_, err := (&Source{}).PlanTool(t.Context(), nil, pluginsdk.ToolRequest{Tool: s.Name})
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
	}
}

// busy is home with backups, full storages, a failing disk and tasks that went wrong.
func busy(t *testing.T) *fakeProxmox {
	f := home(t)
	f.data["/nodes/pve1/storage"] = []obj{
		{"storage": "nas", "type": "nfs", "content": "backup,iso", "active": 1, "enabled": 1, "shared": 1, "used": 950, "total": 1000},
		{"storage": "usb", "type": "dir", "content": "backup", "active": 0, "enabled": 1, "shared": 0},
	}
	f.data["/nodes/pve1/storage/nas/content"] = []obj{
		{"volid": "nas:backup/vzdump-qemu-101-old.vma.zst", "vmid": 101, "ctime": 1766000000, "size": 5, "notes": canary},
		{"volid": "nas:backup/vzdump-qemu-101-new.vma.zst", "vmid": 101, "ctime": 1766300000, "size": 6, "notes": canary, "verification": obj{"state": "ok", "upid": canary}},
		{"volid": "nas:backup/vzdump-qemu-999.vma.zst", "vmid": 999, "ctime": 1766400000, "size": 7},
	}
	f.data["/nodes/pve1/disks/list"] = []obj{
		{"devpath": "/dev/sda", "model": "WDC ", "size": 4000, "health": "PASSED", "used": "ZFS", "serial": canary, "wwn": canary},
		{"devpath": "/dev/sdb", "model": "Old", "size": 2000, "health": "FAILED!", "serial": canary},
	}
	f.data["/nodes/pve1/disks/zfs"] = []obj{{"name": "rpool", "health": "DEGRADED"}}
	f.data["/nodes/pve1/apt/update"] = []obj{{"Package": "pve-manager", "Description": canary}, {"Package": "curl"}}
	now := time.Now().Unix()
	f.data["/nodes/pve1/tasks"] = []obj{
		{"type": "vzdump", "id": "101", "starttime": now - 500, "endtime": now - 400, "status": "command '/usr/bin/x --password " + canary + "' failed: got timeout", "user": canary + "@pam", "upid": canary},
		{"type": "vzdump", "id": "", "starttime": now - 300, "endtime": now - 200, "status": "WARNINGS: 2"},
		{"type": "qmstart", "id": "104", "starttime": now - 100, "endtime": now - 90, "status": "OK"},
	}
	f.data["/nodes/pve2/tasks"] = []obj{
		{"type": "newtask", "id": "a b " + canary, "starttime": now - 50, "status": "strange " + canary},
	}
	return f
}

func TestGuestStatus(t *testing.T) {
	f := busy(t)
	for _, asked := range []string{"101", "docker", " Docker "} {
		g, res := read[guestStatus](t, f, toolGuest, map[string]any{"name": asked})
		assert.Equal(t, "guest/101", res.Target)
		assert.Equal(t, "running", g.State)
		assert.Equal(t, "pve1", g.Node)
		assert.InDelta(t, 25, *g.CPUPercent, 0.01)
		assert.Equal(t, []snapshotAnswer{{Name: "before-update", TakenAt: "2025-12-17T19:33:20Z", IncludesMemory: true}}, g.Snapshots)
		assert.Equal(t, &backupAnswer{At: "2025-12-21T06:53:20Z", Storage: "nas", Size: 6, Verified: "ok"}, g.LastBackup)
		assert.Equal(t, []string{"backups on usb, which is not reachable"}, g.NotRead)
		assert.Equal(t, "answers", g.GuestAgent)
		assert.Equal(t, "Media.home.example", g.HostName)
		assert.True(t, *g.InBackupJob)
	}

	g, res := read[guestStatus](t, f, toolGuest, map[string]any{"name": "105"})
	assert.Equal(t, "stopped", g.State)
	assert.True(t, *g.StartAtBoot)
	assert.Nil(t, g.LastBackup)
	assert.Nil(t, g.CPUPercent)
	assert.Contains(t, res.Summary, "no backup found")

	_, err := execute(t, f, toolGuest, map[string]any{"name": "web"})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.ErrorContains(t, err, "103 on pve2, 104 on pve2")
	_, err = execute(t, f, toolGuest, map[string]any{"name": "nobody"})
	assert.Equal(t, codes.NotFound, status.Code(err))

	f.fail["/nodes/pve1/qemu/101/agent/get-host-name"] = 500
	f.fail["/nodes/pve1/qemu/101/snapshot"] = 500
	g, _ = read[guestStatus](t, f, toolGuest, map[string]any{"name": "101"})
	assert.Equal(t, "switched on but doesn't answer", g.GuestAgent)
	assert.Contains(t, g.NotRead, "snapshots")
}

func TestToolsWhileANodeIsDown(t *testing.T) {
	f := busy(t)
	f.data["/cluster/status"].([]obj)[1]["online"] = 0
	g, res := read[guestStatus](t, f, toolGuest, map[string]any{"name": "103"})
	assert.False(t, g.NodeUp)
	assert.Contains(t, res.Summary, "is on pve2, which is down")

	n, _ := read[nodesStatus](t, f, toolNode, nil)
	assert.Contains(t, n.Problems, "pve2 is down")
	tasks, _ := read[tasksAnswer](t, f, toolTasks, nil)
	assert.Equal(t, []string{"pve2, which is down"}, tasks.NotRead)
}

func TestNodeStatus(t *testing.T) {
	f := busy(t)
	n, res := read[nodesStatus](t, f, toolNode, nil)
	assert.Equal(t, "cluster/home", res.Target)
	assert.Equal(t, []string{
		"pve1: the storage nas is 95% full", "pve1: the storage usb is not reachable", "pve1: the disk /dev/sdb reports FAILED!", "pve1: the ZFS pool rpool is DEGRADED",
	}, n.Problems)
	require.Len(t, n.Nodes, 2)
	assert.Equal(t, 2, *n.Nodes[0].UpdatesAvailable)
	assert.Equal(t, []float64{0.42, 0.3, 0.25}, n.Nodes[0].Load)

	f.fail["/nodes/pve2/disks/list"] = 500
	n, res = read[nodesStatus](t, f, toolNode, map[string]any{"name": "PVE2"})
	assert.Equal(t, "node/pve2", res.Target)
	assert.Equal(t, []string{"disks"}, n.Nodes[0].NotRead)
	_, err := execute(t, f, toolNode, map[string]any{"name": "pve3"})
	require.Equal(t, codes.NotFound, status.Code(err))
}

func TestRecentTasks(t *testing.T) {
	out, res := read[tasksAnswer](t, busy(t), toolTasks, map[string]any{"hours": 48})
	assert.Equal(t, "2 tasks failed and 1 ended with warnings in the last 48 hours", res.Summary)
	require.Len(t, out.Tasks, 3)
	assert.Equal(t, "newtask", out.Tasks[0].Task)
	assert.Empty(t, out.Tasks[0].About)
	assert.Equal(t, "open the task in Proxmox to read why", out.Tasks[0].Problem)
	assert.Equal(t, "finished with warnings", out.Tasks[1].Result)
	assert.Equal(t, "docker (101)", out.Tasks[2].About)
	assert.Equal(t, "backup", out.Tasks[2].Task)
	assert.Equal(t, "something took too long to answer or was in use", out.Tasks[2].Problem)
}
