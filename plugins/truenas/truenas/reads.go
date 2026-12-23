package truenas

import (
	"context"
	"fmt"
	"html"
	"path"
	"regexp"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	// maxText bounds one text of an answer, and maxNamed how many things a summary names, because Marmot passes on 1,000 bytes of it.
	maxText  = 400
	maxNamed = 3
)

// problem is one thing that needs attention.
type problem struct {
	Name    string `json:"name"`
	Problem string `json:"problem"`
}

type alertLine struct {
	Level string `json:"level"`
	Class string `json:"class"`
	Since string `json:"since"`
	Text  string `json:"text"`
}

// list is a list with its full length, since an answer may hold only its first entries.
type list[T any] struct {
	Count int `json:"count"`
	Items []T `json:"items"`
}

func (l *list[T]) add(items ...T) { l.Items = append(l.Items, items...); l.Count = len(l.Items) }

func (l list[T]) short(most int) *list[T] {
	if l.Count == 0 {
		return nil
	}
	return &list[T]{l.Count, l.Items[:min(len(l.Items), most)]}
}

// nasHealth is what needs attention. What is empty is fine or, if it could not be read, named in NotRead.
type nasHealth struct {
	notRead      []string
	alerts       list[alertLine]
	pools        list[problem]
	replications list[problem]
	apps         list[problem]
	updates      list[problem]
	unprotected  list[string]
	warning      string
}

func (h *nasHealth) short(most int) any {
	return struct {
		NotRead      []string         `json:"not_read,omitempty"`
		Alerts       *list[alertLine] `json:"alerts,omitempty"`
		Pools        *list[problem]   `json:"pools,omitempty"`
		Replications *list[problem]   `json:"replication_tasks,omitempty"`
		Apps         *list[problem]   `json:"apps,omitempty"`
		Updates      *list[problem]   `json:"app_updates,omitempty"`
		Unprotected  *list[string]    `json:"datasets_without_snapshot_or_replication_task,omitempty"`
		Credential   string           `json:"credential_warning,omitempty"`
	}{h.notRead, h.alerts.short(most), h.pools.short(most), h.replications.short(most), h.apps.short(most), h.updates.short(most), h.unprotected.short(most), h.warning}
}

func (n *nas) health(ctx context.Context) (shortened, string, error) {
	for _, read := range []func(context.Context) error{n.readPools, n.readDatasets, n.readApps} {
		if err := read(ctx); err != nil {
			return nil, "", err
		}
	}
	h := &nasHealth{warning: n.c.excess()}
	err := n.optional("", "alerts", func() error {
		all, err := n.alerts(ctx)
		for _, a := range all {
			if !a.Dismissed && a.Level != "INFO" && a.Level != "NOTICE" {
				h.alerts.add(alertLine{Level: a.Level, Class: a.Class, Since: a.Since.day(), Text: a.text()})
			}
		}
		return err
	})
	if err != nil {
		return nil, "", err
	}
	slices.SortStableFunc(h.alerts.Items, func(a, b alertLine) int { return severity(b.Level) - severity(a.Level) })
	err = n.optional("", "replication tasks", func() error {
		tasks, err := n.replications(ctx)
		for _, t := range tasks {
			if t.Enabled && t.State == "ERROR" {
				h.replications.add(problem{t.Name, "its last run failed"})
			}
		}
		return err
	})
	if err != nil {
		return nil, "", err
	}
	for i := range n.pools {
		if p := &n.pools[i]; !p.Healthy || p.Warning || p.offline() {
			h.pools.add(problem{p.Name, firstOf(p.trouble(), "TrueNAS warns about it")})
		}
	}
	for _, a := range n.apps {
		if text := a.trouble(); text != "" {
			h.apps.add(problem{a.Name, text})
		}
		if a.Upgrade {
			h.updates.add(problem{a.Name, "can be updated from " + a.Version + " to " + firstOf(a.Latest, "a newer version")})
		}
	}
	for _, d := range n.datasets {
		if !d.covered() && strings.Contains(d.ID, "/") {
			h.unprotected.add(d.ID)
		}
	}
	h.notRead = n.reasons()
	return h, h.summary(), nil
}

func (h *nasHealth) summary() string {
	var parts []string
	say := func(count int, one, many string, names ...string) {
		if count > 0 {
			what := many
			if count == 1 {
				what = one
			}
			if len(names) > 0 {
				what += " (" + strings.Join(cut(names, maxNamed), ", ") + ")"
			}
			parts = append(parts, fmt.Sprintf("%d %s", count, what))
		}
	}
	say(h.alerts.Count, "active alert", "active alerts")
	say(h.pools.Count, "pool with a problem", "pools with a problem", names(h.pools)...)
	say(h.replications.Count, "failed replication task", "failed replication tasks", names(h.replications)...)
	say(h.apps.Count, "app with a problem", "apps with a problem", names(h.apps)...)
	say(h.updates.Count, "app update", "app updates", names(h.updates)...)
	say(h.unprotected.Count, "dataset without a snapshot or replication task", "datasets without a snapshot or replication task")
	text := "Nothing needs attention"
	if len(parts) > 0 {
		text = strings.Join(parts, ", ")
	}
	if len(h.notRead) > 0 {
		var reasons []string
		for _, r := range h.notRead {
			reasons = append(reasons, clip(r, 180))
		}
		text = "Not everything could be read. " + strings.Join(cut(reasons, maxNamed), " ") + " Of the rest: " + text
	}
	return text
}

func names(l list[problem]) []string {
	var out []string
	for _, p := range l.Items {
		out = append(out, clip(p.Name, 60))
	}
	return out
}

func severity(level string) int {
	return slices.Index([]string{"INFO", "NOTICE", "WARNING", "ERROR", "CRITICAL", "ALERT", "EMERGENCY"}, level)
}

var tag = regexp.MustCompile(`<[^>]*>`)

// text is what TrueNAS says in an alert, without its web page marks.
func (a *alert) text() string {
	text := html.UnescapeString(tag.ReplaceAllString(firstOf(a.Formatted, a.Text), " "))
	return clip(strings.Join(strings.Fields(text), " "), maxText)
}

func clip(text string, most int) string {
	if len(text) <= most {
		return text
	}
	return strings.ToValidUTF8(text[:most], "") + " (cut)"
}

// cut keeps the first entries of a list and says how many it left out.
func cut(texts []string, most int) []string {
	if len(texts) <= most {
		return texts
	}
	return append(slices.Clone(texts[:most]), fmt.Sprintf("and %d more", len(texts)-most))
}

// trouble says what is wrong with a pool, and is empty when nothing is.
func (p *pool) trouble() string {
	switch {
	case p.offline():
		return "it is offline, so its data can't be reached"
	case p.Status != "ONLINE":
		return "its state is " + p.Status
	case !p.Healthy:
		return "TrueNAS calls it unhealthy"
	}
	return ""
}

// trouble says what is wrong with an app, and is empty when nothing is.
func (a *app) trouble() string {
	if a.State == "CRASHED" {
		return "it has crashed"
	}
	for _, c := range a.Workloads.Containers {
		if c.State == "crashed" {
			return "its container " + clip(c.Service, maxText) + " has crashed"
		}
	}
	return ""
}

type diskLine struct {
	Device      string   `json:"device"`
	Serial      string   `json:"serial,omitempty"`
	Model       string   `json:"model,omitempty"`
	Celsius     *float64 `json:"celsius,omitempty"`
	State       string   `json:"state,omitempty"`
	ReadErrors  int64    `json:"read_errors"`
	WriteErrors int64    `json:"write_errors"`
	Checksum    int64    `json:"checksum_errors"`
}

type poolStatus struct {
	Name     string          `json:"name"`
	Status   string          `json:"status"`
	Healthy  bool            `json:"healthy"`
	Problem  string          `json:"problem,omitempty"`
	Layout   string          `json:"layout,omitempty"`
	LastScan string          `json:"last_scan,omitempty"`
	Size     *int64          `json:"size_bytes,omitempty"`
	Used     *int64          `json:"used_bytes,omitempty"`
	Free     *int64          `json:"free_bytes,omitempty"`
	Full     *int            `json:"percent_full,omitempty"`
	NotRead  []string        `json:"not_read,omitempty"`
	Disks    *list[diskLine] `json:"disks,omitempty"`
}

func (p poolStatus) short(most int) any {
	if p.Disks != nil {
		p.Disks = p.Disks.short(most)
	}
	return p
}

func (n *nas) poolStatus(ctx context.Context, name string) (shortened, string, error) {
	if err := n.readPools(ctx); err != nil {
		return nil, "", err
	}
	if err := n.mustHaveRead(typePool); err != nil {
		return nil, "", err
	}
	i := slices.IndexFunc(n.pools, func(p pool) bool { return p.Name == name })
	if i < 0 {
		var all []string
		for _, p := range n.pools {
			all = append(all, p.Name)
		}
		return nil, "", unknown("pool", name, all)
	}
	p := &n.pools[i]
	if err := n.readDisks(ctx); err != nil {
		return nil, "", err
	}
	out := poolStatus{Name: p.Name, Status: p.Status, Healthy: p.Healthy, Problem: p.trouble(), Layout: p.layout(), LastScan: p.lastScan(), Size: p.Size, Used: p.Allocated, Free: p.Free}
	disks := &list[diskLine]{}
	errorsOf := map[string]vdev{}
	var gone []diskLine
	var broken []string
	for _, group := range p.Topology {
		for _, v := range leaves(group) {
			name := firstOf(v.Disk, "a missing disk")
			if v.Disk != "" {
				errorsOf[v.Disk] = v
			}
			// A spare disk that waits says AVAIL.
			if v.Status != "ONLINE" && v.Status != "AVAIL" && v.Status != "INUSE" && v.Status != "" {
				broken = append(broken, name+" ("+v.Status+")")
			}
			if !slices.ContainsFunc(n.disks, func(k disk) bool { return k.Pool == p.Name && k.Name == v.Disk }) {
				gone = append(gone, diskLine{Device: name, State: v.Status, ReadErrors: v.Stats.Read, WriteErrors: v.Stats.Write, Checksum: v.Stats.Checksum})
			}
		}
	}
	slices.Sort(broken)
	disks.add(gone...)
	var devices []string
	for _, k := range n.disks {
		if k.Pool == p.Name {
			devices = append(devices, k.Name)
			v := errorsOf[k.Name]
			disks.add(diskLine{Device: k.Name, Serial: k.Serial, Model: k.Model, State: v.Status, ReadErrors: v.Stats.Read, WriteErrors: v.Stats.Write, Checksum: v.Stats.Checksum})
		}
	}
	if len(devices) > 0 {
		var degrees map[string]*float64
		if err := n.optional(typeDisk, "temperatures", func() error { return n.c.call(ctx, "disk.temperatures", &degrees, devices) }); err != nil {
			return nil, "", err
		}
		for i := range disks.Items {
			disks.Items[i].Celsius = degrees[disks.Items[i].Device]
		}
	}
	out.Disks = disks
	n.notRead = slices.DeleteFunc(n.notRead, func(part notRead) bool { return part.under != "" && part.under != p.Name })
	out.NotRead = n.reasons()

	summary := fmt.Sprintf("%s is %s", p.Name, firstOf(map[bool]string{true: "healthy"}[out.Problem == "" && !p.Warning], strings.ToLower(p.Status)))
	if out.Problem != "" {
		summary = fmt.Sprintf("%s has a problem: %s", p.Name, out.Problem)
	} else if p.Warning {
		summary = fmt.Sprintf("%s works, and TrueNAS warns about it. Its alerts say why", p.Name)
	}
	if len(broken) > 0 {
		summary += ". Disks that don't work: " + strings.Join(cut(broken, maxNamed), ", ")
	}
	if p.Size != nil && p.Allocated != nil && *p.Size > 0 {
		full := int(100 * float64(*p.Allocated) / float64(*p.Size))
		out.Full = &full
		summary += fmt.Sprintf(". It is %d%% full", full)
	}
	if out.LastScan != "" {
		summary += ". Last check: " + out.LastScan
	}
	return out, summary, nil
}

// leaves are the disks in the groups of a pool. One that dropped out has no name.
func leaves(group []vdev) []vdev {
	var out []vdev
	for _, v := range group {
		if len(v.Children) == 0 {
			out = append(out, v)
		} else {
			out = append(out, leaves(v.Children)...)
		}
	}
	return out
}

type usageLine struct {
	Name string `json:"name"`
	Used int64  `json:"used_bytes"`
}

type datasetUsage struct {
	Name           string           `json:"name"`
	Used           int64            `json:"used_bytes"`
	OwnData        int64            `json:"own_data_bytes"`
	SnapshotData   int64            `json:"snapshot_bytes"`
	ChildData      int64            `json:"below_it_bytes"`
	Available      int64            `json:"available_bytes"`
	Quota          int64            `json:"quota_bytes,omitempty"`
	Snapshots      int              `json:"snapshots"`
	Locked         bool             `json:"locked,omitempty"`
	Schedules      []string         `json:"snapshot_schedules"`
	ReplicatedTo   []string         `json:"replicated_to"`
	ReplicatedFrom []string         `json:"replicated_from,omitempty"`
	NotRead        []string         `json:"not_read,omitempty"`
	UsedBy         *list[string]    `json:"used_by,omitempty"`
	Note           string           `json:"note,omitempty"`
	Largest        *list[usageLine] `json:"largest_below_it,omitempty"`
}

func (d datasetUsage) short(most int) any {
	d.Schedules, d.ReplicatedTo, d.ReplicatedFrom = cut(d.Schedules, most), cut(d.ReplicatedTo, most), cut(d.ReplicatedFrom, most)
	if d.UsedBy != nil {
		d.UsedBy = d.UsedBy.short(most)
	}
	if d.Largest != nil {
		d.Largest = d.Largest.short(most)
	}
	return d
}

func (n *nas) datasetUsage(ctx context.Context, name string) (shortened, string, error) {
	for _, read := range []func(context.Context) error{n.readPools, n.readDatasets} {
		if err := read(ctx); err != nil {
			return nil, "", err
		}
	}
	if err := n.mustHaveRead(typeDataset); err != nil {
		return nil, "", err
	}
	name = strings.TrimSuffix(name, "/")
	i := slices.IndexFunc(n.datasets, func(d *dataset) bool { return d.ID == name || d.Mountpoint == name && name != "" })
	if i < 0 {
		for j := range n.pools {
			if p := &n.pools[j]; p.outOfSight() && within(strings.TrimPrefix(name, "/mnt/"), p.Name) {
				return nil, "", status.Error(codes.FailedPrecondition, p.unreadable())
			}
		}
		var tops []string
		for _, d := range n.datasets {
			if !strings.Contains(d.ID, "/") {
				tops = append(tops, d.ID)
			}
		}
		return nil, "", unknown("dataset", name, tops)
	}
	d := n.datasets[i]
	for _, read := range []func(context.Context) error{n.readShares, n.readApps, n.readMachines} {
		if err := read(ctx); err != nil {
			return nil, "", err
		}
	}
	out := datasetUsage{
		Name: d.ID, Used: d.Used.bytes(), OwnData: d.OwnData.bytes(), SnapshotData: d.SnapshotData.bytes(), ChildData: d.ChildData.bytes(), Available: d.Available.bytes(),
		Quota: d.Quota.bytes(), Locked: d.Locked, Schedules: orEmpty(d.schedules), ReplicatedTo: orEmpty(d.replicatedTo), ReplicatedFrom: d.replicatedFrom,
	}
	if err := n.c.call(ctx, "pool.dataset.snapshot_count", &out.Snapshots, d.ID); err != nil {
		return nil, "", err
	}
	largest := &list[usageLine]{}
	for _, below := range n.datasets {
		if rest, ok := strings.CutPrefix(below.ID, d.ID+"/"); ok && !strings.Contains(rest, "/") {
			largest.add(usageLine{below.ID, below.Used.bytes()})
		}
	}
	slices.SortStableFunc(largest.Items, func(a, b usageLine) int { return int(min(max(b.Used-a.Used, -1), 1)) })
	out.Largest = largest
	out.UsedBy, out.Note = n.users(d)
	out.NotRead = n.reasons()

	summary := fmt.Sprintf("%s uses %s: %s of its own data, %s in snapshots and %s below it", d.ID, size(out.Used), size(out.OwnData), size(out.SnapshotData), size(out.ChildData))
	if largest.Count > 0 && out.ChildData > out.OwnData {
		summary += fmt.Sprintf(". The largest below it is %s with %s", clip(largest.Items[0].Name, 120), size(largest.Items[0].Used))
	}
	if !d.covered() {
		summary += ". No snapshot or replication task covers it"
	}
	return out, summary, nil
}

// users names what is on a dataset, by the same links the catalog has, and what reaches it through a folder above it. The note says what that can't show.
func (n *nas) users(of *dataset) (*list[string], string) {
	d := n.discovery("nas")
	d.addAll()
	kinds := map[string]string{}
	for _, a := range d.result.Assets {
		if a.Type != typeDataset && a.Type != typeDisk && a.Type != typeSystem {
			kinds[*a.MRN] = a.Type + " " + *a.Name
		}
	}
	out := &list[string]{}
	for _, e := range d.result.Lineage {
		if e.Type == edgeDependsOn && e.Source == d.data[of.ID] && kinds[e.Target] != "" {
			out.add(kinds[e.Target])
		}
	}
	above := func(kind, name string, paths ...string) {
		for _, p := range paths {
			if p = path.Clean(p); of.Mountpoint != "" && p != of.Mountpoint && within(of.Mountpoint, p) && !slices.Contains(out.Items, kind+" "+name) {
				out.add(kind + " " + name + " (through " + p + ")")
				return
			}
		}
	}
	for _, s := range n.shares {
		// NFS doesn't show clients the datasets below the one it shares.
		if s.protocol == "SMB" {
			above(typeShare, s.label(), s.Path)
		}
	}
	var stopped []string
	for i := range n.apps {
		a := &n.apps[i]
		above(typeApp, a.Name, a.paths()...)
		if len(a.Workloads.Containers) == 0 {
			stopped = append(stopped, a.Name)
		}
	}
	for i := range n.vms {
		above(typeVM, n.vms[i].Name, n.vms[i].paths()...)
	}
	for i := range n.lxc {
		above(typeContainer, n.lxc[i].Name, n.lxc[i].paths()...)
	}
	if len(stopped) == 0 {
		return out, ""
	}
	return out, "These apps may use it too, because TrueNAS shows an app's folders only while it runs: " + strings.Join(cut(stopped, 10), ", ")
}

type containerLine struct {
	Service string `json:"service"`
	State   string `json:"state"`
	Image   string `json:"image"`
}

type appStatus struct {
	Name       string               `json:"name"`
	State      string               `json:"state"`
	Version    string               `json:"version"`
	Software   string               `json:"software_version,omitempty"`
	Upgrade    bool                 `json:"upgrade_available"`
	Latest     string               `json:"latest_version,omitempty"`
	Images     bool                 `json:"image_updates_available"`
	Note       string               `json:"note,omitempty"`
	Listens    []string             `json:"listens,omitempty"`
	Paths      []string             `json:"paths,omitempty"`
	Containers *list[containerLine] `json:"containers,omitempty"`
}

func (a appStatus) short(most int) any {
	a.Listens, a.Paths, a.Containers = cut(a.Listens, most), cut(a.Paths, most), a.Containers.short(most)
	return a
}

func (n *nas) appStatus(ctx context.Context, name string) (shortened, string, error) {
	if err := n.readApps(ctx); err != nil {
		return nil, "", err
	}
	if err := n.mustHaveRead(typeApp); err != nil {
		return nil, "", err
	}
	i := slices.IndexFunc(n.apps, func(a app) bool { return strings.EqualFold(a.Name, name) })
	if i < 0 {
		var all []string
		for _, a := range n.apps {
			all = append(all, a.Name)
		}
		return nil, "", unknown("app", name, all)
	}
	a := &n.apps[i]
	out := appStatus{Name: a.Name, State: a.State, Version: a.Version, Software: a.HumanVersion, Upgrade: a.Upgrade, Images: a.ImageUpdates, Listens: a.listens(), Paths: a.paths(), Containers: &list[containerLine]{}}
	for _, c := range a.Workloads.Containers {
		out.Containers.add(containerLine{c.Service, c.State, clip(c.Image, maxText)})
	}
	if out.Containers.Count == 0 {
		out.Note = "TrueNAS shows an app's containers, ports and folders only while it runs"
	}
	summary := fmt.Sprintf("%s is %s", a.Name, strings.ToLower(a.State))
	if a.State == "CRASHED" {
		summary = a.Name + " has crashed"
	} else if text := a.trouble(); text != "" {
		summary += ", but " + text
	}
	if a.Upgrade {
		out.Latest = a.Latest
		summary += fmt.Sprintf(". It can be updated from %s to %s", a.Version, firstOf(a.Latest, "a newer version"))
	}
	return out, summary, nil
}

// mustHaveRead refuses an answer about something of which nothing could be read.
func (n *nas) mustHaveRead(assetType string) error {
	for _, p := range n.notRead {
		if p.assetType == assetType && p.under == "" {
			return status.Error(codes.FailedPrecondition, p.reason)
		}
	}
	return nil
}

// reasons says once each what could not be read.
func (n *nas) reasons() []string {
	var out []string
	for _, p := range n.notRead {
		if !slices.Contains(out, p.reason) {
			out = append(out, p.reason)
		}
	}
	return out
}

func unknown(kind, name string, known []string) error {
	hint := ""
	if len(known) > 0 {
		slices.Sort(known)
		hint = ". There is " + strings.Join(cut(known, 20), ", ")
	}
	return status.Errorf(codes.NotFound, "there is no %s called %q%s", kind, clip(name, 120), hint)
}

func orEmpty(texts []string) []string {
	if texts == nil {
		return []string{}
	}
	return texts
}

// size writes bytes as TrueNAS does, in powers of 1,024.
func size(n int64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	value, unit := float64(n), 0
	for value >= 1024 && unit < len(units)-1 {
		value /= 1024
		unit++
	}
	if unit == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", value, units[unit])
}
