package docker

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func request(tool string, params obj) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:me@example.com", Origin: "task_run:1"}
}

func read[T any](t *testing.T, f *fakeDocker, tool string, params obj) (T, *pluginsdk.ToolResult) {
	t.Helper()
	res, err := (&Source{}).ExecuteTool(t.Context(), f.config(), request(tool, params))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	assert.Equal(t, kindContainer, res.TargetKind)
	var out T
	require.NoError(t, json.Unmarshal(res.Output, &out))
	return out, res
}

// frame builds one frame of Docker's log stream; 1 is stdout and 2 stderr.
func frame(stream byte, text string) []byte {
	out := binary.BigEndian.AppendUint32([]byte{stream, 0, 0, 0}, uint32(len(text))) //nolint:gosec // G115: short test text
	return append(out, text...)
}

func TestManifestIsValid(t *testing.T) {
	specs := (&Source{}).Tools()
	require.NoError(t, pluginsdk.ValidateManifest(specs))
	require.Len(t, specs, 3)
	for _, s := range specs {
		assert.True(t, s.ReadOnly(), s.Name)
	}
	_, err := (&Source{}).PlanTool(t.Context(), nil, request(toolStatus, nil))
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestContainerStatus(t *testing.T) {
	f := home(t)
	got, res := read[containerStatus](t, f, toolStatus, obj{"container": "media-db-1"})
	assert.Equal(t, "container/media-db-1", res.Target)
	assert.Equal(t, "running", got.State)
	assert.Equal(t, 7, got.RestartCount)
	assert.Equal(t, []string{"PATH"}, got.EnvironmentNames)
	assert.Equal(t, "compose", got.ManagedBy[0].Manager)
	assert.Nil(t, got.ExitCode, "it never exited")
	assert.Nil(t, got.FinishedAt)
	assert.Equal(t, "2026-12-01T10:00:00Z", got.StartedAt.Format("2006-01-02T15:04:05Z07:00"))

	f.containers[1]["State"] = obj{"Status": "running", "ExitCode": 0, "StartedAt": "2026-12-01T10:00:00Z", "FinishedAt": "2026-12-01T09:59:59Z"}
	again, _ := read[containerStatus](t, f, toolStatus, obj{"container": strings.TrimPrefix(f.containers[1]["Name"].(string), "/")})
	assert.Nil(t, again.ExitCode, "Docker forgot it when the container started again")
	assert.NotNil(t, again.FinishedAt)

	// The catalog and the tool decide by the same function what manages a container.
	for _, a := range discoverFake(t, f).Assets {
		if *a.Name == "media-db-1" {
			assert.Equal(t, metadataOf(struct {
				M []manager `json:"managed_by"`
			}{got.ManagedBy})["managed_by"], a.Metadata["managed_by"])
		}
	}
}

func TestOnlyANameIsRead(t *testing.T) {
	f := home(t)
	for name, code := range map[string]codes.Code{"c2": codes.NotFound, "nobody": codes.NotFound} {
		_, err := (&Source{}).ExecuteTool(t.Context(), f.config(), request(toolStatus, obj{"container": name}))
		assert.Equal(t, code, status.Code(err), name)
	}
	before := len(f.calls)
	for _, name := range []string{"", "../info", "a/b", "a?b=c", "a b", "-a", "a%2fb"} {
		_, err := (&Source{}).ExecuteTool(t.Context(), f.config(), request(toolStatus, obj{"container": name}))
		assert.Error(t, err, name)
	}
	assert.Len(t, f.calls, before, "a bad name reached Docker")
}

func TestNoSecretInReads(t *testing.T) {
	f := home(t)
	plantSecrets(f)
	f.logs = bytes.Join([][]byte{
		frame(1, "ready\n"), frame(2, "password="+canary+"\n"), frame(1, "db postgres://a:"+canary+"@db/x\n"),
		frame(1, "-----BEGIN PRIVATE KEY-----\n"), frame(1, canary+"\n"), frame(1, "-----END PRIVATE KEY-----\n"), frame(1, "done\n"),
	}, nil)
	st, res := read[containerStatus](t, f, toolStatus, obj{"container": "leaky"})
	assert.NotContains(t, string(res.Output)+res.Summary, canary)
	assert.Equal(t, "its command could not be run", st.Error)
	assert.Equal(t, 127, *st.ExitCode)
	assert.Equal(t, 4, st.LastProbe.FailuresInARow)
	assert.Equal(t, 1, st.LastProbe.ExitCode)
	assert.Contains(t, st.EnvironmentNames, "PASSWORD")

	logs, res := read[containerLogs](t, f, toolLogs, obj{"container": "leaky", "tail_lines": 50})
	assert.NotContains(t, string(res.Output), canary)
	assert.True(t, logs.Redacted)
	assert.False(t, logs.Truncated)
	assert.Equal(t, []string{"ready", "password=[REDACTED]", "db postgres://a:[REDACTED]@db/x", "[REDACTED]", "[REDACTED]", "[REDACTED]", "done"}, logs.Lines)

	f.fail["/containers/s1/logs"] = refusal{501, "configured logging driver does not support reading, token=" + canary}
	_, err := (&Source{}).ExecuteTool(t.Context(), f.config(), request(toolLogs, obj{"container": "leaky", "tail_lines": 5}))
	require.ErrorContains(t, err, "log driver keeps nothing to read")
	assert.NotContains(t, err.Error(), canary)
}

func TestLogsAsksForWhatItNeeds(t *testing.T) {
	f := home(t)
	read[containerLogs](t, f, toolLogs, obj{"container": "vpn", "tail_lines": 5})
	assert.Equal(t, "GET /v1.52/containers/c3/logs?stderr=true&stdout=true&tail=5", f.calls[len(f.calls)-1])
	read[containerLogs](t, f, toolLogs, obj{"container": "vpn", "tail_lines": 5, "since_minutes": 10})
	assert.Regexp(t, `logs\?since=\d{10}&stderr=true&stdout=true&tail=5$`, f.calls[len(f.calls)-1])
	for _, params := range []obj{{"container": "vpn"}, {"container": "vpn", "tail_lines": 0}, {"container": "vpn", "tail_lines": 201}, {"container": "vpn", "tail_lines": 1, "since_minutes": 1441}} {
		_, err := (&Source{}).ExecuteTool(t.Context(), f.config(), request(toolLogs, params))
		assert.Error(t, err, "%v", params)
	}
}

func TestLogsOfATerminal(t *testing.T) {
	f := newFake(t)
	f.containers = []obj{container("c1", "tty", "a", nil, func(c obj) { c["Config"].(obj)["Tty"] = true })}
	f.logs = []byte("\x1b[32mgreen\x1b[0m\r\nlast without an end")
	got, _ := read[containerLogs](t, f, toolLogs, obj{"container": "tty", "tail_lines": 5})
	assert.Equal(t, []string{"green", "last without an end"}, got.Lines)
}

func TestReadLogLinesBounds(t *testing.T) {
	long := strings.Repeat("a", 3*maxLogScan)
	got, err := readLogLines(strings.NewReader(long+"\nshort\n"), 10)
	require.NoError(t, err)
	require.Len(t, got.Lines, 2)
	assert.Len(t, got.Lines[0], maxLogLine)
	assert.Equal(t, "short", got.Lines[1])
	assert.True(t, got.Truncated)

	// The newest lines are the ones kept.
	var b strings.Builder
	for i := range maxTailLines {
		fmt.Fprintf(&b, "%d %s\n", i, strings.Repeat("<", maxLogLine-10))
	}
	got, err = readLogLines(strings.NewReader(b.String()), maxTailLines)
	require.NoError(t, err)
	assert.True(t, got.Truncated)
	assert.True(t, strings.HasPrefix(got.Lines[len(got.Lines)-1], "199 "))
	data, err := json.Marshal(got)
	require.NoError(t, err)
	assert.Less(t, len(data), pluginsdk.MaxReadOutputBytes)

	got, err = readLogLines(strings.NewReader("a\n\nb"), 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "", "b"}, got.Lines)

	// The window can open in the middle of a private key.
	got, err = readLogLines(strings.NewReader(canary+"\n-----END RSA PRIVATE KEY-----\nafter\n"), 10)
	require.NoError(t, err)
	assert.Equal(t, []string{redactedMark, redactedMark, "after"}, got.Lines)
}

func TestUnframe(t *testing.T) {
	// A long line comes in several frames, and a stream can stop inside one.
	data := bytes.Join([][]byte{frame(1, "one "), frame(1, "line\n"), frame(2, ""), frame(2, "error\n"), {1, 0, 0}}, nil)
	got, err := readLogLines(&unframe{r: bytes.NewReader(data)}, 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"one line", "error"}, got.Lines)
	_, err = readLogLines(&unframe{r: strings.NewReader("this is not a frame")}, 10)
	assert.ErrorContains(t, err, "did not send a Docker log stream")
}

func TestContainerStats(t *testing.T) {
	f := home(t)
	f.stats = obj{
		"cpu_stats":    obj{"cpu_usage": obj{"total_usage": 300}, "system_cpu_usage": 2000, "online_cpus": 4},
		"precpu_stats": obj{"cpu_usage": obj{"total_usage": 200}, "system_cpu_usage": 1000},
		"memory_stats": obj{"usage": 600, "limit": 1000, "stats": obj{"inactive_file": 100}},
		"pids_stats":   obj{"current": 3},
		"networks":     obj{"eth0": obj{"rx_bytes": 10, "tx_bytes": 20}, "eth1": obj{"rx_bytes": 1, "tx_bytes": 2}},
		"blkio_stats":  obj{"io_service_bytes_recursive": []obj{{"op": "read", "value": 5}, {"op": "Write", "value": 7}}},
	}
	got, _ := read[containerStats](t, f, toolStats, obj{"container": "vpn"})
	assert.Equal(t, containerStats{Container: "vpn", CPUPercent: 40, MemoryBytes: 500, MemoryLimit: 1000, MemoryPercent: 50, NetworkReceived: 11, NetworkSent: 22, DiskRead: 5, DiskWritten: 7, Processes: 3}, got)

	// Rootless Docker without systemd says 0 of 0.
	f.stats["memory_stats"] = obj{"usage": 0, "limit": 0}
	_, res := read[containerStats](t, f, toolStats, obj{"container": "vpn"})
	assert.Contains(t, res.Summary, "memory use is not measured")
	assert.NotContains(t, string(res.Output), "memory")

	_, err := (&Source{}).ExecuteTool(t.Context(), f.config(), request(toolStats, obj{"container": "torrent"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.ErrorContains(t, err, "torrent is exited")
}

func TestToolsOverTheProtocol(t *testing.T) {
	bin := plugintest.Build(t, "..")
	res, err := bin.ExecuteTool(t.Context(), home(t).config(), request(toolStatus, obj{"container": "vpn"}))
	require.NoError(t, err)
	assert.Contains(t, string(res.Output), `"state":"running"`)
}
