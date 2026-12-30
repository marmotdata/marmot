package truenas

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func execute(t *testing.T, f *fake, tool string, params obj) (*pluginsdk.ToolResult, error) {
	t.Helper()
	res, err := (&Source{}).ExecuteTool(t.Context(), f.config(), pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:test@example.com", Origin: "task_run:test"})
	if err != nil {
		require.NotContains(t, err.Error(), canary)
		return nil, err
	}
	require.True(t, res.Untrusted)
	require.LessOrEqual(t, len(res.Output), maxOutput)
	require.NotContains(t, string(res.Output)+res.Summary, canary)
	require.NotContains(t, string(res.Output)+res.Summary, "MARMOTKEY")
	return res, nil
}

func read(t *testing.T, f *fake, tool string, params obj) (obj, string) {
	t.Helper()
	res, err := execute(t, f, tool, params)
	require.NoError(t, err)
	var out obj
	require.NoError(t, json.Unmarshal(res.Output, &out))
	return out, res.Summary
}

func items(out obj, key string) []any {
	l, _ := out[key].(obj)
	if l == nil {
		return nil
	}
	return l["items"].([]any)
}

func TestHealth(t *testing.T) {
	f := newFake(t)
	out, summary := read(t, f, toolHealth, nil)
	assert.Equal(t, []any{
		obj{"level": "CRITICAL", "class": "VolumeStatus", "since": "2026-12-22", "text": "Pool fast state is DEGRADED"},
		obj{"level": "WARNING", "class": "ScrubPaused", "since": "2026-12-20", "text": "Scrub of tank is paused & waits"},
	}, items(out, "alerts"))
	assert.Equal(t, []any{obj{"name": "fast", "problem": "its state is DEGRADED"}}, items(out, "pools"))
	assert.Equal(t, []any{obj{"name": "media to fast", "problem": "its last run failed"}}, items(out, "replication_tasks"))
	assert.Equal(t, []any{obj{"name": "old", "problem": "it has crashed"}}, items(out, "apps"))
	assert.Equal(t, []any{obj{"name": "jellyfin", "problem": "can be updated from 1.2.0 to 1.3.0"}}, items(out, "app_updates"))
	assert.Equal(t, []any{"tank/Photo Album", "tank/vm", "tank/vm/home assistant"}, items(out, "datasets_without_snapshot_or_replication_task"))
	assert.Equal(t, "2 active alerts, 1 pool with a problem (fast), 1 failed replication task (media to fast), 1 app with a problem (old), 1 app update (jellyfin), 3 datasets without a snapshot or replication task", summary)
	assert.NotContains(t, out, "not_read")

	f.refuse["alert.list"], f.answers["docker.status"] = "EACCES", obj{"status": "FAILED"}
	out, summary = read(t, f, toolHealth, nil)
	assert.Len(t, out["not_read"], 2)
	assert.True(t, strings.HasPrefix(summary, "Not everything could be read. Marmot can't read the apps, because the apps service of TrueNAS isn't running. Marmot can't read the alerts"), summary)

	quiet := newFake(t)
	quiet.answers["alert.list"] = []obj{}
	quiet.items["app.query"], quiet.items["replication.query"] = []obj{}, []obj{}
	quiet.items["pool.query"], quiet.items["pool.dataset.query"] = quiet.items["pool.query"][:1], quiet.items["pool.dataset.query"][:2]
	out, summary = read(t, quiet, toolHealth, nil)
	assert.Empty(t, out)
	assert.Equal(t, "Nothing needs attention", summary)
}

func TestPoolStatus(t *testing.T) {
	f := newFake(t)
	out, summary := read(t, f, toolPool, obj{"name": "tank"})
	assert.Equal(t, "tank is healthy. It is 75% full. Last check: scrub finished on 2026-12-07 with 0 errors", summary)
	disks := items(out, "disks")
	require.Len(t, disks, 3)
	assert.Equal(t, obj{"device": "sdb", "serial": "WD-2", "model": "WDC WD40", "celsius": 33.5, "state": "ONLINE", "read_errors": 0.0, "write_errors": 0.0, "checksum_errors": 2.0}, disks[1])
	assert.NotContains(t, disks[2], "celsius")

	out, summary = read(t, f, toolPool, obj{"name": "fast"})
	assert.Equal(t, "fast has a problem: its state is DEGRADED. Disks that don't work: nvme1n1 (FAULTED). It is 10% full", summary)
	assert.Equal(t, "FAULTED", items(out, "disks")[1].(obj)["state"])

	f.refuse["disk.temperatures"] = "EACCES"
	out, _ = read(t, f, toolPool, obj{"name": "tank"})
	assert.Contains(t, out["not_read"].([]any)[0], "the temperatures")
	_, err := execute(t, f, toolPool, obj{"name": "tnak"})
	require.ErrorContains(t, err, `there is no pool called "tnak". There is fast, tank`)
	assert.Equal(t, codes.NotFound, status.Code(err))
	f.refuse["pool.query"] = "EACCES"
	_, err = execute(t, f, toolPool, obj{"name": "tank"})
	require.ErrorContains(t, err, "Marmot can't read the pools")
}

func TestDatasetUsage(t *testing.T) {
	f := newFake(t)
	for _, name := range []string{"tank/media", "/mnt/tank/media", "/mnt/tank/media/"} {
		out, summary := read(t, f, toolDataset, obj{"name": name})
		assert.Equal(t, "tank/media uses 3.9 KiB: 2.9 KiB of its own data, 1000 B in snapshots and 0 B below it", summary)
		assert.Equal(t, 14.0, out["snapshots"])
		assert.Equal(t, []any{"every day at 03:00, kept for 2 weeks"}, out["snapshot_schedules"])
		assert.ElementsMatch(t, []any{"Share Media", "Share /mnt/tank/media/films", "App jellyfin", "LXC Container pihole"}, items(out, "used_by"))
		assert.Contains(t, out["note"], "only while it runs: old")
	}
	out, summary := read(t, f, toolDataset, obj{"name": "tank"})
	assert.Equal(t, []any{obj{"name": "tank/media", "used_bytes": 4000.0}, obj{"name": "tank/Photo Album", "used_bytes": 900.0}, obj{"name": "tank/vm", "used_bytes": 500.0}}, items(out, "largest_below_it"))
	assert.Contains(t, summary, "The largest below it is tank/media with 3.9 KiB")
	_, summary = read(t, f, toolDataset, obj{"name": "tank/vm"})
	assert.Contains(t, summary, "No snapshot or replication task covers it")
	_, err := execute(t, f, toolDataset, obj{"name": "tank/x"})
	require.ErrorContains(t, err, `there is no dataset called "tank/x". There is fast, tank`)
}

func TestAppStatus(t *testing.T) {
	f := newFake(t)
	out, summary := read(t, f, toolApp, obj{"name": "Jellyfin"})
	assert.Equal(t, "jellyfin is running. It can be updated from 1.2.0 to 1.3.0", summary)
	assert.Equal(t, []any{obj{"service": "jellyfin", "state": "running", "image": "jellyfin/jellyfin:10.11.1"}}, items(out, "containers"))
	out, summary = read(t, f, toolApp, obj{"name": "old"})
	assert.Equal(t, "old has crashed", summary)
	assert.Contains(t, out["note"], "only while it runs")
	f.answers["docker.status"] = obj{"status": "STOPPED"}
	_, err := execute(t, f, toolApp, obj{"name": "old"})
	require.ErrorContains(t, err, "isn't running")
}

func TestAnswersOfALargeServer(t *testing.T) {
	f := newFake(t)
	for i := range 3000 {
		f.items["pool.dataset.query"] = append(f.items["pool.dataset.query"], zfs(fmt.Sprintf("tank/vm/%s%d", strings.Repeat("x", 180), i), "FILESYSTEM", "", "9", "9", "0", "0"))
	}
	alerts := f.answers["alert.list"].([]obj)
	for range 300 {
		alerts = append(alerts, obj{"klass": "Long", "level": "WARNING", "text": strings.Repeat("é", 900), "datetime": date("2026-12-20T10:00:00Z")})
	}
	f.answers["alert.list"] = alerts
	out, summary := read(t, f, toolHealth, nil)
	assert.Equal(t, 302.0, out["alerts"].(obj)["count"])
	assert.Equal(t, 3003.0, out["datasets_without_snapshot_or_replication_task"].(obj)["count"])
	assert.LessOrEqual(t, len(summary), 1000)
	out, _ = read(t, f, toolDataset, obj{"name": "tank/vm"})
	assert.Equal(t, 3001.0, out["largest_below_it"].(obj)["count"])
}

func TestToolsOnlyRead(t *testing.T) {
	f := newFake(t)
	for _, tool := range (&Source{}).Tools() {
		assert.Equal(t, pluginsdk.ReversibilityReadOnly, tool.Reversibility)
		name := map[string]string{toolPool: "tank", toolDataset: "tank", toolApp: "old"}[tool.Name]
		params := obj{}
		if name != "" {
			params["name"] = name
		}
		before := f.signIns
		_, err := execute(t, f, tool.Name, params)
		require.NoError(t, err)
		assert.Equal(t, before+1, f.signIns, "a tool signs in once")
	}
	for _, call := range f.calls {
		_, verb, _ := strings.Cut(call, ".")
		if i := strings.LastIndex(verb, "."); i >= 0 {
			verb = verb[i+1:]
		}
		assert.True(t, slices.Contains([]string{"query", "info", "ip_in_use", "status", "config", "temperatures", "snapshot_count", "list", "login_ex"}, verb), call)
	}
}

func TestAnswersAboutBrokenThings(t *testing.T) {
	f := newFake(t)
	f.edit("pool.query", "fast", obj{"topology": obj{"data": []obj{{"type": "MIRROR", "status": "DEGRADED", "children": []obj{member("nvme0n1", "ONLINE", 0), {"type": "DISK", "disk": nil, "status": "UNAVAIL", "children": []obj{}}}}}, "spare": []obj{member("sdz", "AVAIL", 0)}}})
	out, summary := read(t, f, toolPool, obj{"name": "fast"})
	assert.Equal(t, "fast has a problem: its state is DEGRADED. Disks that don't work: a missing disk (UNAVAIL). It is 10% full", summary)
	assert.Contains(t, fmt.Sprint(items(out, "disks")), "a missing disk")

	jellyfin := f.items["app.query"][0]["active_workloads"].(obj)["container_details"].([]obj)[0]
	jellyfin["state"] = "crashed"
	_, summary = read(t, f, toolApp, obj{"name": "jellyfin"})
	assert.Contains(t, summary, "jellyfin is running, but its container jellyfin has crashed")
	out, _ = read(t, f, toolHealth, nil)
	assert.Contains(t, items(out, "apps"), any(obj{"name": "jellyfin", "problem": "its container jellyfin has crashed"}))

	f.items["sharing.smb.query"] = append(f.items["sharing.smb.query"], obj{"name": "Everything", "path": "/mnt/tank", "enabled": true})
	out, _ = read(t, f, toolDataset, obj{"name": "tank/media"})
	assert.Contains(t, items(out, "used_by"), "Share Everything (through /mnt/tank)")

	f.edit("pool.query", "fast", obj{"status": "OFFLINE", "healthy": false, "topology": nil, "size": nil, "allocated": nil, "free": nil})
	f.items["pool.dataset.query"] = f.items["pool.dataset.query"][:6]
	const offline = "Marmot can't read the datasets of the pool fast, because the pool is offline."
	for _, name := range []string{"fast/backup", "/mnt/fast/backup", "fast"} {
		_, err := execute(t, f, toolDataset, obj{"name": name})
		require.ErrorContains(t, err, offline)
	}
	out, _ = read(t, f, toolDataset, obj{"name": "tank/media"})
	assert.Equal(t, []any{offline}, out["not_read"])
	_, summary = read(t, f, toolPool, obj{"name": "fast"})
	assert.Contains(t, summary, "it is offline")
	_, err := execute(t, f, toolApp, obj{"name": "jellyfin"})
	require.NoError(t, err)
}

func TestLongReplicationTask(t *testing.T) {
	f := newFake(t)
	var sources []string
	for i := range 120 {
		sources = append(sources, fmt.Sprintf("tank/%s%d", strings.Repeat("s", 180), i))
	}
	f.edit("replication.query", "media to fast", obj{"source_datasets": append(sources, "tank/media")})
	out, _ := read(t, f, toolDataset, obj{"name": "tank/media"})
	assert.Equal(t, []any{"fast/backup/media"}, out["replicated_to"])
}

func TestHealthSummaryOfManyOfflinePools(t *testing.T) {
	f := newFake(t)
	for i := range 40 {
		f.items["pool.query"] = append(f.items["pool.query"], obj{"name": fmt.Sprintf("%s%d", strings.Repeat("p", 200), i), "status": "OFFLINE"})
		f.items["replication.query"] = append(f.items["replication.query"], obj{"name": strings.Repeat("r", 200), "enabled": true, "state": "ERROR"})
		f.items["app.query"] = append(f.items["app.query"], obj{"name": strings.Repeat("a", 200), "state": "CRASHED"})
	}
	out, summary := read(t, f, toolHealth, nil)
	assert.Len(t, out["not_read"], 40)
	assert.LessOrEqual(t, len(summary), 1000)
	out, _ = read(t, f, toolPool, obj{"name": "tank"})
	assert.NotContains(t, out, "not_read")
}
