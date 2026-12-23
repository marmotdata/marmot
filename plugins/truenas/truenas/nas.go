package truenas

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The structs here hold the fields the plugin asks TrueNAS for, and nothing else is decoded.

type systemInfo struct {
	Version string `json:"version"`
	Host    string `json:"hostname"`
	Product string `json:"system_product"`
	Model   string `json:"model"`
	Memory  int64  `json:"physmem"`
	ECC     bool   `json:"ecc_memory"`
}

type pool struct {
	Name      string `json:"name"`
	Status    string `json:"status"`
	Healthy   bool   `json:"healthy"`
	Warning   bool   `json:"warning"`
	Path      string `json:"path"`
	Size      *int64 `json:"size"`
	Allocated *int64 `json:"allocated"`
	Free      *int64 `json:"free"`
	Scan      *struct {
		Function string  `json:"function"`
		State    string  `json:"state"`
		Start    instant `json:"start_time"`
		End      instant `json:"end_time"`
		Errors   int64   `json:"errors"`
		// Pause is set while a scan is paused.
		Pause   *instant `json:"pause"`
		Percent float64  `json:"percentage"`
	} `json:"scan"`
	Topology map[string][]vdev `json:"topology"`
	// unlisted is set when TrueNAS leaves out even the dataset at the top of the pool, so it left out all of them.
	unlisted bool
}

// vdev is a group of disks or one disk. TrueNAS documents only that it is an object, so every field may be missing.
type vdev struct {
	Type     string `json:"type"`
	Status   string `json:"status"`
	Disk     string `json:"disk"`
	Children []vdev `json:"children"`
	Stats    struct {
		Read     int64 `json:"read_errors"`
		Write    int64 `json:"write_errors"`
		Checksum int64 `json:"checksum_errors"`
	} `json:"stats"`
}

// offline reports a pool TrueNAS knows and can't open, whose datasets it doesn't list.
func (p *pool) offline() bool {
	return p.Topology == nil || p.Status == "OFFLINE" || p.Status == "UNAVAIL"
}

// outOfSight reports a pool whose datasets TrueNAS doesn't list, whatever state it gives the pool.
func (p *pool) outOfSight() bool { return p.offline() || p.unlisted }

func (p *pool) unreadable() string {
	if !p.offline() {
		return fmt.Sprintf("Marmot can't read the datasets of the pool %s, because TrueNAS doesn't list them. The pool's state is %s.", p.Name, p.Status)
	}
	return fmt.Sprintf("Marmot can't read the datasets of the pool %s, because the pool is offline.", p.Name)
}

type dataset struct {
	ID             string   `json:"id"`
	Type           string   `json:"type"`
	Pool           string   `json:"pool"`
	Mountpoint     string   `json:"mountpoint"`
	Encrypted      bool     `json:"encrypted"`
	Locked         bool     `json:"locked"`
	Used           property `json:"used"`
	Available      property `json:"available"`
	Quota          property `json:"quota"`
	RefQuota       property `json:"refquota"`
	VolumeSize     property `json:"volsize"`
	OwnData        property `json:"usedbydataset"`
	SnapshotData   property `json:"usedbysnapshots"`
	ChildData      property `json:"usedbychildren"`
	ReadOnly       property `json:"readonly"`
	schedules      []string
	replicatedTo   []string
	replicatedFrom []string
}

func (d *dataset) covered() bool {
	return len(d.schedules)+len(d.replicatedTo)+len(d.replicatedFrom) > 0
}

// property is one ZFS property, which TrueNAS sends as an object with the value in several forms.
type property struct {
	Raw string `json:"rawvalue"`
}

func (p property) bytes() int64 {
	n, _ := strconv.ParseInt(p.Raw, 10, 64)
	return n
}

type disk struct {
	Name     string `json:"name"`
	Identity string `json:"identifier"`
	Serial   string `json:"serial"`
	Model    string `json:"model"`
	Type     string `json:"type"`
	Size     int64  `json:"size"`
	Rotation int    `json:"rotationrate"`
	Bus      string `json:"bus"`
	Pool     string `json:"pool"`
}

// id is what TrueNAS itself knows the disk by, such as {serial}WD-1 or {devicename}sda, without the kind in front. Device names change hands when the server restarts, so they come last.
func (d *disk) id() string {
	_, id, _ := strings.Cut(d.Identity, "}")
	return firstOf(strings.TrimSpace(id), strings.TrimSpace(d.Serial), d.Name)
}

type snapshotTask struct {
	Dataset   string   `json:"dataset"`
	Recursive bool     `json:"recursive"`
	Exclude   []string `json:"exclude"`
	Enabled   bool     `json:"enabled"`
	Keep      int      `json:"lifetime_value"`
	KeepUnit  string   `json:"lifetime_unit"`
	Schedule  schedule `json:"schedule"`
}

type schedule struct {
	Minute string `json:"minute"`
	Hour   string `json:"hour"`
	Day    string `json:"dom"`
	Month  string `json:"month"`
	Week   string `json:"dow"`
	Begin  string `json:"begin"`
	End    string `json:"end"`
}

var weekdays = map[string]string{
	"0": "Sunday", "1": "Monday", "2": "Tuesday", "3": "Wednesday", "4": "Thursday", "5": "Friday", "6": "Saturday", "7": "Sunday",
	"sun": "Sunday", "mon": "Monday", "tue": "Tuesday", "wed": "Wednesday", "thu": "Thursday", "fri": "Friday", "sat": "Saturday",
}

// String says when a task runs. A window that is not the whole day limits the times.
func (s schedule) String() string {
	begin, end := firstOf(s.Begin, "00:00"), firstOf(s.End, "23:59")
	if begin == "00:00" && end == "23:59" {
		return s.times()
	}
	return s.times() + " between " + begin + " and " + end
}

// times says the times in words, and as cron has them when they are none of the common ones.
func (s schedule) times() string {
	minute, err := strconv.Atoi(s.Minute)
	hour, hourErr := strconv.Atoi(s.Hour)
	at := fmt.Sprintf(" at %02d:%02d", hour, minute)
	switch weekday := weekdays[strings.ToLower(s.Week)]; {
	case err != nil || s.Month != "*" || hourErr != nil && s.Hour != "*" || s.Hour == "*" && (s.Day != "*" || s.Week != "*"):
	case s.Hour == "*":
		return "every hour"
	case s.Day == "*" && s.Week == "*":
		return "every day" + at
	case s.Day == "*" && weekday != "":
		return "every " + weekday + at
	case s.Week == "*" && !strings.ContainsAny(s.Day, ",-/"):
		return "on day " + s.Day + " of every month" + at
	}
	return "at the cron times " + strings.Join([]string{s.Minute, s.Hour, s.Day, s.Month, s.Week}, " ")
}

func (t *snapshotTask) String() string {
	unit := strings.ToLower(t.KeepUnit)
	if t.Keep != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%s, kept for %d %s", t.Schedule, t.Keep, unit)
}

type replication struct {
	Name      string    `json:"name"`
	Direction string    `json:"direction"`
	Transport string    `json:"transport"`
	Sources   []string  `json:"source_datasets"`
	Target    string    `json:"target_dataset"`
	Recursive bool      `json:"recursive"`
	Exclude   []string  `json:"exclude"`
	Enabled   bool      `json:"enabled"`
	State     taskState `json:"state"`
}

// taskState is how a task last ended. TrueNAS documents it as a text and as an object.
type taskState string

func (s *taskState) UnmarshalJSON(data []byte) error {
	var object struct {
		State string `json:"state"`
	}
	var text string
	if json.Unmarshal(data, &object) == nil {
		text = object.State
	} else {
		_ = json.Unmarshal(data, &text)
	}
	*s = taskState(text)
	return nil
}

type share struct {
	protocol string
	Name     string   `json:"name"`
	Path     string   `json:"path"`
	Enabled  bool     `json:"enabled"`
	ReadOnly bool     `json:"readonly"`
	RO       bool     `json:"ro"`
	Purpose  string   `json:"purpose"`
	Networks []string `json:"networks"`
	Hosts    []string `json:"hosts"`
	serving  bool
}

// label names a share as its clients know it.
func (s *share) label() string { return firstOf(s.Name, s.Path) }

type app struct {
	Name         string `json:"name"`
	State        string `json:"state"`
	Version      string `json:"version"`
	HumanVersion string `json:"human_version"`
	Latest       string `json:"latest_version"`
	Upgrade      bool   `json:"upgrade_available"`
	ImageUpdates bool   `json:"image_updates_available"`
	Custom       bool   `json:"custom_app"`
	Workloads    struct {
		Ports []struct {
			Protocol string `json:"protocol"`
			Host     []struct {
				Port int `json:"host_port"`
			} `json:"host_ports"`
		} `json:"used_ports"`
		Containers []struct {
			Service string `json:"service_name"`
			Image   string `json:"image"`
			State   string `json:"state"`
		} `json:"container_details"`
		Volumes []struct {
			Source string `json:"source"`
			Type   string `json:"type"`
		} `json:"volumes"`
	} `json:"active_workloads"`
}

// machine is a virtual machine or an LXC container.
type machine struct {
	Name    string `json:"name"`
	VCPUs   int    `json:"vcpus"`
	Cores   int    `json:"cores"`
	Threads int    `json:"threads"`
	Memory  int64  `json:"memory"`
	Start   bool   `json:"autostart"`
	Dataset string `json:"dataset"`
	Status  struct {
		State string `json:"state"`
	} `json:"status"`
	// A display device has a password here, which is never decoded.
	Devices []struct {
		Attributes struct {
			Path   string `json:"path"`
			Source string `json:"source"`
		} `json:"attributes"`
	} `json:"devices"`
}

type alert struct {
	Class     string  `json:"klass"`
	Level     string  `json:"level"`
	Text      string  `json:"text"`
	Formatted string  `json:"formatted"`
	Since     instant `json:"datetime"`
	Dismissed bool    `json:"dismissed"`
}

// instant is a time as TrueNAS sends it: an object with milliseconds, or a text.
type instant struct{ time.Time }

func (t *instant) UnmarshalJSON(data []byte) error {
	var object struct {
		Millis int64 `json:"$date"`
	}
	if json.Unmarshal(data, &object) == nil {
		if object.Millis != 0 {
			t.Time = time.UnixMilli(object.Millis).UTC()
		}
		return nil
	}
	var text string
	if json.Unmarshal(data, &text) == nil {
		t.Time, _ = time.Parse(time.RFC3339, text)
	}
	return nil
}

func (t instant) day() string {
	if t.IsZero() {
		return "an unknown day"
	}
	return t.UTC().Format(time.DateOnly)
}

// notRead is a part this run could not read: the assets of a type, in one pool or all of them.
type notRead struct{ under, assetType, reason string }

// nas is what one connection read, for a run or for one answer.
type nas struct {
	c        *client
	info     systemInfo
	addrs    []string
	pools    []pool
	datasets []*dataset
	disks    []disk
	shares   []*share
	apps     []app
	appsPool string
	vms      []machine
	lxc      []machine
	notRead  []notRead
}

// optional runs the reads behind the assets of one type. A part the key may not read is named and left to the catalog, and any other failure ends the run, since what is missing would be taken as removed.
func (n *nas) optional(assetType, what string, read func() error) error {
	err := read()
	var refused *callError
	if errors.As(err, &refused) && refused.denied() {
		n.leaveOut("", assetType, fmt.Sprintf("Marmot can't read the %s, because its API key may not. Give the user %s the role Readonly Admin.", what, n.c.config.Username))
		return nil
	}
	return err
}

func (n *nas) leaveOut(under, assetType, reason string) {
	n.notRead = append(n.notRead, notRead{under, assetType, reason})
}

func (n *nas) readSystem(ctx context.Context) error {
	if err := n.c.call(ctx, "system.info", &n.info); err != nil {
		return err
	}
	var addresses []struct {
		Address string `json:"address"`
	}
	if err := n.c.call(ctx, "interface.ip_in_use", &addresses, map[string]any{"ipv6": false}); err != nil {
		return err
	}
	for _, a := range addresses {
		n.addrs = append(n.addrs, a.Address)
	}
	return nil
}

func (n *nas) readPools(ctx context.Context) error {
	return n.optional(typePool, "pools", func() (err error) {
		n.pools, err = query[pool](ctx, n.c, "pool.query", nil, nil, "name", "status", "healthy", "warning", "path", "size", "allocated", "free", "scan", "topology")
		for i := range n.pools {
			if p := &n.pools[i]; p.offline() {
				n.leaveOut(p.Name, typeDataset, p.unreadable())
			}
		}
		return err
	})
}

// internal are the datasets TrueNAS keeps for itself, under each pool.
var internal = []string{".system", "ix-apps", "ix-applications", ".ix-virt", ".truenas_containers"}

func (n *nas) readDatasets(ctx context.Context) error {
	return n.optional(typeDataset, "datasets", func() error {
		all, err := query[*dataset](ctx, n.c, "pool.dataset.query", nil, map[string]any{
			"flat": true, "retrieve_user_props": false,
			"properties": []string{"used", "available", "quota", "refquota", "volsize", "usedbydataset", "usedbysnapshots", "usedbychildren", "readonly", "mountpoint", "encryption", "keystatus"},
		}, "id", "type", "pool", "mountpoint", "encrypted", "locked", "used", "available", "quota", "refquota", "volsize", "usedbydataset", "usedbysnapshots", "usedbychildren", "readonly")
		if err != nil {
			return err
		}
		snapshots, err := query[snapshotTask](ctx, n.c, "pool.snapshottask.query", nil, nil, "dataset", "recursive", "exclude", "enabled", "lifetime_value", "lifetime_unit", "schedule")
		if err != nil {
			return err
		}
		replications, err := n.replications(ctx)
		if err != nil {
			return err
		}
		for i := range n.pools {
			p := &n.pools[i]
			p.unlisted = !slices.ContainsFunc(all, func(d *dataset) bool { return d.ID == p.Name })
			if p.unlisted && !p.offline() {
				n.leaveOut(p.Name, typeDataset, p.unreadable())
			}
		}
		for _, d := range all {
			if !isInternal(d.ID) {
				d.cover(snapshots, replications)
				n.datasets = append(n.datasets, d)
			}
		}
		return nil
	})
}

func (n *nas) replications(ctx context.Context) ([]replication, error) {
	return query[replication](ctx, n.c, "replication.query", nil, nil, "name", "direction", "transport", "source_datasets", "target_dataset", "recursive", "exclude", "enabled", "state")
}

func isInternal(id string) bool {
	_, rest, _ := strings.Cut(id, "/")
	first, _, _ := strings.Cut(rest, "/")
	for _, name := range internal {
		if first == name {
			return true
		}
	}
	return strings.HasPrefix(id, "boot-pool/") || id == "boot-pool"
}

// cover notes which tasks look after a dataset.
func (d *dataset) cover(snapshots []snapshotTask, replications []replication) {
	for _, t := range snapshots {
		if t.Enabled && covers(d.ID, t.Dataset, t.Recursive, t.Exclude) {
			d.schedules = append(d.schedules, t.String())
		}
	}
	for _, r := range replications {
		if !r.Enabled {
			continue
		}
		local, elsewhere := r.Transport == "LOCAL", " on another system"
		if local {
			elsewhere = ""
		}
		if (local || r.Direction != "PULL") && r.copies(d.ID) {
			below := strings.TrimPrefix(d.ID, strings.TrimPrefix(r.base(), "."))
			d.replicatedTo = append(d.replicatedTo, path.Join(r.Target, below)+elsewhere)
		}
		if (local || r.Direction == "PULL") && within(d.ID, r.Target) {
			if source := path.Join(r.base(), strings.TrimPrefix(d.ID, r.Target)); r.copies(source) {
				d.replicatedFrom = append(d.replicatedFrom, source+elsewhere)
			}
		}
	}
}

// covers reports whether a task on one dataset takes in another. What is left out is a dataset with all below it, or a pattern for a whole name in which a star matches slashes too.
func covers(id, root string, recursive bool, exclude []string) bool {
	if !within(id, root) || id != root && !recursive {
		return false
	}
	return !slices.ContainsFunc(exclude, func(pattern string) bool {
		flat := strings.NewReplacer("/", "\x00", "[!", "[^").Replace(pattern)
		match, _ := path.Match(flat, strings.ReplaceAll(id, "/", "\x00"))
		return match || within(id, pattern)
	})
}

func within(id, root string) bool { return id == root || strings.HasPrefix(id, root+"/") }

func (r *replication) copies(source string) bool {
	return slices.ContainsFunc(r.Sources, func(root string) bool { return covers(source, root, r.Recursive, r.Exclude) })
}

// base is what the names of all sources start with. A copy has the name of the target and then what follows the base in the name of its source.
func (r *replication) base() string {
	if len(r.Sources) == 0 {
		return ""
	}
	base := r.Sources[0]
	for _, s := range r.Sources {
		for base != "." && !within(s, base) {
			base = path.Dir(base)
		}
	}
	return base
}

func (n *nas) readDisks(ctx context.Context) error {
	return n.optional(typeDisk, "disks", func() (err error) {
		n.disks, err = query[disk](ctx, n.c, "disk.query", nil, map[string]any{"pools": true}, "name", "identifier", "serial", "model", "type", "size", "rotationrate", "bus", "pool")
		return err
	})
}

func (n *nas) readShares(ctx context.Context) error {
	return n.optional(typeShare, "shares", func() error {
		services, err := query[struct {
			Name  string `json:"service"`
			State string `json:"state"`
		}](ctx, n.c, "service.query", []any{[]any{"service", "in", []string{"cifs", "nfs"}}}, nil, "service", "state")
		if err != nil {
			return err
		}
		running := map[string]bool{}
		for _, s := range services {
			running[s.Name] = s.State == "RUNNING"
		}
		smb, err := query[*share](ctx, n.c, "sharing.smb.query", nil, nil, "name", "path", "enabled", "readonly", "purpose")
		if err != nil {
			return err
		}
		for _, s := range smb {
			s.protocol, s.serving = "SMB", s.Enabled && running["cifs"]
		}
		nfs, err := query[*share](ctx, n.c, "sharing.nfs.query", nil, nil, "path", "enabled", "ro", "networks", "hosts")
		if err != nil {
			return err
		}
		for _, s := range nfs {
			s.protocol, s.serving, s.ReadOnly = "NFS", s.Enabled && running["nfs"], s.RO
		}
		n.shares = slices.Concat(smb, nfs)
		return nil
	})
}

func (n *nas) readApps(ctx context.Context) error {
	return n.optional(typeApp, "apps", func() error {
		var service struct {
			Status string `json:"status"`
		}
		if err := n.c.call(ctx, "docker.status", &service); err != nil {
			return err
		}
		switch service.Status {
		case "UNCONFIGURED":
			return n.appsLeftBehind(ctx)
		case "RUNNING":
		default:
			n.leaveOut("", typeApp, "Marmot can't read the apps, because the apps service of TrueNAS isn't running.")
			return nil
		}
		var settings struct {
			Pool string `json:"pool"`
		}
		if err := n.c.call(ctx, "docker.config", &settings); err != nil {
			return err
		}
		n.appsPool = settings.Pool
		var err error
		n.apps, err = query[app](ctx, n.c, "app.query", nil, nil, "name", "state", "version", "human_version", "latest_version", "upgrade_available", "image_updates_available", "custom_app", "active_workloads")
		return err
	})
}

// appsLeftBehind tells a server that never had apps from one whose pool for apps was taken away. The apps are then kept on that pool and come back with it.
func (n *nas) appsLeftBehind(ctx context.Context) error {
	if n.pools == nil {
		if err := n.readPools(ctx); err != nil {
			return err
		}
	}
	if err := n.mustHaveRead(typePool); err != nil {
		n.leaveOut("", typeApp, "Marmot can't tell whether there are apps, because no pool is chosen for them in TrueNAS and Marmot can't read the pools.")
		return nil //nolint:nilerr // what can't be read is named, not a failure
	}
	for i := range n.pools {
		if p := &n.pools[i]; p.outOfSight() || p.Status != "ONLINE" && p.Status != "DEGRADED" {
			n.leaveOut("", typeApp, fmt.Sprintf("Marmot can't tell whether there are apps, because no pool is chosen for them in TrueNAS and the state of the pool %s is %s.", p.Name, p.Status))
			return nil
		}
		left, err := n.exists(ctx, n.pools[i].Name+"/ix-apps")
		if err != nil {
			return err
		}
		if left {
			n.leaveOut("", typeApp, fmt.Sprintf("Marmot can't read the apps, because no pool is chosen for them in TrueNAS. The pool %s still has what earlier apps kept there, so choose it again to get them back.", n.pools[i].Name))
			return nil
		}
	}
	return nil
}

// exists looks for a dataset TrueNAS keeps for itself, which its lists leave out unless they are asked for it by name.
func (n *nas) exists(ctx context.Context, id string) (bool, error) {
	var found []struct {
		Name string `json:"name"`
	}
	err := n.c.call(ctx, "zfs.resource.query", &found, map[string]any{"paths": []string{id}, "properties": nil})
	var refused *callError
	if errors.As(err, &refused) && refused.missing() {
		// TrueNAS 25.04 can only count the snapshots, and writes a warning to its log when there is no such dataset.
		var count int
		if err = n.c.call(ctx, "pool.dataset.snapshot_count", &count, id); err == nil {
			return true, nil
		}
	}
	if errors.As(err, &refused) && (refused.name == "EINVAL" || refused.name == "ENOENT") {
		// This is how versions before 27 answer for a dataset that isn't there. Later ones send an empty list.
		return false, nil
	}
	return len(found) > 0, err
}

func (n *nas) readMachines(ctx context.Context) error {
	err := n.optional(typeVM, "virtual machines", func() (err error) {
		n.vms, err = query[machine](ctx, n.c, "vm.query", nil, nil, "name", "vcpus", "cores", "threads", "memory", "autostart", "status", "devices")
		return err
	})
	if err != nil {
		return err
	}
	return n.optional(typeContainer, "LXC containers", func() (err error) {
		n.lxc, err = query[machine](ctx, n.c, "container.query", nil, nil, "name", "memory", "autostart", "status", "dataset", "devices")
		var refused *callError
		if errors.As(err, &refused) && refused.missing() {
			// Before TrueNAS 27 the API doesn't show them.
			return nil
		}
		return err
	})
}

func (n *nas) alerts(ctx context.Context) ([]alert, error) {
	var all []alert
	if err := n.c.call(ctx, "alert.list", &all); err != nil {
		return nil, err
	}
	return all, nil
}

func firstOf(texts ...string) string {
	for _, t := range texts {
		if t != "" {
			return t
		}
	}
	return ""
}
