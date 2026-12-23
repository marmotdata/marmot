package proxmox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

const (
	// nearlyFull is the share of a storage from which it is called nearly full.
	nearlyFull = 90
	// maxTasks bounds the tasks read from one node, and maxTasksShown those returned.
	maxTasks      = 500
	maxTasksShown = 100
)

type guestStatus struct {
	Guest         string   `json:"guest"`
	VMID          int      `json:"vmid"`
	Kind          string   `json:"kind"`
	Node          string   `json:"node"`
	NodeUp        bool     `json:"node_is_up"`
	State         string   `json:"state"`
	Template      bool     `json:"template,omitempty"`
	Lock          string   `json:"locked_by,omitempty"`
	StartAtBoot   *bool    `json:"start_at_boot,omitempty"`
	HA            string   `json:"high_availability_state,omitempty"`
	UptimeSeconds int64    `json:"uptime_seconds,omitempty"`
	CPUPercent    *float64 `json:"cpu_percent,omitempty"`
	MemoryUsed    int64    `json:"memory_used_bytes,omitempty"`
	MemoryTotal   int64    `json:"memory_total_bytes,omitempty"`
	GuestAgent    string   `json:"guest_agent,omitempty"`
	HostName      string   `json:"host_name,omitempty"`
	Addresses     []string `json:"addresses,omitempty"`
	Disks         []string `json:"disks,omitempty"`
	// Snapshots is null when they could not be read, which is not the same as none.
	Snapshots   []snapshotAnswer `json:"snapshots"`
	InBackupJob *bool            `json:"in_backup_job,omitempty"`
	// BackupRuns is the newest run for this guest alone and the newest for several, and null when they could not be read.
	BackupRuns []backupRun `json:"last_backup_runs"`
	// NotRead names what could not be read, so that its absence is not taken for an answer.
	NotRead []string `json:"not_read,omitempty"`
}

type snapshotAnswer struct {
	Name           string `json:"name"`
	TakenAt        string `json:"taken_at,omitempty"`
	IncludesMemory bool   `json:"includes_memory,omitempty"`
}

// backupRun is a backup task, not a backup: Proxmox shows the backups only to a token that may make them.
type backupRun struct {
	At      string `json:"at"`
	Result  string `json:"result"`
	Problem string `json:"problem,omitempty"`
	Covers  string `json:"covers"`
}

// readAll runs the reads of one answer side by side, so that one that hangs doesn't hold up the others, and returns the parts that could not be read in the order given.
func readAll(parts ...func() string) []string {
	missing := make([]string, len(parts))
	var group errgroup.Group
	for i, part := range parts {
		group.Go(func() error {
			missing[i] = part()
			return nil
		})
	}
	_ = group.Wait()
	return slices.DeleteFunc(missing, func(m string) bool { return m == "" })
}

// unread names a part when its read failed, and says so when it only took too long.
func unread(err error, part string) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, errTimeout) {
		return part + ", which didn't answer in time"
	}
	return part
}

// summaryOf adds what is missing to a summary, since that is what is read first.
func summaryOf(summary string, notRead []string) string {
	if len(notRead) == 0 {
		return summary
	}
	return summary + ". Could not read: " + strings.Join(notRead, "; ")
}

func (c *client) guestStatus(ctx context.Context, home *cluster, g *resource) (any, string) {
	out := &guestStatus{
		Guest: g.Name, VMID: int(g.VMID), Kind: guestType(g.Type), Node: g.Node, NodeUp: home.online[g.Node],
		State: g.Status, Template: bool(g.Template), Lock: g.Lock, HA: g.HAState,
	}
	label := firstOf(g.Name, guestType(g.Type)) + " (" + g.id() + ")"
	if !out.NodeUp {
		out.NotRead = []string{"everything else, because the node is down"}
		return out, fmt.Sprintf("%s is on %s, which is down", label, g.Node)
	}
	if g.Status == "running" {
		cpu := percent(float64(g.CPU), 1)
		out.UptimeSeconds, out.CPUPercent = int64(g.Uptime), &cpu
		out.MemoryUsed = int64(g.Mem)
	}
	out.MemoryTotal = int64(g.MaxMem)

	summary := fmt.Sprintf("%s is %s on %s", label, g.Status, g.Node)
	if g.Status == stateUnknown {
		summary = fmt.Sprintf("Proxmox doesn't know whether %s on %s runs, often because a storage of the node doesn't answer", label, g.Node)
	}
	out.NotRead = readAll(
		func() string {
			conf, err := c.guestConfig(ctx, g)
			if err != nil {
				return unread(err, "settings")
			}
			start := bool(conf.OnBoot)
			out.StartAtBoot, out.Template = &start, bool(conf.Template)
			for _, d := range conf.disks {
				out.Disks = append(out.Disks, d.String())
			}
			in, err := c.inside(ctx, g, conf, true)
			out.HostName, out.Addresses = in.hostName, in.addresses
			if g.Type == kindVM && err == nil {
				out.GuestAgent = agentState(conf, in, g.Status)
			}
			return unread(err, "what the guest says about itself")
		},
		func() string {
			snapshots, err := c.snapshots(ctx, g)
			if err != nil {
				return unread(err, "snapshots")
			}
			out.Snapshots = []snapshotAnswer{}
			for _, s := range snapshots {
				out.Snapshots = append(out.Snapshots, snapshotAnswer{Name: s.Name, TakenAt: when(s.Time), IncludesMemory: bool(s.Memory)})
			}
			return ""
		},
		func() string {
			noJob, err := c.noBackupJob(ctx)
			if err == nil {
				covered := !noJob[g.VMID]
				out.InBackupJob = &covered
			}
			return unread(err, "backup jobs")
		},
		func() string {
			runs, err := c.lastBackupRuns(ctx, g)
			out.BackupRuns = runs
			return unread(err, "backup runs")
		},
	)
	if out.Snapshots != nil {
		summary += fmt.Sprintf(", %d snapshots", len(out.Snapshots))
	}
	if out.InBackupJob != nil && !*out.InBackupJob && !out.Template {
		summary += ", in no backup job"
	}
	if out.BackupRuns != nil && len(out.BackupRuns) == 0 {
		summary += ", no backup run found on this node"
	}
	for _, run := range out.BackupRuns {
		summary += fmt.Sprintf(", last backup run at %s %s (%s)", run.At, run.Result, run.Covers)
	}
	summary = summaryOf(summary, out.NotRead)
	out.NotRead = append(out.NotRead, "the backups themselves, which Proxmox doesn't show to a token that only reads")
	return out, summary
}

func agentState(conf *guestConfig, in inside, state string) string {
	switch {
	case !conf.agentEnabled():
		return "not switched on"
	case state == stateUnknown:
		return "switched on, not asked because Proxmox doesn't know whether the machine runs"
	case state != "running":
		return "switched on, the machine isn't running"
	case in.answered:
		return "answers"
	case in.refused:
		return "switched on, but the token may not ask it"
	}
	return "switched on but doesn't answer"
}

type nodeStorage struct {
	Storage string `json:"storage"`
	Type    string `json:"type"`
	Active  flag   `json:"active"`
	Shared  flag   `json:"shared"`
	Used    number `json:"used"`
	Total   number `json:"total"`
}

// task is one task of a node. Its log and the user who started it are not read; its UPID holds that user, so it is never shown.
type task struct {
	UPID   string `json:"upid"`
	Type   string `json:"type"`
	ID     string `json:"id"`
	Start  number `json:"starttime"`
	End    number `json:"endtime"`
	Status string `json:"status"`
	node   string
}

// result says how the task ended, and what kind of problem it had.
func (t *task) result() (result, problem string) {
	switch {
	case t.Status == "OK":
		return "succeeded", ""
	case strings.HasPrefix(t.Status, "WARNINGS"):
		return "finished with warnings", ""
	}
	return "failed", taskProblem(t.Status)
}

// lastBackupRuns finds the newest backup task on the guest's node for this guest alone and the newest for several. Proxmox names the guest only in a task for one, so neither can stand for the other.
func (c *client) lastBackupRuns(ctx context.Context, g *resource) ([]backupRun, error) {
	var list []task
	if err := c.get(ctx, path("nodes", g.Node, "tasks"), url.Values{"typefilter": {"vzdump"}, "limit": {strconv.Itoa(maxTasks)}}, &list); err != nil {
		return nil, err
	}
	slices.SortStableFunc(list, func(a, b task) int { return cmp.Compare(b.Start, a.Start) })
	runs := []backupRun{}
	for _, kind := range []struct{ id, covers string }{{g.id(), "this guest"}, {"", "several guests, which may not include this one"}} {
		if i := slices.IndexFunc(list, func(t task) bool { return t.ID == kind.id }); i >= 0 {
			run := backupRun{At: when(list[i].Start), Covers: kind.covers}
			run.Result, run.Problem = list[i].result()
			runs = append(runs, run)
		}
	}
	return runs, nil
}

type nodesStatus struct {
	// Problems comes first because it is the answer to "what is wrong".
	Problems []string     `json:"problems"`
	Nodes    []nodeAnswer `json:"nodes"`
}

type nodeAnswer struct {
	Node             string          `json:"node"`
	Up               bool            `json:"is_up"`
	Version          string          `json:"version,omitempty"`
	UptimeSeconds    int64           `json:"uptime_seconds,omitempty"`
	CPUPercent       float64         `json:"cpu_percent,omitempty"`
	Load             []float64       `json:"load_1_5_15_minutes,omitempty"`
	MemoryUsed       int64           `json:"memory_used_bytes,omitempty"`
	MemoryTotal      int64           `json:"memory_total_bytes,omitempty"`
	RootUsedPercent  float64         `json:"root_disk_used_percent,omitempty"`
	Storages         []storageAnswer `json:"storages,omitempty"`
	Disks            []diskAnswer    `json:"disks,omitempty"`
	Pools            []poolAnswer    `json:"zfs_pools,omitempty"`
	UpdatesAvailable *int            `json:"updates_available,omitempty"`
	NotRead          []string        `json:"not_read,omitempty"`
}

type storageAnswer struct {
	Storage     string  `json:"storage"`
	Type        string  `json:"type"`
	Active      bool    `json:"is_active"`
	Shared      bool    `json:"shared,omitempty"`
	UsedPercent float64 `json:"used_percent,omitempty"`
	Used        int64   `json:"used_bytes,omitempty"`
	Total       int64   `json:"total_bytes,omitempty"`
}

type diskAnswer struct {
	Device string `json:"device"`
	Model  string `json:"model,omitempty"`
	Size   int64  `json:"size_bytes,omitempty"`
	Health string `json:"health,omitempty"`
	UsedBy string `json:"used_by,omitempty"`
}

type poolAnswer struct {
	Pool   string `json:"pool"`
	Health string `json:"health"`
}

func (c *client) nodesStatus(ctx context.Context, home *cluster, nodes []string) (any, string) {
	out := &nodesStatus{Problems: []string{}, Nodes: make([]nodeAnswer, len(nodes))}
	problems := make([][]string, len(nodes))
	var group errgroup.Group
	for i, node := range nodes {
		group.Go(func() error {
			n := &out.Nodes[i]
			n.Node, n.Up = node, home.online[node]
			if n.Up {
				problems[i] = c.nodeAnswer(ctx, n)
			} else {
				problems[i] = []string{node + " is down"}
			}
			return nil
		})
	}
	_ = group.Wait()
	up := 0
	var notRead []string
	for i, n := range out.Nodes {
		if n.Up {
			up++
		}
		out.Problems = append(out.Problems, problems[i]...)
		for _, part := range n.NotRead {
			notRead = append(notRead, n.Node+": "+part)
		}
	}
	return out, summaryOf(fmt.Sprintf("%d of %d nodes are up, %d problems found", up, len(nodes), len(out.Problems)), notRead)
}

// nodeAnswer fills in one node and returns what looks wrong on it.
func (c *client) nodeAnswer(ctx context.Context, n *nodeAnswer) []string {
	// Each read has a list of its own, so that they can run side by side and the order stays the same.
	var root, storage, disk, pool []string
	note := func(list *[]string, format string, args ...any) {
		*list = append(*list, n.Node+": "+fmt.Sprintf(format, args...))
	}
	n.NotRead = readAll(
		func() string {
			s, err := c.nodeStatus(ctx, n.Node)
			if err != nil {
				return unread(err, "load, memory and root disk")
			}
			n.Version, n.UptimeSeconds, n.CPUPercent = plainVersion(s.Version), int64(s.Uptime), percent(float64(s.CPU), 1)
			for _, l := range s.Load {
				n.Load = append(n.Load, float64(l))
			}
			n.MemoryUsed, n.MemoryTotal = int64(s.Memory.Used), int64(s.Memory.Total)
			n.RootUsedPercent = percent(float64(s.RootFS.Used), float64(s.RootFS.Total))
			if n.RootUsedPercent >= nearlyFull {
				note(&root, "the root disk is %.0f%% full", n.RootUsedPercent)
			}
			return ""
		},
		func() string {
			var storages []nodeStorage
			err := c.get(ctx, path("nodes", n.Node, "storage"), url.Values{"enabled": {"1"}}, &storages)
			if err != nil {
				return unread(err, "storages")
			}
			slices.SortFunc(storages, func(a, b nodeStorage) int { return strings.Compare(a.Storage, b.Storage) })
			for _, s := range storages {
				a := storageAnswer{Storage: s.Storage, Type: s.Type, Active: bool(s.Active), Shared: bool(s.Shared), Used: int64(s.Used), Total: int64(s.Total), UsedPercent: percent(float64(s.Used), float64(s.Total))}
				n.Storages = append(n.Storages, a)
				switch {
				case !a.Active:
					note(&storage, "the storage %s is not reachable", a.Storage)
				case a.UsedPercent >= nearlyFull:
					note(&storage, "the storage %s is %.0f%% full", a.Storage, a.UsedPercent)
				}
			}
			return ""
		},
		func() string {
			// The serial number of a disk is not decoded: nobody needs it to know that a disk fails.
			var disks []struct {
				Path   string `json:"devpath"`
				Model  string `json:"model"`
				Size   number `json:"size"`
				Health string `json:"health"`
				Used   string `json:"used"`
			}
			err := c.get(ctx, path("nodes", n.Node, "disks", "list"), nil, &disks)
			if err != nil {
				return unread(err, "disks")
			}
			for _, d := range disks {
				n.Disks = append(n.Disks, diskAnswer{Device: d.Path, Model: strings.TrimSpace(d.Model), Size: int64(d.Size), Health: d.Health, UsedBy: d.Used})
				if !slices.Contains([]string{"", "PASSED", "OK", "UNKNOWN"}, strings.ToUpper(d.Health)) {
					note(&disk, "the disk %s reports %s", d.Path, d.Health)
				}
			}
			return ""
		},
		func() string {
			var pools []struct {
				Name   string `json:"name"`
				Health string `json:"health"`
			}
			err := c.get(ctx, path("nodes", n.Node, "disks", "zfs"), nil, &pools)
			if err != nil {
				return unread(err, "ZFS pools")
			}
			for _, p := range pools {
				n.Pools = append(n.Pools, poolAnswer{Pool: p.Name, Health: p.Health})
				if p.Health != "ONLINE" {
					note(&pool, "the ZFS pool %s is %s", p.Name, p.Health)
				}
			}
			return ""
		},
		func() string {
			var updates []struct{}
			err := c.get(ctx, path("nodes", n.Node, "apt", "update"), nil, &updates)
			if err == nil {
				waiting := len(updates)
				n.UpdatesAvailable = &waiting
			}
			return unread(err, "updates")
		},
	)
	return slices.Concat(root, storage, disk, pool)
}

type tasksAnswer struct {
	Hours     int          `json:"hours"`
	Tasks     []taskAnswer `json:"tasks"`
	Truncated bool         `json:"truncated,omitempty"`
	NotRead   []string     `json:"not_read,omitempty"`
}

type taskAnswer struct {
	Task      string `json:"task"`
	Node      string `json:"node"`
	About     string `json:"about,omitempty"`
	StartedAt string `json:"started_at"`
	EndedAt   string `json:"ended_at,omitempty"`
	Result    string `json:"result"`
	Problem   string `json:"problem,omitempty"`
}

// taskNames says in words what the common task types do. A type that isn't here is shown as Proxmox writes it.
var taskNames = map[string]string{
	"vzdump": "backup", "qmrestore": "restore a virtual machine", "vzrestore": "restore a container",
	"qmstart": "start a virtual machine", "qmstop": "stop a virtual machine", "qmshutdown": "shut down a virtual machine", "qmreboot": "restart a virtual machine",
	"vzstart": "start a container", "vzstop": "stop a container", "vzshutdown": "shut down a container", "vzreboot": "restart a container",
	"qmigrate": "move a virtual machine to another node", "vzmigrate": "move a container to another node",
	"qmsnapshot": "take a snapshot", "vzsnapshot": "take a snapshot", "qmclone": "clone a virtual machine", "vzclone": "clone a container",
	"aptupdate": "look for updates", "startall": "start all guests", "stopall": "stop all guests",
}

// taskProblems are the only reasons given: what Proxmox writes at the end of a task can quote a command, a path or a guest's settings.
var taskProblems = []struct{ sign, says string }{
	{"job errors", "some guests of the job failed"},
	{"got timeout", "something took too long to answer or was in use"},
	{"timed out", "something took too long to answer or was in use"},
	{"timeout", "something took too long to answer or was in use"},
	{"no space left", "a disk or storage is full"},
	{"out of space", "a disk or storage is full"},
	{"is not online", "a storage is not reachable"},
	{"is locked", "the guest was locked by another task"},
	{"interrupt", "someone or a shutdown stopped the task"},
	{"unexpected status", "the task ended without a result, as after a power cut"},
	{"already running", "the guest was already running"},
	{"does not exist", "something the task needs does not exist"},
}

// taskWord is what a task's type and subject look like. Anything else in their place isn't shown.
var taskWord = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func (c *client) recentTasks(ctx context.Context, home *cluster, hours int) (any, string) {
	out := &tasksAnswer{Hours: hours, Tasks: []taskAnswer{}}
	names := map[string]string{}
	for i := range home.resources {
		if g := &home.resources[i]; g.isGuest() {
			names[g.id()] = g.Name
		}
	}
	since := strconv.FormatInt(time.Now().Add(-time.Duration(hours)*time.Hour).Unix(), 10)
	lists := make([][]task, len(home.nodes))
	reads := make([]func() string, len(home.nodes))
	for i, node := range home.nodes {
		reads[i] = func() string {
			if !home.online[node] {
				return node + ", which is down"
			}
			var list []task
			err := c.get(ctx, path("nodes", node, "tasks"), url.Values{"errors": {"1"}, "since": {since}, "limit": {strconv.Itoa(maxTasks)}}, &list)
			if err == nil {
				lists[i] = list
			}
			return unread(err, node)
		}
	}
	out.NotRead = readAll(reads...)
	var all []task
	for i, list := range lists {
		out.Truncated = out.Truncated || len(list) >= maxTasks
		for _, t := range list {
			if t.Status != "OK" {
				t.node = home.nodes[i]
				all = append(all, t)
			}
		}
	}
	slices.SortStableFunc(all, func(a, b task) int { return cmp.Compare(b.Start, a.Start) })
	if len(all) > maxTasksShown {
		all, out.Truncated = all[:maxTasksShown], true
	}
	failed := 0
	for _, t := range all {
		a := taskAnswer{Task: "unknown", Node: t.node, StartedAt: when(t.Start), EndedAt: when(t.End)}
		if taskWord.MatchString(t.Type) {
			a.Task = firstOf(taskNames[t.Type], t.Type)
		}
		if name, ok := names[t.ID]; ok {
			a.About = strings.TrimSpace(name + " (" + t.ID + ")")
		} else if taskWord.MatchString(t.ID) {
			a.About = t.ID
		}
		if a.Result, a.Problem = t.result(); a.Result == "failed" {
			failed++
		}
		out.Tasks = append(out.Tasks, a)
	}
	return out, summaryOf(fmt.Sprintf("%d tasks failed and %d ended with warnings in the last %d hours", failed, len(all)-failed, hours), out.NotRead)
}

func taskProblem(status string) string {
	status = strings.ToLower(status)
	for _, p := range taskProblems {
		if strings.Contains(status, p.sign) {
			return p.says
		}
	}
	return "open the task in Proxmox to read why"
}

// when writes a time in UTC, and nothing for one that has not come.
func when(t number) string {
	if t <= 0 {
		return ""
	}
	return time.Unix(int64(t), 0).UTC().Format(time.RFC3339)
}

func percent(part, whole float64) float64 {
	if whole == 0 {
		return 0
	}
	return math.Round(part/whole*1000) / 10
}
