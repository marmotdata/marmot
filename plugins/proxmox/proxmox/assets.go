package proxmox

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"golang.org/x/sync/errgroup"
)

const (
	typeNode      = "Node"
	typeVM        = "Virtual Machine"
	typeContainer = "LXC Container"
	typeStorage   = "Storage"

	// Both edges run from what is needed to what needs it, so an asset's downstream is what a change to it touches.
	edgeContains  = "CONTAINS"
	edgeDependsOn = "DEPENDS_ON"

	privilegeAgent = "VM.GuestAgent.Audit"
)

// discovery builds the assets of one cluster, or of one node that is alone.
type discovery struct {
	config *Config
	// name is the first part of every guest's and storage's MRN.
	name    string
	cluster string
	result  pluginsdk.DiscoveryResult
	// names holds the exact name behind each MRN given out, and sent the MRNs of the assets sent, so no edge points at an asset that is not there.
	names map[string]string
	sent  map[string]bool
	// off holds the nodes that are switched off or out of reach.
	off []string
}

// guest is all that was read about one guest.
type guest struct {
	resource
	config    *guestConfig
	inside    inside
	snapshots int
}

func (g *guest) assetType() string { return guestType(g.Type) }

func guestType(kind string) string {
	if kind == kindCT {
		return typeContainer
	}
	return typeVM
}

func (g *guest) name() string {
	switch {
	case g.config.Name != "":
		return g.config.Name
	case g.config.Hostname != "":
		return g.config.Hostname
	case g.Name != "":
		return g.Name
	}
	return guestType(g.Type) + " " + g.id()
}

// checkAccess refuses a token that cannot see everything. Proxmox leaves what a token may not see out of its lists without a word, so a missing right would read as removed guests.
func checkAccess(p permissions, token string) error {
	for _, needed := range []struct{ path, privilege string }{
		// Proxmox always lists /vms and /storage, where a role of their own replaces the one from /.
		{"/", "Sys.Audit"}, {"/", "VM.Audit"}, {"/", "Datastore.Audit"}, {"/vms", "VM.Audit"}, {"/storage", "Datastore.Audit"},
	} {
		if !p[needed.path][needed.privilege] {
			return fmt.Errorf("the token %s can't read everything yet: it has no right to read all of %s. In Proxmox open Datacenter, Permissions, select Add, API Token Permission, and give it the path /, the role PVEAuditor and Propagate, and no other role on %[2]s", token, needed.path)
		}
	}
	return nil
}

// tooStrong warns of a token that can do more than read, and is empty for one that can't. It is no reason to refuse: whose server it is decides.
func tooStrong(p permissions, token string) string {
	for _, privileges := range p {
		for privilege := range privileges {
			if !strings.HasSuffix(privilege, ".Audit") {
				return fmt.Sprintf("The token %s can change your Proxmox, and Marmot only needs to read. We recommend one that only reads: in Proxmox open Datacenter, Permissions, API Tokens, tick Privilege Separation for it, and give it only the role PVEAuditor", token)
			}
		}
	}
	return ""
}

func discover(ctx context.Context, c *client, config *Config) (*pluginsdk.DiscoveryResult, error) {
	rights, err := c.permissions(ctx)
	if err != nil {
		return nil, err
	}
	if err := checkAccess(rights, c.s.apiToken.name); err != nil {
		return nil, err
	}
	if warning := tooStrong(rights, c.s.apiToken.name); warning != "" {
		log.Warn().Msg(warning)
	}
	members, err := c.members(ctx)
	if err != nil {
		return nil, err
	}
	d := &discovery{config: config, name: config.Name, names: map[string]string{}, sent: map[string]bool{}}
	nodes, err := d.nodes(members)
	if err != nil {
		return nil, err
	}
	resources, err := c.resources(ctx)
	if err != nil {
		return nil, err
	}
	var places []storageConfig
	if err := c.get(ctx, "/storage", nil, &places); err != nil {
		return nil, err
	}
	noJob, err := c.noBackupJob(ctx)
	if err != nil {
		return nil, err
	}

	if err := d.checkPlaces(resources, nodes); err != nil {
		return nil, err
	}

	for _, node := range nodes {
		status, err := c.nodeStatus(ctx, node)
		if err != nil {
			return nil, err
		}
		d.addNode(node, status)
	}
	_, mayAskAgent := rights["/vms"][privilegeAgent]
	guests, err := c.guests(ctx, resources, nodes, mayAskAgent)
	if err != nil {
		return nil, err
	}
	guests = slices.DeleteFunc(guests, func(g *guest) bool {
		if g.Status != stateUnknown {
			return false
		}
		// One reason for all of a node, which Marmot then shows as one line.
		d.notRead(d.guestMRN(g.Type, g.id()), fmt.Sprintf("Proxmox doesn't know the state of some guests on the node %s, often because a storage there doesn't answer.", g.Node))
		return true
	})
	d.addStorages(resources, places, nodes)
	d.addGuests(guests, noJob)
	d.addOff(resources)
	return &d.result, nil
}

// notRead names an asset that is there but could not be read, so that Marmot keeps it and what is in it.
func (d *discovery) notRead(mrn, reason string) {
	d.result.NotRead = append(d.result.NotRead, pluginsdk.NotRead{Under: mrn, Reason: reason})
}

// addOff names the nodes that are off with all that Proxmox lists on them. The node alone is not enough: a guest that moved there since the last run is still known to be in the node it left.
func (d *discovery) addOff(resources []resource) {
	named := map[string]bool{}
	for _, node := range d.off {
		reason := fmt.Sprintf("The node %s is off or out of reach.", node)
		d.notRead(d.nodeMRN(node), reason)
		for _, r := range resources {
			var mrn string
			switch {
			case r.Node != node:
				continue
			case r.isGuest():
				mrn = d.guestMRN(r.Type, r.id())
			case r.Type == "storage":
				mrn = d.storageMRN(r.Node, r.Storage, bool(r.Shared))
			}
			// A shared storage is listed on each node.
			if mrn != "" && !d.sent[mrn] && !named[mrn] {
				named[mrn] = true
				d.notRead(mrn, reason)
			}
		}
	}
}

// nodes returns the nodes to read, and keeps those that are off for later. Nothing of them is sent, because sending them with less would wipe what the catalog knows just when someone needs it.
func (d *discovery) nodes(members []member) ([]string, error) {
	var names []string
	for _, m := range members {
		switch {
		case m.Type == "cluster":
			d.cluster = m.Name
		case m.Type != "node" || d.skips(m.Name):
		case !bool(m.Online):
			d.off = append(d.off, m.Name)
		default:
			names = append(names, m.Name)
		}
	}
	slices.Sort(d.off)
	slices.Sort(names)
	if len(names) == 0 && len(d.off) > 0 {
		return nil, fmt.Errorf("every node that is to be read is off: %s", strings.Join(d.off, ", "))
	}
	if len(names) == 0 {
		return nil, errors.New("there is no node left to read. Check the nodes to leave out in the advanced settings")
	}
	if d.name == "" {
		d.name = d.cluster
	}
	if d.name == "" {
		d.name = names[0]
	}
	return names, nil
}

// checkPlaces fails the run when a guest or storage is on a node Proxmox doesn't count among its own, as after a node was removed, since it can't be read and would be taken for removed.
func (d *discovery) checkPlaces(resources []resource, nodes []string) error {
	for _, r := range resources {
		if (r.isGuest() || r.Type == "storage") && !slices.Contains(nodes, r.Node) && !slices.Contains(d.off, r.Node) && !d.skips(r.Node) {
			return fmt.Errorf("Proxmox lists guests or storages on the node %s, which is not a part of the cluster. If the node is gone for good, add it to the nodes to leave out in the advanced settings", r.Node) //nolint:staticcheck // a sentence that starts with a name
		}
	}
	return nil
}

func (d *discovery) skips(node string) bool {
	return slices.ContainsFunc(d.config.SkipNodes, func(n string) bool { return strings.EqualFold(strings.TrimSpace(n), node) })
}

// guests reads every guest on the given nodes.
func (c *client) guests(ctx context.Context, resources []resource, nodes []string, mayAskAgent bool) ([]*guest, error) {
	var out []*guest
	for _, r := range resources {
		if r.isGuest() && slices.Contains(nodes, r.Node) {
			out = append(out, &guest{resource: r})
		}
	}
	slices.SortFunc(out, func(a, b *guest) int { return int(a.VMID - b.VMID) })
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(maxCalls)
	for _, g := range out {
		group.Go(func() error { return c.readGuest(ctx, g, mayAskAgent) })
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	// What was removed while the run was reading has no settings.
	return slices.DeleteFunc(out, func(g *guest) bool { return g.config == nil && g.Status != stateUnknown }), nil
}

// readGuest reads one guest, and when that fails looks once whether it was removed or moved to another node meanwhile.
func (c *client) readGuest(ctx context.Context, g *guest, mayAskAgent bool) error {
	err := c.tryGuest(ctx, g, mayAskAgent)
	var refused *apiError
	if !errors.As(err, &refused) {
		return err
	}
	now, listErr := c.resources(ctx)
	if listErr != nil {
		return err
	}
	i := slices.IndexFunc(now, func(r resource) bool { return r.isGuest() && r.VMID == g.VMID })
	switch {
	case i < 0:
		g.config, g.Status = nil, ""
		return nil
	case now[i].Node == g.Node && now[i].Type == g.Type:
		return err
	}
	g.resource = now[i]
	return c.tryGuest(ctx, g, mayAskAgent)
}

func (c *client) tryGuest(ctx context.Context, g *guest, mayAskAgent bool) error {
	if g.Status == stateUnknown {
		return nil
	}
	conf, err := c.guestConfig(ctx, &g.resource)
	if err != nil {
		return err
	}
	snapshots, err := c.snapshots(ctx, &g.resource)
	if err != nil {
		return err
	}
	if g.inside, err = c.inside(ctx, &g.resource, conf, mayAskAgent); err != nil {
		return err
	}
	g.config, g.snapshots = conf, len(snapshots)
	return nil
}

// mrn names an asset. MRNs ignore case and Proxmox does not, so of two storages named NAS and nas the second carries a digest of its name.
func (d *discovery) mrn(assetType string, parts ...string) string {
	exact := strings.Join(parts, "/")
	mrn := d.config.AssetMRN(assetType, provider, parts...)
	if other, taken := d.names[mrn]; taken && other != exact {
		parts = slices.Clone(parts)
		parts[len(parts)-1] = fmt.Sprintf("%s~%.4x", parts[len(parts)-1], sha256.Sum256([]byte(exact)))
		return d.config.AssetMRN(assetType, provider, parts...)
	}
	d.names[mrn] = exact
	return mrn
}

// nodeMRN uses the node's name alone, so that other plugins that know the machine's host name can name it too.
func (d *discovery) nodeMRN(node string) string {
	if d.cluster == "" {
		node = d.name
	}
	return d.mrn(typeNode, node)
}

func (d *discovery) guestMRN(kind, vmid string) string { return d.mrn(guestType(kind), d.name, vmid) }

// storageMRN names a storage once when all nodes share it, and once per node when each has its own under that name.
func (d *discovery) storageMRN(node, storage string, shared bool) string {
	if shared {
		return d.mrn(typeStorage, d.name, storage)
	}
	return d.mrn(typeStorage, d.name, node, storage)
}

// add sends one asset, tagged as the config says.
func (d *discovery) add(assetType, name, mrn string, fields any) {
	d.sent[mrn] = true
	metadata := metadataOf(fields)
	d.result.Assets = append(d.result.Assets, pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(d.config.Tags, metadata),
	})
}

func metadataOf(fields any) map[string]any {
	data, err := json.Marshal(fields)
	if err != nil {
		panic(fmt.Sprintf("proxmox: encoding %T: %v", fields, err))
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		panic(fmt.Sprintf("proxmox: decoding %T: %v", fields, err))
	}
	return out
}

func (d *discovery) link(source, target, edge string) {
	if d.sent[source] && d.sent[target] && source != target {
		d.result.Lineage = append(d.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edge})
	}
}

func (d *discovery) count(mrn, metric string, value float64) {
	d.result.Statistics = append(d.result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: metric, Value: value})
}

func (d *discovery) addNode(node string, s *nodeStatus) {
	mrn := d.nodeMRN(node)
	d.add(typeNode, node, mrn, NodeFields{
		Cluster: d.cluster, Version: plainVersion(s.Version), CPUModel: s.CPUInfo.Model, CPUs: int(s.CPUInfo.CPUs),
		Memory: int64(s.Memory.Total), HostName: joinName(node),
	})
}

// plainVersion takes 9.3.1 out of pve-manager/9.3.1/2d1a8e4b6f.
func plainVersion(text string) string {
	if parts := strings.Split(text, "/"); len(parts) > 1 {
		return parts[1]
	}
	return text
}

// joinName is a host name in the form in which plugins compare them: lower case and without its domain.
func joinName(host string) string {
	short, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(host)), ".")
	return short
}

func (d *discovery) addStorages(resources []resource, places []storageConfig, nodes []string) {
	where := map[string]storageConfig{}
	for _, p := range places {
		where[p.Storage] = p
	}
	users := map[string][]string{}
	sized := map[string]bool{}
	var list []resource
	for _, r := range resources {
		if r.Type != "storage" {
			continue
		}
		// Proxmox lists the storages of a node that is off too. A shared one still belongs to it, and all of them take part in giving out names, which would change otherwise.
		if slices.Contains(nodes, r.Node) || slices.Contains(d.off, r.Node) {
			list = append(list, r)
			users[r.Storage] = append(users[r.Storage], r.Node)
		}
	}
	slices.SortFunc(list, func(a, b resource) int {
		return strings.Compare(a.Storage+"/"+a.Node, b.Storage+"/"+b.Node)
	})
	for _, r := range list {
		mrn := d.storageMRN(r.Node, r.Storage, bool(r.Shared))
		if slices.Contains(d.off, r.Node) {
			continue
		}
		name := r.Storage
		f := StorageFields{Kind: r.Kind, Shared: bool(r.Shared), Nodes: []string{r.Node}, Content: splitList(r.Content)}
		if r.Shared {
			f.Nodes = slices.Sorted(slices.Values(users[r.Storage]))
		} else {
			name = fmt.Sprintf("%s (%s)", r.Storage, r.Node)
		}
		p := where[r.Storage]
		f.Server, f.RemotePath = p.Server, firstOf(p.Export, p.Share, p.Datastore)
		if f.Server == "" {
			f.Path = firstOf(p.Path, p.Pool)
		}
		if !d.sent[mrn] {
			d.add(typeStorage, name, mrn, f)
		}
		// A storage a node can't reach has no size there, which is not a size of zero, so the first node with one counts.
		if r.MaxDisk > 0 && !sized[mrn] {
			sized[mrn] = true
			d.count(mrn, "used_bytes", float64(r.Disk))
			d.count(mrn, "total_bytes", float64(r.MaxDisk))
		}
		d.link(d.nodeMRN(r.Node), mrn, edgeContains)
	}
}

func firstOf(texts ...string) string {
	for _, t := range texts {
		if t != "" {
			return t
		}
	}
	return ""
}

// splitList sorts a list Proxmox writes with commas, semicolons or spaces, whose order can differ between answers.
func splitList(text string) []string {
	out := strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ';' || r == ' ' })
	slices.Sort(out)
	return slices.Compact(out)
}

func (d *discovery) addGuests(guests []*guest, noJob map[number]bool) {
	kinds := map[string]string{}
	named := map[string]int{}
	for _, g := range guests {
		kinds[g.id()] = g.Type
		named[strings.ToLower(g.inside.hostName)]++
		d.sent[d.guestMRN(g.Type, g.id())] = true
	}
	for _, g := range guests {
		mrn := d.guestMRN(g.Type, g.id())
		f := g.fields()
		if !f.Template {
			covered := !noJob[g.VMID]
			f.BackupJob = &covered
		}
		d.add(g.assetType(), g.name(), mrn, f)
		d.count(mrn, "snapshots", float64(g.snapshots))

		d.link(d.nodeMRN(g.Node), mrn, edgeContains)
		var needs []string
		for _, disk := range g.config.disks {
			for _, shared := range []bool{true, false} {
				if storage := disk.storage(); storage != "" {
					needs = append(needs, d.storageMRN(g.Node, storage, shared))
				}
			}
		}
		for _, id := range f.ClonedFrom {
			template := fmt.Sprint(id)
			needs = append(needs, d.guestMRN(kinds[template], template))
		}
		slices.Sort(needs)
		for _, n := range slices.Compact(needs) {
			d.link(n, mrn, edgeDependsOn)
		}
		// Two guests with one host name can't be told apart by it, so neither is linked.
		if host := g.inside.hostName; host != "" && named[strings.ToLower(host)] == 1 {
			d.linkDocker(mrn, host)
		}
	}
}

// linkDocker sends the edge to the Docker host inside a guest by the name the Docker plugin gives it, which is the machine's host name. Only the edge is sent: Marmot draws it once a Docker pipeline describes that host and leaves it out otherwise.
func (d *discovery) linkDocker(guest, hostName string) {
	docker := pluginsdk.BaseConfig{Zone: d.config.dockerZone()}.AssetMRN("Host", "Docker", hostName)
	d.result.Lineage = append(d.result.Lineage, pluginsdk.LineageEdge{Source: guest, Target: docker, Type: edgeContains})
}

func (g *guest) fields() GuestFields {
	conf := g.config
	f := GuestFields{
		VMID: int(g.VMID), Node: g.Node, State: g.Status,
		StartAtBoot: bool(conf.OnBoot), Template: bool(conf.Template || g.Template), Protected: bool(conf.Protection),
		OSType: conf.OSType, CPUs: int(conf.Cores), HostName: joinName(g.inside.hostName), Addresses: g.inside.addresses,
		Tags: splitList(g.Tags), Pool: g.Pool, HA: g.HAState != "",
	}
	var memory number
	if memory.UnmarshalJSON([]byte(conf.Memory)) == nil {
		f.MemoryMiB = int(memory)
	}
	if g.Type == kindVM {
		f.CPUs = max(int(conf.Cores), 1) * max(int(conf.Sockets), 1)
		enabled := conf.agentEnabled()
		f.GuestAgent = &enabled
	} else {
		unprivileged := bool(conf.Unprivileged)
		f.Unprivileged = &unprivileged
	}
	for _, disk := range conf.disks {
		f.Disks = append(f.Disks, disk.String())
		if t := disk.template(); t != "" && t != g.id() {
			var id number
			if id.UnmarshalJSON([]byte(t)) == nil && !slices.Contains(f.ClonedFrom, int(id)) {
				f.ClonedFrom = append(f.ClonedFrom, int(id))
			}
		}
	}
	slices.Sort(f.ClonedFrom)
	return f
}
