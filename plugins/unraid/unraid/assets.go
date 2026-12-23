package unraid

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	typeServer    = "Server"
	typeDisk      = "Disk"
	typeShare     = "Share"
	typeVM        = "Virtual Machine"
	typeContainer = "Container"

	// The names the Docker plugin gives a host and its containers, so that both plugins describe the same assets.
	dockerProvider = "Docker"
	dockerHost     = "Host"

	// Both edges run from what is needed to what needs it, so an asset's downstream is what a change to it touches.
	edgeContains  = "CONTAINS"
	edgeDependsOn = "DEPENDS_ON"
)

// holds is the type of the assets in each part.
var holds = map[part]string{partDisks: typeDisk, partShares: typeShare, partContainers: typeContainer, partVMs: typeVM}

// notRead names the parts Unraid gave no answer for, so that Marmot keeps what it knew of them and warns.
func (d *discovery) notRead() {
	for _, g := range d.server.gaps {
		// The state of the array is no asset. The shares are a gap too when they depend on it.
		if g.part == partState {
			continue
		}
		reason := g.String()
		d.result.NotRead = append(d.result.NotRead, pluginsdk.NotRead{Under: d.serverMRN(), Type: holds[g.part], Reason: strings.ToUpper(reason[:1]) + reason[1:] + ". " + g.advice()})
	}
}

// advice says what a person can do about a gap.
func (g gap) advice() string {
	leaveOut := "add " + string(g.part) + " to the parts to leave out in the advanced settings."
	switch {
	case g.array != "":
		return "Marmot reads them again once the array is started."
	case g.why == denied:
		return "Give the key that right in Unraid, or " + leaveOut
	case g.why == off:
		return "If you don't use it, " + leaveOut
	}
	return "If this stays so, " + leaveOut
}

// discovery builds the assets of one server.
type discovery struct {
	config *Config
	server *server
	result pluginsdk.DiscoveryResult
	// known holds the MRNs given out, with the exact name behind each.
	known map[string]string
}

func discover(ctx context.Context, c *client, config *Config) (*pluginsdk.DiscoveryResult, error) {
	s, err := gather(ctx, c, config, optionalParts...)
	if err != nil {
		return nil, err
	}
	d := &discovery{config: config, server: s, known: map[string]string{}}
	d.build()
	d.notRead()
	return &d.result, nil
}

func (d *discovery) serverMRN() string {
	return d.config.AssetMRN(typeServer, provider, d.server.name)
}

// mrn names an asset of this server. MRNs ignore case and Unraid may not, so of two things named Web and web the second carries a digest of its name, as in the Docker plugin.
func (d *discovery) mrn(assetType, of, name string) string {
	config := d.config.BaseConfig
	if of == dockerProvider {
		config.Zone = d.config.dockerZone()
	}
	mrn := config.AssetMRN(assetType, of, d.server.name, name)
	if other, taken := d.known[mrn]; taken && other != name {
		mrn = config.AssetMRN(assetType, of, d.server.name, fmt.Sprintf("%s~%.4x", name, sha256.Sum256([]byte(name))))
	}
	d.known[mrn] = name
	return mrn
}

func (d *discovery) build() {
	s, home := d.server, d.serverMRN()
	fields := ServerFields{HostName: s.name, Version: s.version, API: s.api}
	if s.array != nil {
		if words := s.arrayWords(); words != diskUnknown {
			fields.ArrayState = words
		}
	}
	d.add(typeServer, provider, s.name, home, fields)
	if s.array != nil {
		for _, k := range s.array.all {
			d.addDisk(k)
		}
	}
	shares := map[string]string{}
	for _, sh := range s.shares {
		mrn := d.mrn(typeShare, provider, sh.Name)
		shares[sh.Name] = mrn
		d.add(typeShare, provider, sh.Name, mrn, ShareFields{Path: "/mnt/user/" + sh.Name})
		d.link(home, mrn, edgeContains)
		d.count(mrn, "free_bytes", sh.Free.times(kilobyte))
	}
	for _, v := range s.vms {
		mrn := d.mrn(typeVM, provider, v.Name)
		d.add(typeVM, provider, v.Name, mrn, VMFields{State: vmWords(v.State)})
		d.link(home, mrn, edgeContains)
	}
	if s.left[partContainers] {
		return
	}
	// The Docker plugin describes the machine as a Docker host. The link alone is sent, so nothing appears without that plugin.
	docker := d.config.BaseConfig
	docker.Zone = d.config.dockerZone()
	d.link(home, docker.AssetMRN(dockerHost, dockerProvider, s.name), edgeContains)
	for _, c := range s.containers {
		mrn := d.mrn(typeContainer, dockerProvider, c.name)
		state, health := c.state()
		d.add(typeContainer, dockerProvider, c.name, mrn, ContainerFields{Host: s.name, Image: c.Image, State: state, Health: health, AutoStart: c.AutoStart, Update: c.Update})
		d.link(home, mrn, edgeContains)
		for _, name := range s.sharesOf(c) {
			d.link(shares[name], mrn, edgeDependsOn)
		}
	}
}

func (d *discovery) addDisk(k *disk) {
	mrn := d.mrn(typeDisk, provider, k.Name)
	fields := DiskFields{Role: k.role, Pool: k.pool(), Status: diskWords(k.Status), FileSystem: k.FileSystem, Size: int64(k.Size.times(diskBlock).n)}
	if k.Rotational != nil && k.role != roleBoot {
		fields.Kind = "SSD"
		if *k.Rotational {
			fields.Kind = "hard disk"
		}
	}
	d.add(typeDisk, provider, k.Name, mrn, fields)
	d.link(d.serverMRN(), mrn, edgeContains)
	d.count(mrn, "temperature_celsius", k.Temp)
	d.count(mrn, "errors", k.Errors)
	if k.FSSize.n > 0 {
		d.count(mrn, "used_bytes", k.FSUsed.times(kilobyte))
		d.count(mrn, "free_bytes", k.FSFree.times(kilobyte))
	}
}

// add sends one asset, tagged as the config says.
func (d *discovery) add(assetType, of, name, mrn string, fields any) {
	metadata := metadataOf(fields)
	d.result.Assets = append(d.result.Assets, pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{of},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(d.config.Tags, metadata),
	})
}

func metadataOf(fields any) map[string]any {
	data, err := json.Marshal(fields)
	if err != nil {
		panic(fmt.Sprintf("unraid: encoding %T: %v", fields, err))
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		panic(fmt.Sprintf("unraid: decoding %T: %v", fields, err))
	}
	return out
}

func (d *discovery) link(source, target, edge string) {
	d.result.Lineage = append(d.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edge})
}

func (d *discovery) count(mrn, metric string, value count) {
	if value.known {
		d.result.Statistics = append(d.result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: metric, Value: value.n})
	}
}

var (
	onShare = regexp.MustCompile(`^/mnt/([^/]+)/([^/]+)`)
	above   = regexp.MustCompile(`^/mnt/([^/]+)$`)
)

// sharesOf returns the shares a container has a folder of. A share is reached through all disks at once, through one disk or through a pool.
func (s *server) sharesOf(c *container) []string {
	var out []string
	for _, folder := range c.folders {
		m := onShare.FindStringSubmatch(folder)
		if m == nil || !s.holdsShares(m[1]) {
			continue
		}
		if slices.ContainsFunc(s.shares, func(sh share) bool { return sh.Name == m[2] }) && !slices.Contains(out, m[2]) {
			out = append(out, m[2])
		}
	}
	slices.Sort(out)
	return out
}

// aboveShares returns the folders of a container that lie above the shares, as file managers and backups have them. They reach every share or every one on a disk, which says nothing about the ones it uses, so they make no links.
func (s *server) aboveShares(c *container) []string {
	var out []string
	for _, folder := range c.folders {
		m := above.FindStringSubmatch(folder)
		if (folder == "/" || folder == "/mnt" || m != nil && s.holdsShares(m[1])) && !slices.Contains(out, folder) {
			out = append(out, folder)
		}
	}
	slices.Sort(out)
	return out
}

// holdsShares says whether shares lie in a folder of /mnt. When the disks weren't read, every folder counts that Unraid doesn't use for something else.
func (s *server) holdsShares(folder string) bool {
	switch {
	case folder == "user", folder == "user0", wholeDisk.MatchString(folder):
		return true
	case s.array == nil:
		return !slices.Contains([]string{"disks", "remotes", "rootshare", "addons"}, folder)
	}
	return slices.ContainsFunc(s.array.Pools, func(d *disk) bool { return d.pool() == folder })
}

// state reads what Docker says about a container, since Unraid's own state calls everything that isn't running or paused exited.
func (c *container) state() (state, health string) {
	first, _, _ := strings.Cut(c.Status, " ")
	switch first {
	case "Up":
		state = "running"
		if strings.Contains(c.Status, "(Paused)") {
			state = "paused"
		}
	case "Exited", "Created", "Restarting", "Dead":
		state = strings.ToLower(first)
	default:
		state = strings.ToLower(c.State)
	}
	for text, word := range map[string]string{"(healthy)": "healthy", "(unhealthy)": "unhealthy", "(health: starting)": "starting"} {
		if strings.Contains(c.Status, text) {
			health = word
		}
	}
	return state, health
}

// The words below are for people. A value of a later Unraid is shown as it comes.

func stateWords(state string) string {
	if words, ok := map[string]string{
		"STARTED": started, "STOPPED": "stopped", "NEW_ARRAY": "stopped, with a new set of disks", "RECON_DISK": "stopped, and a disk will be rebuilt when it starts",
		"DISABLE_DISK": "stopped, and it would start without a disk", "SWAP_DSBL": "stopped, to copy the parity disk to a larger one", "INVALID_EXPANSION": "stopped, because too many disks were changed at once",
		"PARITY_NOT_BIGGEST": "stopped, because the parity disk is smaller than a data disk", "TOO_MANY_MISSING_DISKS": "stopped, because too many disks are missing or wrong",
		"NEW_DISK_TOO_SMALL": "stopped, because a new disk is too small", "NO_DATA_DISKS": "stopped, because there is no data disk",
	}[state]; ok {
		return words
	}
	return plain(state)
}

const (
	diskOK      = "DISK_OK"
	diskUnknown = "unknown"
)

func diskWords(status string) string {
	if words, ok := map[string]string{
		diskOK: "in use", "DISK_NP": "not present", "DISK_NP_MISSING": "missing", "DISK_INVALID": "being rebuilt or not valid", "DISK_WRONG": "not the disk Unraid expects",
		"DISK_DSBL": "disabled", "DISK_NP_DSBL": "disabled and not present", "DISK_DSBL_NEW": "disabled, with a new disk in its place", "DISK_NEW": "new", "": diskUnknown,
	}[status]; ok {
		return words
	}
	return plain(status)
}

func vmWords(state string) string {
	if words, ok := map[string]string{"NOSTATE": diskUnknown, "IDLE": "running", "SHUTDOWN": "shutting down", "SHUTOFF": "shut off", "PMSUSPENDED": "suspended"}[state]; ok {
		return words
	}
	return plain(state)
}

func plain(text string) string { return strings.ToLower(strings.ReplaceAll(text, "_", " ")) }
