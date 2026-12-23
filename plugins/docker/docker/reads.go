package docker

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// maxNote bounds an error text or a health check's output, in bytes.
	maxNote = 512
	// maxLogLine cuts each line after redaction, and maxLogScan is how much of one is read before that, so a secret that straddles the cut is still seen whole.
	maxLogLine = 2 << 10
	maxLogScan = 8 << 10
	// maxLogBytes bounds all lines together as they are sent, well under what the SDK lets a read return.
	maxLogBytes = 128 << 10
	// maxLogFetch bounds what is read from Docker at all.
	maxLogFetch = 32 << 20
)

type containerStatus struct {
	Container        string       `json:"container"`
	State            string       `json:"state"`
	ExitCode         *int         `json:"last_exit_code,omitempty"`
	OutOfMemory      bool         `json:"killed_out_of_memory,omitempty"`
	Error            string       `json:"error,omitempty"`
	StartedAt        *time.Time   `json:"started_at,omitempty"`
	FinishedAt       *time.Time   `json:"last_finished_at,omitempty"`
	RestartCount     int          `json:"restart_count"`
	RestartPolicy    string       `json:"restart_policy"`
	Health           string       `json:"health"`
	LastProbe        *probeResult `json:"last_health_check,omitempty"`
	Image            string       `json:"image"`
	ImageID          string       `json:"image_id"`
	Ports            []string     `json:"ports,omitempty"`
	Mounts           []string     `json:"mounts,omitempty"`
	Networks         []string     `json:"networks,omitempty"`
	EnvironmentNames []string     `json:"environment_names,omitempty"`
	ManagedBy        []manager    `json:"managed_by"`
}

type probeResult struct {
	At             *time.Time `json:"at,omitempty"`
	ExitCode       int        `json:"exit_code"`
	FailuresInARow int        `json:"failures_in_a_row"`
	Output         string     `json:"output,omitempty"`
}

func (c *client) containerStatus(ctx context.Context, info *containerInfo) (any, string, error) {
	items, err := c.containers(ctx)
	if err != nil {
		return nil, "", err
	}
	st := info.State
	out := &containerStatus{
		Container: info.Name, State: st.Status, OutOfMemory: st.OOMKilled,
		Error:     cleanText(withoutCommand(st.Error, append([]string{info.Path}, info.Args...)), maxNote),
		StartedAt: when(st.StartedAt), FinishedAt: when(st.FinishedAt),
		RestartCount: info.RestartCount, RestartPolicy: info.restartPolicy(), Health: info.health(),
		Image: info.Config.Image, ImageID: info.Image, Ports: info.ports(), Mounts: info.mounts(), Networks: info.networks(),
		EnvironmentNames: envNames(info.Config.Env),
		ManagedBy:        managedBy(info.Config.Labels, watchtowerRuns(items)),
	}
	if out.ManagedBy == nil {
		out.ManagedBy = []manager{}
	}
	// Docker keeps the last exit code while a container runs again, and says 0 for one that never exited.
	if out.FinishedAt != nil || st.ExitCode != 0 {
		out.ExitCode = &st.ExitCode
	}
	if h := st.Health; h != nil && len(h.Log) > 0 {
		last := h.Log[len(h.Log)-1]
		var test []string
		if info.Config.Healthcheck != nil && len(info.Config.Healthcheck.Test) > 1 {
			test = info.Config.Healthcheck.Test[1:]
		}
		out.LastProbe = &probeResult{At: when(last.End), ExitCode: last.ExitCode, FailuresInARow: h.FailingStreak, Output: cleanText(withoutCommand(last.Output, test), maxNote)}
	}
	return out, fmt.Sprintf("%s is %s, restarted %d times", info.Name, st.Status, info.RestartCount), nil
}

// when leaves out the year 1 that Docker sends for a time that has not come.
func when(t time.Time) *time.Time {
	if t.Year() <= 1 {
		return nil
	}
	t = t.UTC().Truncate(time.Second)
	return &t
}

type containerLogs struct {
	Container string   `json:"container"`
	Lines     []string `json:"lines"`
	// Redacted says something that looked like a credential was replaced, and Truncated that a line was cut or older lines were left out for their size.
	Redacted  bool `json:"redacted"`
	Truncated bool `json:"truncated"`
}

func (c *client) containerLogs(ctx context.Context, info *containerInfo, req pluginsdk.ToolRequest) (any, string, error) {
	tail, _ := req.IntParam("tail_lines")
	query := url.Values{"stdout": {"true"}, "stderr": {"true"}, "tail": {strconv.FormatInt(tail, 10)}}
	if minutes, ok := req.IntParam("since_minutes"); ok {
		query.Set("since", strconv.FormatInt(time.Now().Add(-time.Duration(minutes)*time.Minute).Unix(), 10))
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	body, err := c.open(ctx, "/containers/"+info.ID+"/logs", query)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = body.Close() }()
	var stream io.Reader = io.LimitReader(body, maxLogFetch)
	// Without a terminal Docker frames the two streams into one; with one there is a single plain stream.
	if !info.Config.Tty {
		stream = &unframe{r: stream}
	}
	out, err := readLogLines(stream, int(tail))
	if err != nil {
		return nil, "", fmt.Errorf("reading the logs of %s: %w", info.Name, err)
	}
	out.Container = info.Name
	return out, fmt.Sprintf("%d lines from %s", len(out.Lines), info.Name), nil
}

// unframe joins the payloads of Docker's framed log stream: each frame has an 8 byte header, whose last four bytes are the payload's length.
type unframe struct {
	r    io.Reader
	left uint32
}

func (u *unframe) Read(p []byte) (int, error) {
	for u.left == 0 {
		var header [8]byte
		if _, err := io.ReadFull(u.r, header[:]); err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) {
				err = io.EOF
			}
			return 0, err
		}
		if header[0] > 3 || header[1]|header[2]|header[3] != 0 {
			return 0, errors.New("the endpoint did not send a Docker log stream")
		}
		u.left = binary.BigEndian.Uint32(header[4:])
	}
	if uint32(min(len(p), math.MaxInt32)) > u.left { //nolint:gosec // G115: bounded by min
		p = p[:u.left]
	}
	n, err := u.r.Read(p)
	u.left -= uint32(n) //nolint:gosec // G115: n is at most left
	return n, err
}

// readLogLines redacts each line before anything else is done with it, cuts it, and keeps the newest ones that fit.
func readLogLines(r io.Reader, tail int) (*containerLogs, error) {
	out := &containerLogs{Lines: []string{}}
	br := bufio.NewReaderSize(r, maxLogScan)
	var red redactor
	for {
		line, cut, err := readLine(br)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if err == nil || line != "" {
			clean, changed, ended := red.line(line)
			if ended {
				// The key began before the first line read, so all lines so far are its body.
				for i := range out.Lines {
					out.Lines[i] = redactedMark
				}
			}
			clean = stripControl(clean)
			if cut || len(clean) > maxLogLine {
				clean, cut = capText(clean, maxLogLine), true
			}
			out.Redacted = out.Redacted || changed
			out.Truncated = out.Truncated || cut
			if out.Lines = append(out.Lines, clean); len(out.Lines) > tail {
				out.Lines = out.Lines[1:]
			}
		}
		if err != nil {
			break
		}
	}
	total := 0
	for i := len(out.Lines) - 1; i >= 0; i-- {
		// JSON writes some characters in six bytes, so the encoded line is what counts.
		encoded, err := json.Marshal(out.Lines[i])
		if err != nil {
			return nil, err
		}
		if total += len(encoded); total > maxLogBytes {
			out.Lines, out.Truncated = out.Lines[i+1:], true
			break
		}
	}
	return out, nil
}

// readLine returns one line without its end, at most maxLogScan bytes of it, and says whether it left some out. The last line may come with io.EOF.
func readLine(br *bufio.Reader) (string, bool, error) {
	var line []byte
	cut := false
	for {
		part, err := br.ReadSlice('\n')
		room := maxLogScan - len(line)
		if len(part) > room {
			part, cut = part[:room], true
		}
		line = append(line, part...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return strings.TrimRight(string(line), "\r\n"), cut, err
		}
	}
}

// statsAnswer is Docker's sample, with only what the plugin uses.
type statsAnswer struct {
	CPU    cpuSample `json:"cpu_stats"`
	PreCPU cpuSample `json:"precpu_stats"`
	Memory struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
	Pids struct {
		Current uint64 `json:"current"`
	} `json:"pids_stats"`
	Networks map[string]struct {
		Received uint64 `json:"rx_bytes"`
		Sent     uint64 `json:"tx_bytes"`
	} `json:"networks"`
	Block struct {
		Bytes []struct {
			Op    string `json:"op"`
			Value uint64 `json:"value"`
		} `json:"io_service_bytes_recursive"`
	} `json:"blkio_stats"`
}

type cpuSample struct {
	Usage struct {
		Total  uint64   `json:"total_usage"`
		PerCPU []uint64 `json:"percpu_usage"`
	} `json:"cpu_usage"`
	System uint64 `json:"system_cpu_usage"`
	Online uint64 `json:"online_cpus"`
}

type containerStats struct {
	Container       string  `json:"container"`
	CPUPercent      float64 `json:"cpu_percent_of_one_core"`
	MemoryBytes     uint64  `json:"memory_bytes"`
	MemoryLimit     uint64  `json:"memory_limit_bytes"`
	MemoryPercent   float64 `json:"memory_percent"`
	NetworkReceived uint64  `json:"network_received_bytes"`
	NetworkSent     uint64  `json:"network_sent_bytes"`
	DiskRead        uint64  `json:"disk_read_bytes"`
	DiskWritten     uint64  `json:"disk_written_bytes"`
	Processes       uint64  `json:"processes"`
}

func (c *client) containerStats(ctx context.Context, info *containerInfo) (any, string, error) {
	if info.State.Status != "running" && info.State.Status != "paused" {
		return nil, "", fmt.Errorf("%s is %s: %w", info.Name, info.State.Status, errNotRunning)
	}
	var s statsAnswer
	if err := c.get(ctx, "/containers/"+info.ID+"/stats", url.Values{"stream": {"false"}}, &s); err != nil {
		return nil, "", err
	}
	out := s.summary()
	out.Container = info.Name
	return out, fmt.Sprintf("%s uses %.2f%% of a core and %.1f MiB of memory", info.Name, out.CPUPercent, float64(out.MemoryBytes)/(1<<20)), nil
}

// summary works out what docker stats shows, by the formulas in the Engine API's documentation.
func (s *statsAnswer) summary() *containerStats {
	out := &containerStats{MemoryBytes: s.Memory.Usage, MemoryLimit: s.Memory.Limit, Processes: s.Pids.Current}
	cores := s.CPU.Online
	if cores == 0 {
		cores = uint64(len(s.CPU.Usage.PerCPU))
	}
	if s.CPU.Usage.Total > s.PreCPU.Usage.Total && s.CPU.System > s.PreCPU.System {
		out.CPUPercent = percent(s.CPU.Usage.Total-s.PreCPU.Usage.Total, s.CPU.System-s.PreCPU.System) * float64(cores)
	}
	// The file cache that can be given back does not count: total_inactive_file with cgroup v1, inactive_file with v2.
	for _, key := range []string{"total_inactive_file", "inactive_file"} {
		if cache, ok := s.Memory.Stats[key]; ok {
			if cache < s.Memory.Usage {
				out.MemoryBytes -= cache
			}
			break
		}
	}
	out.MemoryPercent = round(percent(out.MemoryBytes, out.MemoryLimit))
	out.CPUPercent = round(out.CPUPercent)
	for _, n := range s.Networks {
		out.NetworkReceived += n.Received
		out.NetworkSent += n.Sent
	}
	for _, b := range s.Block.Bytes {
		switch strings.ToLower(b.Op) {
		case "read":
			out.DiskRead += b.Value
		case "write":
			out.DiskWritten += b.Value
		}
	}
	return out
}

func percent(part, whole uint64) float64 {
	if whole == 0 {
		return 0
	}
	return float64(part) / float64(whole) * 100
}

func round(f float64) float64 { return math.Round(f*100) / 100 }
