package proxmox

import (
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
)

const (
	// nearlyFull is the share of a storage from which it is called nearly full.
	nearlyFull = 90
	// maxTasks bounds the tasks read from one node, and maxTasksShown those returned.
	maxTasks      = 500
	maxTasksShown = 100
)

type guestStatus struct {
	Guest         string           `json:"guest"`
	VMID          int              `json:"vmid"`
	Kind          string           `json:"kind"`
	Node          string           `json:"node"`
	NodeUp        bool             `json:"node_is_up"`
	State         string           `json:"state"`
	Template      bool             `json:"template,omitempty"`
	Lock          string           `json:"locked_by,omitempty"`
	StartAtBoot   *bool            `json:"start_at_boot,omitempty"`
	HA            string           `json:"high_availability_state,omitempty"`
	UptimeSeconds int64            `json:"uptime_seconds,omitempty"`
	CPUPercent    *float64         `json:"cpu_percent,omitempty"`
	MemoryUsed    int64            `json:"memory_used_bytes,omitempty"`
	MemoryTotal   int64            `json:"memory_total_bytes,omitempty"`
	GuestAgent    string           `json:"guest_agent,omitempty"`
	HostName      string           `json:"host_name,omitempty"`
	Addresses     []string         `json:"addresses,omitempty"`
	Disks         []string         `json:"disks,omitempty"`
	Snapshots     []snapshotAnswer `json:"snapshots"`
	InBackupJob   *bool            `json:"in_backup_job,omitempty"`
	LastBackup    *backupAnswer    `json:"last_backup"`
	// NotRead names what could not be read, so that its absence is not taken for an answer.
	NotRead []string `json:"not_read,omitempty"`
}

type snapshotAnswer struct {
	Name           string `json:"name"`
	TakenAt        string `json:"taken_at,omitempty"`
	IncludesMemory bool   `json:"includes_memory,omitempty"`
}

type backupAnswer struct {
	At       string `json:"at"`
	Storage  string `json:"storage"`
	Size     int64  `json:"size_bytes,omitempty"`
	Verified string `json:"verified,omitempty"`
}

// reader collects the parts of an answer that could not be read, which a live read says instead of failing as a whole.
type reader struct{ notRead []string }

// ok reports whether a part was read. A connection that fails is passed on, since then nothing else will work either.
func (r *reader) ok(err error, part string) (bool, error) {
	var refused *apiError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &refused):
		r.notRead = append(r.notRead, part)
		return false, nil
	}
	return false, err
}

func (c *client) guestStatus(ctx context.Context, home *cluster, g *resource) (any, string, error) {
	out := &guestStatus{
		Guest: g.Name, VMID: int(g.VMID), Kind: guestType(g.Type), Node: g.Node, NodeUp: home.online[g.Node],
		State: g.Status, Template: bool(g.Template), Lock: g.Lock, HA: g.HAState, Snapshots: []snapshotAnswer{},
	}
	label := firstOf(g.Name, guestType(g.Type)) + " (" + g.id() + ")"
	if !out.NodeUp {
		out.NotRead = []string{"everything else, because the node is down"}
		return out, fmt.Sprintf("%s is on %s, which is down", label, g.Node), nil
	}
	if g.Status == "running" {
		cpu := percent(float64(g.CPU), 1)
		out.UptimeSeconds, out.CPUPercent = int64(g.Uptime), &cpu
		out.MemoryUsed = int64(g.Mem)
	}
	out.MemoryTotal = int64(g.MaxMem)

	var r reader
	conf, err := c.guestConfig(ctx, g)
	if ok, err := r.ok(err, "settings"); err != nil {
		return nil, "", err
	} else if ok {
		start := bool(conf.OnBoot)
		out.StartAtBoot, out.Template = &start, bool(conf.Template)
		for _, d := range conf.disks {
			out.Disks = append(out.Disks, d.String())
		}
		in, err := c.inside(ctx, g, conf, true)
		if err != nil {
			return nil, "", err
		}
		out.HostName, out.Addresses = in.hostName, in.addresses
		if g.Type == kindVM {
			out.GuestAgent = agentState(conf, in, g.Status == "running")
		}
	}
	snapshots, err := c.snapshots(ctx, g)
	if _, err := r.ok(err, "snapshots"); err != nil {
		return nil, "", err
	}
	for _, s := range snapshots {
		out.Snapshots = append(out.Snapshots, snapshotAnswer{Name: s.Name, TakenAt: when(s.Time), IncludesMemory: bool(s.Memory)})
	}
	noJob, err := c.noBackupJob(ctx)
	if ok, err := r.ok(err, "backup jobs"); err != nil {
		return nil, "", err
	} else if ok {
		covered := !noJob[g.VMID]
		out.InBackupJob = &covered
	}
	if out.LastBackup, err = c.lastBackup(ctx, g, &r); err != nil {
		return nil, "", err
	}
	out.NotRead = r.notRead
	backup := "no backup found"
	if out.LastBackup != nil {
		backup = "last backup " + out.LastBackup.At
	}
	return out, fmt.Sprintf("%s is %s on %s, %d snapshots, %s", label, g.Status, g.Node, len(out.Snapshots), backup), nil
}

func agentState(conf *guestConfig, in inside, running bool) string {
	switch {
	case !conf.agentEnabled():
		return "not switched on"
	case !running:
		return "switched on, the machine isn't running"
	case in.answered:
		return "answers"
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

// lastBackup looks for the newest backup of a guest on every storage its node can reach.
func (c *client) lastBackup(ctx context.Context, g *resource, r *reader) (*backupAnswer, error) {
	var storages []nodeStorage
	err := c.get(ctx, path("nodes", g.Node, "storage"), url.Values{"content": {"backup"}, "enabled": {"1"}}, &storages)
	if ok, err := r.ok(err, "backups"); !ok {
		return nil, err
	}
	var last *backupAnswer
	var newest number
	for _, s := range storages {
		if !s.Active {
			r.notRead = append(r.notRead, "backups on "+s.Storage+", which is not reachable")
			continue
		}
		var list []struct {
			Time         number `json:"ctime"`
			Size         number `json:"size"`
			VMID         number `json:"vmid"`
			Verification struct {
				State string `json:"state"`
			} `json:"verification"`
		}
		err := c.get(ctx, path("nodes", g.Node, "storage", s.Storage, "content"), url.Values{"content": {"backup"}, "vmid": {g.id()}}, &list)
		if _, err := r.ok(err, "backups on "+s.Storage); err != nil {
			return nil, err
		}
		for _, b := range list {
			if b.VMID == g.VMID && b.Time > newest {
				newest = b.Time
				last = &backupAnswer{At: when(b.Time), Storage: s.Storage, Size: int64(b.Size), Verified: b.Verification.State}
			}
		}
	}
	return last, nil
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

func (c *client) nodesStatus(ctx context.Context, home *cluster, nodes []string) (any, string, error) {
	out := &nodesStatus{Problems: []string{}, Nodes: []nodeAnswer{}}
	up := 0
	for _, node := range nodes {
		n := nodeAnswer{Node: node, Up: home.online[node]}
		if n.Up {
			up++
			problems, err := c.nodeAnswer(ctx, &n)
			if err != nil {
				return nil, "", err
			}
			out.Problems = append(out.Problems, problems...)
		} else {
			out.Problems = append(out.Problems, node+" is down")
		}
		out.Nodes = append(out.Nodes, n)
	}
	return out, fmt.Sprintf("%d of %d nodes are up, %d problems found", up, len(nodes), len(out.Problems)), nil
}

// nodeAnswer fills in one node and returns what looks wrong on it.
func (c *client) nodeAnswer(ctx context.Context, n *nodeAnswer) ([]string, error) {
	var r reader
	var problems []string
	problem := func(format string, args ...any) {
		problems = append(problems, n.Node+": "+fmt.Sprintf(format, args...))
	}

	s, err := c.nodeStatus(ctx, n.Node)
	if ok, err := r.ok(err, "load and memory"); err != nil {
		return nil, err
	} else if ok {
		n.Version, n.UptimeSeconds, n.CPUPercent = plainVersion(s.Version), int64(s.Uptime), percent(float64(s.CPU), 1)
		for _, l := range s.Load {
			n.Load = append(n.Load, float64(l))
		}
		n.MemoryUsed, n.MemoryTotal = int64(s.Memory.Used), int64(s.Memory.Total)
		n.RootUsedPercent = percent(float64(s.RootFS.Used), float64(s.RootFS.Total))
		if n.RootUsedPercent >= nearlyFull {
			problem("the root disk is %.0f%% full", n.RootUsedPercent)
		}
	}

	var storages []nodeStorage
	err = c.get(ctx, path("nodes", n.Node, "storage"), url.Values{"enabled": {"1"}}, &storages)
	if _, err := r.ok(err, "storages"); err != nil {
		return nil, err
	}
	for _, s := range storages {
		a := storageAnswer{Storage: s.Storage, Type: s.Type, Active: bool(s.Active), Shared: bool(s.Shared), Used: int64(s.Used), Total: int64(s.Total), UsedPercent: percent(float64(s.Used), float64(s.Total))}
		n.Storages = append(n.Storages, a)
		switch {
		case !a.Active:
			problem("the storage %s is not reachable", a.Storage)
		case a.UsedPercent >= nearlyFull:
			problem("the storage %s is %.0f%% full", a.Storage, a.UsedPercent)
		}
	}
	slices.SortFunc(n.Storages, func(a, b storageAnswer) int { return strings.Compare(a.Storage, b.Storage) })

	// The serial number of a disk is not decoded: nobody needs it to know that a disk fails.
	var disks []struct {
		Path   string `json:"devpath"`
		Model  string `json:"model"`
		Size   number `json:"size"`
		Health string `json:"health"`
		Used   string `json:"used"`
	}
	err = c.get(ctx, path("nodes", n.Node, "disks", "list"), nil, &disks)
	if _, err := r.ok(err, "disks"); err != nil {
		return nil, err
	}
	for _, d := range disks {
		n.Disks = append(n.Disks, diskAnswer{Device: d.Path, Model: strings.TrimSpace(d.Model), Size: int64(d.Size), Health: d.Health, UsedBy: d.Used})
		if !slices.Contains([]string{"", "PASSED", "OK", "UNKNOWN"}, strings.ToUpper(d.Health)) {
			problem("the disk %s reports %s", d.Path, d.Health)
		}
	}

	var pools []struct {
		Name   string `json:"name"`
		Health string `json:"health"`
	}
	err = c.get(ctx, path("nodes", n.Node, "disks", "zfs"), nil, &pools)
	if _, err := r.ok(err, "ZFS pools"); err != nil {
		return nil, err
	}
	for _, p := range pools {
		n.Pools = append(n.Pools, poolAnswer{Pool: p.Name, Health: p.Health})
		if p.Health != "ONLINE" {
			problem("the ZFS pool %s is %s", p.Name, p.Health)
		}
	}

	var updates []struct{}
	err = c.get(ctx, path("nodes", n.Node, "apt", "update"), nil, &updates)
	if ok, err := r.ok(err, "updates"); err != nil {
		return nil, err
	} else if ok {
		waiting := len(updates)
		n.UpdatesAvailable = &waiting
	}
	n.NotRead = r.notRead
	return problems, nil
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

var taskSubject = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func (c *client) recentTasks(ctx context.Context, home *cluster, hours int) (any, string, error) {
	out := &tasksAnswer{Hours: hours, Tasks: []taskAnswer{}}
	names := map[string]string{}
	for i := range home.resources {
		if g := &home.resources[i]; g.isGuest() {
			names[g.id()] = g.Name
		}
	}
	type task struct {
		Type   string `json:"type"`
		ID     string `json:"id"`
		Start  number `json:"starttime"`
		End    number `json:"endtime"`
		Status string `json:"status"`
		node   string
	}
	var all []task
	var r reader
	since := strconv.FormatInt(time.Now().Add(-time.Duration(hours)*time.Hour).Unix(), 10)
	for _, node := range home.nodes {
		if !home.online[node] {
			r.notRead = append(r.notRead, node+", which is down")
			continue
		}
		var list []task
		err := c.get(ctx, path("nodes", node, "tasks"), url.Values{"errors": {"1"}, "since": {since}, "limit": {strconv.Itoa(maxTasks)}}, &list)
		if _, err := r.ok(err, node); err != nil {
			return nil, "", err
		}
		out.Truncated = out.Truncated || len(list) >= maxTasks
		for _, t := range list {
			if t.Status != "OK" {
				t.node = node
				all = append(all, t)
			}
		}
	}
	slices.SortStableFunc(all, func(a, b task) int { return int(b.Start - a.Start) })
	if len(all) > maxTasksShown {
		all, out.Truncated = all[:maxTasksShown], true
	}
	failed := 0
	for _, t := range all {
		a := taskAnswer{Task: firstOf(taskNames[t.Type], t.Type), Node: t.node, StartedAt: when(t.Start), EndedAt: when(t.End), Result: "failed"}
		if name, ok := names[t.ID]; ok {
			a.About = strings.TrimSpace(name + " (" + t.ID + ")")
		} else if taskSubject.MatchString(t.ID) {
			a.About = t.ID
		}
		if strings.HasPrefix(t.Status, "WARNINGS") {
			a.Result = "finished with warnings"
		} else {
			failed++
			a.Problem = taskProblem(t.Status)
		}
		out.Tasks = append(out.Tasks, a)
	}
	out.NotRead = r.notRead
	return out, fmt.Sprintf("%d tasks failed and %d ended with warnings in the last %d hours", failed, len(all)-failed, hours), nil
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
