package truenas

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	typeSystem    = "System"
	typePool      = "Pool"
	typeDataset   = "Dataset"
	typeDisk      = "Disk"
	typeShare     = "Share"
	typeApp       = "App"
	typeVM        = "Virtual Machine"
	typeContainer = "LXC Container"

	// Both edges run from what is needed to what needs it, so an asset's downstream is what a change to it touches.
	edgeContains  = "CONTAINS"
	edgeDependsOn = "DEPENDS_ON"

	// appsFolder is where TrueNAS mounts what apps keep on the pool chosen for them.
	appsFolder = "/mnt/.ix-apps"
)

type discovery struct {
	*nas
	name   string
	result pluginsdk.DiscoveryResult
	// names holds the exact name behind each MRN given out, and sent the MRNs of the assets sent, so no edge points at an asset that is not there.
	names  map[string]string
	sent   map[string]bool
	locked map[string]bool
	// hidden are the pools whose datasets were not read, so what is on them is known by its pool alone.
	hidden map[string]bool
	// data maps the ID and the folder of each dataset and pool to its MRN.
	data map[string]string
}

func discover(ctx context.Context, c *client) (*pluginsdk.DiscoveryResult, error) {
	n := &nas{c: c}
	for _, read := range []func(context.Context) error{n.readSystem, n.readPools, n.readDatasets, n.readDisks, n.readShares, n.readApps, n.readMachines} {
		if err := read(ctx); err != nil {
			return nil, err
		}
	}
	name := firstOf(c.config.Name, shortHost(n.info.Host))
	if name == "" {
		return nil, errors.New("TrueNAS has no host name. Set the name in the catalog in the advanced settings") //nolint:staticcheck // a sentence that starts with a name
	}
	if warning := c.excess(); warning != "" {
		log.Warn().Msg(warning)
	}
	d := n.discovery(name)
	d.addAll()
	d.result.NotRead = d.unread()
	return &d.result, nil
}

func (n *nas) discovery(name string) *discovery {
	return &discovery{nas: n, name: name, names: map[string]string{}, sent: map[string]bool{}, locked: map[string]bool{}, hidden: map[string]bool{}, data: map[string]string{}}
}

// addAll turns what was read into assets and links. Pools and datasets come first, because the rest is linked to them.
func (d *discovery) addAll() {
	system := d.addSystem()
	d.addPools(system)
	d.addDatasets()
	d.addDisks(system)
	d.addShares(system)
	d.addApps(system)
	d.addMachines(system, typeVM, d.vms)
	d.addMachines(system, typeContainer, d.lxc)
}

// unread names what the run could not read, so that Marmot keeps what it knew of it. Where datasets are missing their pools are named too, without a type, because that also keeps the links a pool has to what is on it.
func (d *discovery) unread() []pluginsdk.NotRead {
	var out []pluginsdk.NotRead
	for _, p := range d.notRead {
		if p.under != "" {
			out = append(out, pluginsdk.NotRead{Under: d.data[p.under], Reason: p.reason})
			continue
		}
		out = append(out, pluginsdk.NotRead{Type: p.assetType, Reason: p.reason})
		if p.assetType == typeDataset {
			for _, pool := range d.pools {
				out = append(out, pluginsdk.NotRead{Under: d.data[pool.Name], Reason: p.reason})
			}
		}
	}
	return out
}

func shortHost(name string) string {
	short, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(name)), ".")
	return short
}

// mrn names an asset. MRNs ignore case and ZFS does not, so of two datasets named Media and media one carries a digest of its name.
func (d *discovery) mrn(assetType string, parts ...string) string {
	parts = slices.Concat([]string{d.name}, parts)
	exact := strings.Join(parts, "/")
	mrn := d.c.config.AssetMRN(assetType, provider, parts...)
	if other, taken := d.names[mrn]; taken && other != exact {
		parts[len(parts)-1] = fmt.Sprintf("%s~%.4x", parts[len(parts)-1], sha256.Sum256([]byte(exact)))
		return d.c.config.AssetMRN(assetType, provider, parts...)
	}
	d.names[mrn] = exact
	return mrn
}

func (d *discovery) add(assetType, name, mrn string, fields any) {
	d.sent[mrn] = true
	metadata := metadataOf(fields)
	d.result.Assets = append(d.result.Assets, pluginsdk.Asset{
		Name: &name, MRN: &mrn, Type: assetType, Providers: []string{provider},
		Metadata: metadata, Tags: pluginsdk.InterpolateTags(d.c.config.Tags, metadata),
	})
}

func metadataOf(fields any) map[string]any {
	data, err := json.Marshal(fields)
	if err != nil {
		panic(fmt.Sprintf("truenas: encoding %T: %v", fields, err))
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		panic(fmt.Sprintf("truenas: decoding %T: %v", fields, err))
	}
	return out
}

func (d *discovery) link(source, target, edge string) {
	if d.sent[source] && d.sent[target] && source != target {
		d.result.Lineage = append(d.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edge})
	}
}

func (d *discovery) count(mrn, metric string, value int64) {
	d.result.Statistics = append(d.result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: metric, Value: float64(value)})
}

func (d *discovery) addSystem() string {
	mrn := d.mrn(typeSystem)
	slices.Sort(d.addrs)
	d.add(typeSystem, d.name, mrn, SystemFields{
		Version: d.info.Version, HostName: shortHost(d.info.Host), Addresses: slices.Compact(d.addrs), Hardware: d.info.Product,
		CPUModel: d.info.Model, Memory: d.info.Memory, ECC: d.info.ECC, Credential: d.c.excess(),
	})
	return mrn
}

func (d *discovery) addPools(system string) {
	slices.SortFunc(d.pools, func(a, b pool) int { return strings.Compare(a.Name, b.Name) })
	for _, p := range d.pools {
		mrn := d.mrn(typePool, p.Name)
		d.data[p.Name], d.data["/mnt/"+p.Name] = mrn, mrn
		d.add(typePool, p.Name, mrn, PoolFields{Status: p.Status, Healthy: p.Healthy, Layout: p.layout(), LastScan: p.lastScan(), Path: p.Path})
		// The data of an offline pool is out of reach like that of a locked dataset.
		d.locked[mrn], d.hidden[mrn] = p.outOfSight(), p.outOfSight() || d.mustHaveRead(typeDataset) != nil
		d.link(system, mrn, edgeContains)
		if p.Size != nil && p.Allocated != nil {
			d.count(mrn, "total_bytes", *p.Size)
			d.count(mrn, "used_bytes", *p.Allocated)
		}
	}
}

// layout describes the groups of disks that hold the data.
func (p *pool) layout() string {
	groups := map[string]int{}
	for _, v := range p.Topology["data"] {
		text := "single disk"
		if len(v.Children) > 0 {
			kind := v.Type
			if kind == "MIRROR" {
				kind = "mirror"
			}
			text = fmt.Sprintf("%s of %d disks", kind, len(v.Children))
		}
		groups[text]++
	}
	var out []string
	for _, text := range slices.Sorted(maps.Keys(groups)) {
		if n := groups[text]; n > 1 {
			text = fmt.Sprintf("%d x %s", n, text)
		}
		out = append(out, text)
	}
	return strings.Join(out, ", ")
}

func (p *pool) lastScan() string {
	s := p.Scan
	if s == nil {
		return ""
	}
	kind := strings.ToLower(s.Function)
	switch s.State {
	case "FINISHED":
		return fmt.Sprintf("%s finished on %s with %d errors", kind, s.End.day(), s.Errors)
	case "SCANNING":
		if s.Pause != nil && !s.Pause.IsZero() {
			return fmt.Sprintf("%s paused since %s", kind, s.Pause.day())
		}
		return fmt.Sprintf("%s running since %s", kind, s.Start.day())
	}
	return fmt.Sprintf("%s of %s was %s", kind, s.Start.day(), strings.ToLower(s.State))
}

func (d *discovery) addDatasets() {
	slices.SortFunc(d.datasets, func(a, b *dataset) int { return strings.Compare(a.ID, b.ID) })
	for _, s := range d.datasets {
		// Of names that differ only in what an MRN ignores, the one an MRN can hold as it is keeps it, whichever came first.
		if strings.Contains(s.ID, "/") && s.ID == strings.ToLower(s.ID) && !strings.ContainsAny(s.ID, " ") {
			d.mrn(typeDataset, strings.Split(s.ID, "/")...)
		}
	}
	for _, s := range d.datasets {
		if !strings.Contains(s.ID, "/") {
			// The dataset at the top of a pool is the pool to people, so it is not told apart.
			d.locked[d.data[s.ID]] = s.Locked
			if s.Mountpoint != "" && d.data[s.ID] != "" {
				d.data[s.Mountpoint] = d.data[s.ID]
			}
			continue
		}
		mrn := d.mrn(typeDataset, strings.Split(s.ID, "/")...)
		parent := d.dataset(path.Dir(s.ID))
		d.data[s.ID], d.locked[mrn] = mrn, s.Locked
		if s.Mountpoint != "" {
			d.data[s.Mountpoint] = mrn
		}
		d.add(typeDataset, s.ID, mrn, DatasetFields{
			Kind: s.Type, Path: s.Mountpoint, Schedules: s.schedules, ReplicatedTo: s.replicatedTo, ReplicatedFrom: s.replicatedFrom,
			Quota: s.Quota.bytes(), OwnQuota: s.RefQuota.bytes(), VolumeSize: s.VolumeSize.bytes(),
			Encrypted: s.Encrypted, Locked: s.Locked, ReadOnly: s.ReadOnly.Raw == "on",
		})
		d.link(parent, mrn, edgeContains)
		d.count(mrn, "used_bytes", s.Used.bytes())
		d.count(mrn, "snapshot_bytes", s.SnapshotData.bytes())
	}
}

// dataset returns the MRN of a dataset, or of the closest one above it that is in the catalog.
func (d *discovery) dataset(id string) string {
	for ; id != "." && id != "/" && id != ""; id = path.Dir(id) {
		if mrn := d.data[id]; mrn != "" {
			return mrn
		}
	}
	return ""
}

// holder returns the MRN of the dataset or pool that a path of the server is on, or nothing for a path outside the pools.
func (d *discovery) holder(at string) string {
	if at == "" {
		return ""
	}
	at = path.Clean(at)
	switch volume, isVolume := strings.CutPrefix(at, "/dev/zvol/"); {
	case isVolume:
		// A device name can't hold a space, so there it is a plus.
		return firstOf(d.data[volume], d.dataset(strings.ReplaceAll(volume, "+", " ")))
	case at == appsFolder || strings.HasPrefix(at, appsFolder+"/"):
		return d.data[d.appsPool]
	case strings.HasPrefix(at, "/mnt/"):
		return d.dataset(at)
	}
	return ""
}

// certain drops the pool a path was found on when a dataset between them may just not have been read. Marmot keeps the link it had to that dataset.
func (d *discovery) certain(home, at string) string {
	if d.hidden[home] && d.data[path.Clean(at)] != home && !strings.HasPrefix(at, appsFolder) {
		return ""
	}
	return home
}

func (d *discovery) addDisks(system string) {
	slices.SortFunc(d.disks, func(a, b disk) int { return strings.Compare(a.Name, b.Name) })
	for _, k := range d.disks {
		mrn := d.mrn(typeDisk, k.id())
		if d.sent[mrn] {
			// Two disks with one serial number, as some virtual ones have.
			mrn = d.mrn(typeDisk, k.id(), k.Name)
		}
		d.add(typeDisk, firstOf(k.Model, "Disk")+" "+firstOf(strings.TrimSpace(k.Serial), k.id()), mrn, DiskFields{Device: k.Name, Serial: k.Serial, Model: k.Model, Kind: k.Type, Size: k.Size, Rotation: k.Rotation, Bus: k.Bus, Pool: k.Pool})
		d.link(system, mrn, edgeContains)
		d.link(mrn, d.data[k.Pool], edgeDependsOn)
	}
}

func (d *discovery) addShares(system string) {
	slices.SortFunc(d.shares, func(a, b *share) int {
		return strings.Compare(a.protocol+a.label(), b.protocol+b.label())
	})
	for i, s := range d.shares {
		if i > 0 && s.sameAs(d.shares[i-1]) {
			continue
		}
		end := i + 1
		for end < len(d.shares) && d.shares[end].sameAs(s) {
			end++
		}
		mrn := d.mrn(typeShare, append([]string{strings.ToLower(s.protocol)}, strings.Split(strings.Trim(s.label(), "/"), "/")...)...)
		home := d.holder(s.Path)
		fields := shareFields(d.shares[i:end])
		fields.Serving = fields.Serving && !d.locked[home]
		d.add(typeShare, s.label(), mrn, fields)
		d.link(system, mrn, edgeContains)
		d.link(d.certain(home, s.Path), mrn, edgeDependsOn)
	}
}

func (s *share) sameAs(other *share) bool {
	return s.protocol == other.protocol && s.label() == other.label()
}

// shareFields sums up a share. NFS may share one folder several times, each for other clients, and then only those switched on count while there are any.
func shareFields(all []*share) ShareFields {
	on := slices.DeleteFunc(slices.Clone(all), func(s *share) bool { return !s.Enabled })
	if len(on) > 0 {
		all = on
	}
	f := ShareFields{Protocol: all[0].protocol, Path: all[0].Path, Purpose: all[0].Purpose, Enabled: len(on) > 0, Serving: all[0].serving, ReadOnly: true}
	anyone := false
	for _, s := range all {
		f.ReadOnly = f.ReadOnly && s.ReadOnly
		f.Clients = slices.Concat(f.Clients, s.Networks, s.Hosts)
		anyone = anyone || len(s.Networks)+len(s.Hosts) == 0
	}
	slices.Sort(f.Clients)
	if f.Clients = slices.Compact(f.Clients); anyone {
		f.Clients = nil
	}
	return f
}

func (d *discovery) addApps(system string) {
	slices.SortFunc(d.apps, func(a, b app) int { return strings.Compare(a.Name, b.Name) })
	for _, a := range d.apps {
		mrn := d.mrn(typeApp, a.Name)
		paths := a.paths()
		d.add(typeApp, a.Name, mrn, AppFields{
			State: a.State, Version: a.Version, HumanVersion: a.HumanVersion, Upgrade: a.Upgrade, ImageUpdates: a.ImageUpdates, Custom: a.Custom,
			Images: a.images(), Listens: a.listens(), Paths: paths,
		})
		d.link(system, mrn, edgeContains)
		// Whatever else it uses, the app itself is kept on this pool.
		d.needs(mrn, append(paths, appsFolder))
		d.linkProject(mrn, a.Name)
	}
}

// needs links an asset to each dataset or pool its paths are on.
func (d *discovery) needs(mrn string, paths []string) {
	var holders []string
	for _, p := range paths {
		holders = append(holders, d.certain(d.holder(p), p))
	}
	slices.Sort(holders)
	for _, holder := range slices.Compact(holders) {
		d.link(holder, mrn, edgeDependsOn)
	}
}

// linkProject links an app to the compose project it runs as, which the Docker plugin describes. Marmot draws the edge once that asset exists.
func (d *discovery) linkProject(mrn, name string) {
	docker := pluginsdk.BaseConfig{Zone: d.c.config.dockerZone()}
	d.result.Lineage = append(d.result.Lineage, pluginsdk.LineageEdge{
		Source: mrn, Target: docker.AssetMRN("Compose Project", "Docker", d.info.Host, "ix-"+name), Type: edgeContains,
	})
}

func (a *app) images() []string {
	var out []string
	for _, c := range a.Workloads.Containers {
		// What follows the digest mark repeats the version in a form nobody reads.
		image, _, _ := strings.Cut(c.Image, "@")
		out = append(out, image)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (a *app) listens() []string {
	var out []string
	for _, p := range a.Workloads.Ports {
		for _, h := range p.Host {
			out = append(out, fmt.Sprintf("%d/%s", h.Port, strings.ToLower(p.Protocol)))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// paths are the folders of the pools an app was given, without what TrueNAS keeps for it.
func (a *app) paths() []string {
	var out []string
	for _, v := range a.Workloads.Volumes {
		if strings.HasPrefix(v.Source, "/mnt/") {
			out = append(out, v.Source)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (d *discovery) addMachines(system, assetType string, machines []machine) {
	slices.SortFunc(machines, func(a, b machine) int { return strings.Compare(a.Name, b.Name) })
	for _, m := range machines {
		mrn := d.mrn(assetType, m.Name)
		paths := m.paths()
		d.add(assetType, m.Name, mrn, MachineFields{State: m.Status.State, AutoStart: m.Start, CPUs: m.VCPUs * max(m.Cores, 1) * max(m.Threads, 1), MemoryMiB: m.Memory, Paths: paths})
		d.link(system, mrn, edgeContains)
		if m.Dataset != "" {
			paths = append(paths, "/mnt/"+m.Dataset)
		}
		d.needs(mrn, paths)
	}
}

func (m *machine) paths() []string {
	var out []string
	for _, v := range m.Devices {
		if p := firstOf(v.Attributes.Path, v.Attributes.Source); p != "" {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
