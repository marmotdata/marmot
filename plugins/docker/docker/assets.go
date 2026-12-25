package docker

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/go-hclog"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

const (
	typeHost      = "Host"
	typeProject   = "Compose Project"
	typeContainer = "Container"
	typeImage     = "Image"
	typeNetwork   = "Network"
	typeVolume    = "Volume"

	// Both edges run from what is needed to what needs it, so an asset's downstream is what a change to it touches.
	edgeContains  = "CONTAINS"
	edgeDependsOn = "DEPENDS_ON"

	noHealthCheck = "no health check"
)

// builtInNetworks exist on every host, so they are catalogued only when a container is on them.
var builtInNetworks = []string{"bridge", "host", "none"}

// discovery builds the assets of one host.
type discovery struct {
	config *Config
	host   string
	result pluginsdk.DiscoveryResult
	// known holds the MRNs of the assets sent, with the exact name behind each, so no edge points at an asset that is not there.
	known map[string]string
}

// mrn names an asset of this host. An empty name is the host itself. MRNs ignore case and Docker does not, so of two containers named Web and web the second carries a digest of its name.
func (d *discovery) mrn(assetType, name string) string {
	if name == "" {
		return d.config.AssetMRN(assetType, provider, d.host)
	}
	mrn := d.config.AssetMRN(assetType, provider, d.host, name)
	if other, taken := d.known[mrn]; taken && other != name {
		mrn = d.config.AssetMRN(assetType, provider, d.host, fmt.Sprintf("%s~%.4x", name, sha256.Sum256([]byte(name))))
	}
	return mrn
}

func discover(ctx context.Context, c *client, config *Config) (*pluginsdk.DiscoveryResult, error) {
	info, err := c.info(ctx)
	if err != nil {
		return nil, err
	}
	d := &discovery{config: config, host: config.HostName, known: map[string]string{}}
	if d.host == "" {
		d.host = info.Name
	}
	if d.host == "" {
		return nil, errNoHostName
	}

	items, err := c.containers(ctx)
	if err != nil {
		return nil, err
	}
	containers, err := c.inspectAll(ctx, services(items))
	if err != nil {
		return nil, err
	}
	// One that is gone by now was perhaps created again under its name, as an update does, so the host is asked once more.
	if len(containers) < len(services(items)) {
		if items, err = c.containers(ctx); err != nil {
			return nil, err
		}
		if containers, err = c.inspectAll(ctx, services(items)); err != nil {
			return nil, err
		}
	}
	images, err := c.images(ctx)
	if err != nil {
		return nil, err
	}
	networks, err := c.networks(ctx)
	if err != nil {
		return nil, err
	}
	volumes, complete, err := c.volumes(ctx)
	if err != nil {
		return nil, err
	}

	d.addHost(c, info)
	d.addProjects(containers)
	imageMRNs := d.addImages(images, containers)
	d.addNetworks(networks, containers)
	kept := withoutLeftovers(volumes, volumesInUse(items, containers))
	if n := len(volumes) - len(kept); n > 0 {
		logger.Warn(leftOut(n))
	}
	if !complete {
		d.result.NotRead = append(d.result.NotRead, pluginsdk.NotRead{Type: typeVolume, Reason: "Docker could not list the volumes of every volume driver. Docker's own log says which driver does not answer."})
	}
	d.addVolumes(kept)
	d.addContainers(containers, watchtowerRuns(items), imageMRNs)
	return &d.result, nil
}

// add sends one asset, tagged as the config says.
func (d *discovery) add(assetType, name, mrn string, fields any) {
	d.known[mrn] = name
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
		panic(fmt.Sprintf("docker: encoding %T: %v", fields, err))
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		panic(fmt.Sprintf("docker: decoding %T: %v", fields, err))
	}
	return out
}

func (d *discovery) link(source, target, edge string) {
	_, from := d.known[source]
	_, to := d.known[target]
	if from && to && source != target {
		d.result.Lineage = append(d.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edge})
	}
}

func (d *discovery) count(mrn, metric string, value float64) {
	d.result.Statistics = append(d.result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: metric, Value: value})
}

func (d *discovery) addHost(c *client, info *hostInfo) {
	mrn := d.mrn(typeHost, "")
	d.add(typeHost, d.host, mrn, HostFields{
		EngineVersion: c.version.Version, APIVersion: c.version.APIVersion,
		OS: info.OperatingSystem, Architecture: info.Architecture, StorageDriver: info.Driver,
		Rootless: slices.ContainsFunc(info.SecurityOptions, func(o string) bool {
			name, _, _ := strings.Cut(o, ",")
			return name == "name=rootless"
		}),
	})
	d.count(mrn, "containers_running", float64(info.ContainersRunning))
	d.count(mrn, "containers_paused", float64(info.ContainersPaused))
	d.count(mrn, "containers_stopped", float64(info.ContainersStopped))
	d.count(mrn, "images", float64(info.Images))
}

func (d *discovery) addProjects(containers []*containerInfo) {
	projects := map[string]*ProjectFields{}
	var names []string
	for _, c := range containers {
		labels := c.Config.Labels
		name := labels[labelProject]
		if name == "" {
			continue
		}
		p := projects[name]
		if p == nil {
			p = &ProjectFields{Host: d.host}
			projects[name] = p
			names = append(names, name)
		}
		if len(p.ConfigFiles) == 0 {
			p.WorkingDirectory, p.ConfigFiles = labels[labelWorkingDir], configFiles(labels)
		}
		if s := labels[labelService]; s != "" && !slices.Contains(p.Services, s) {
			p.Services = append(p.Services, s)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		slices.Sort(projects[name].Services)
		mrn := d.mrn(typeProject, name)
		d.add(typeProject, name, mrn, projects[name])
		d.link(d.mrn(typeHost, ""), mrn, edgeContains)
	}
}

// addImages catalogues the images containers use and returns their MRNs by image ID. Unused images are noise.
func (d *discovery) addImages(images []imageInfo, containers []*containerInfo) map[string]string {
	usedAs := map[string][]string{}
	for _, c := range containers {
		usedAs[c.Image] = append(usedAs[c.Image], withTag(c.Config.Image))
	}
	slices.SortFunc(images, func(a, b imageInfo) int { return strings.Compare(a.ID, b.ID) })
	mrns := map[string]string{}
	for _, img := range images {
		refs, used := usedAs[img.ID]
		if !used {
			continue
		}
		f := ImageFields{Host: d.host, ImageID: img.ID, Tags: tagged(img.RepoTags), Digests: tagged(img.RepoDigests), SourceRepository: cleanAddress(img.Labels[labelImageSource])}
		if img.Created > 0 {
			f.CreatedAt = time.Unix(img.Created, 0).UTC().Format(time.RFC3339)
		}
		f.Labels, f.LabelNames = splitLabels(img.Labels, d.config.LabelsToMetadata)
		name := imageName(img.ID, f.Tags, f.Digests, refs)
		mrn := d.mrn(typeImage, name)
		mrns[img.ID] = mrn
		d.add(typeImage, name, mrn, f)
		d.count(mrn, "asset.size_bytes", float64(img.Size))
		d.link(d.mrn(typeHost, ""), mrn, edgeContains)
	}
	return mrns
}

// imageName picks the name people know an image by: the tag a container asks for, else any tag, else a digest or the ID once a newer image took the tag. A tag or digest belongs to one image, so names never collide.
func imageName(id string, tags, digests, refs []string) string {
	for _, t := range tags {
		if slices.Contains(refs, t) {
			return t
		}
	}
	for _, names := range [][]string{tags, digests} {
		if len(names) > 0 {
			return names[0]
		}
	}
	return id
}

// tagged sorts references and leaves out the <none> that older daemons list for an image without one.
func tagged(refs []string) []string {
	var out []string
	for _, r := range refs {
		if !strings.Contains(r, "<none>") {
			out = append(out, r)
		}
	}
	slices.Sort(out)
	return out
}

func withTag(image string) string {
	if repository(image) == image {
		return image + ":latest"
	}
	return image
}

func (d *discovery) addNetworks(networks []networkInfo, containers []*containerInfo) {
	used := map[string]bool{}
	for _, c := range containers {
		for name := range c.NetworkSettings.Networks {
			used[name] = true
		}
	}
	slices.SortFunc(networks, func(a, b networkInfo) int { return strings.Compare(a.Name, b.Name) })
	for _, n := range networks {
		mrn := d.mrn(typeNetwork, n.Name)
		// Docker allows two networks of one name; the first stands for both.
		if d.known[mrn] == n.Name || (slices.Contains(builtInNetworks, n.Name) && !used[n.Name]) {
			continue
		}
		f := NetworkFields{Host: d.host, Driver: n.Driver, Scope: n.Scope, Internal: n.Internal}
		for _, c := range n.IPAM.Config {
			if c.Subnet != "" {
				f.Subnets = append(f.Subnets, c.Subnet)
			}
		}
		slices.Sort(f.Subnets)
		f.Labels, f.LabelNames = splitLabels(n.Labels, d.config.LabelsToMetadata)
		d.add(typeNetwork, n.Name, mrn, f)
		d.link(d.mrn(typeHost, ""), mrn, edgeContains)
	}
}

// logger writes to where Marmot reads its plugins' lines from, which shows only warnings. It is made here because os.Stderr is another one once the plugin serves.
var logger = hclog.New(&hclog.LoggerOptions{Output: os.Stderr, JSONFormat: true})

// anonymous is the name Docker makes up for a volume that got none.
var anonymous = regexp.MustCompile(`^[0-9a-f]{64}$`)

// nameless tells a volume that nobody named. Newer engines label them, and the form of the name tells the others.
func nameless(v volumeInfo) bool {
	_, labelled := v.Labels[labelAnonymous]
	return labelled || anonymous.MatchString(v.Name)
}

// volumesInUse holds the volumes of all containers, stopped ones and one-off runs too. The list is asked first because a container can go before it is inspected, and the containers as well because Podman may list no mounts.
func volumesInUse(items []containerItem, containers []*containerInfo) map[string]bool {
	used := map[string]bool{}
	for _, c := range items {
		for _, m := range c.Mounts {
			used[m.Name] = true
		}
	}
	for _, c := range containers {
		for _, m := range c.Mounts {
			used[m.Name] = true
		}
	}
	return used
}

// withoutLeftovers leaves out the volumes without a name that no container uses, which are what removed containers left behind.
func withoutLeftovers(volumes []volumeInfo, used map[string]bool) []volumeInfo {
	return slices.DeleteFunc(slices.Clone(volumes), func(v volumeInfo) bool { return nameless(v) && !used[v.Name] })
}

func leftOut(n int) string {
	if n == 1 {
		return "1 unused volume without a name was left out"
	}
	return message.NewPrinter(language.English).Sprintf("%d unused volumes without a name were left out", n)
}

func (d *discovery) addVolumes(volumes []volumeInfo) {
	slices.SortFunc(volumes, func(a, b volumeInfo) int { return strings.Compare(a.Name, b.Name) })
	for _, v := range volumes {
		f := VolumeFields{Host: d.host, Driver: v.Driver, MountPoint: v.Mountpoint}
		f.Labels, f.LabelNames = splitLabels(v.Labels, d.config.LabelsToMetadata)
		mrn := d.mrn(typeVolume, v.Name)
		d.add(typeVolume, v.Name, mrn, f)
		d.link(d.mrn(typeHost, ""), mrn, edgeContains)
	}
}

func (d *discovery) addContainers(containers []*containerInfo, watchtower bool, imageMRNs map[string]string) {
	names := map[string]string{}
	for _, c := range containers {
		names[c.ID], names[c.Name] = c.Name, c.Name
		d.known[d.mrn(typeContainer, c.Name)] = c.Name
	}
	for _, c := range containers {
		labels := c.Config.Labels
		f := ContainerFields{
			Host: d.host, Image: c.Config.Image, ImageID: c.Image,
			State: c.State.Status, Health: c.health(), RestartPolicy: c.restartPolicy(),
			Ports: c.ports(), Mounts: c.mounts(), Networks: c.networks(), Addresses: c.addresses(), NetworkOf: names[c.networkOf()],
			Privileged:     c.HostConfig.Privileged,
			ComposeProject: labels[labelProject], ComposeService: labels[labelService],
			EnvironmentNames: envNames(c.Config.Env),
			ManagedBy:        managedBy(labels, watchtower),
		}
		f.Labels, f.LabelNames = splitLabels(labels, d.config.LabelsToMetadata)
		mrn := d.mrn(typeContainer, c.Name)
		d.add(typeContainer, c.Name, mrn, f)
		d.count(mrn, "restart_count", float64(c.RestartCount))

		parent := d.mrn(typeHost, "")
		if f.ComposeProject != "" {
			parent = d.mrn(typeProject, f.ComposeProject)
		}
		d.link(parent, mrn, edgeContains)
		d.link(imageMRNs[c.Image], mrn, edgeDependsOn)
		for _, n := range f.Networks {
			d.link(d.mrn(typeNetwork, n), mrn, edgeDependsOn)
		}
		var needed []string
		for _, m := range c.Mounts {
			if m.Type == "volume" {
				needed = append(needed, d.mrn(typeVolume, m.Name))
			}
		}
		for _, o := range needs(c, containers) {
			needed = append(needed, d.mrn(typeContainer, o.Name))
		}
		slices.Sort(needed)
		for _, n := range slices.Compact(needed) {
			d.link(n, mrn, edgeDependsOn)
		}
	}
}

// dependsOn returns the services a compose container needs. The label holds service:condition:restart entries with commas between them.
func dependsOn(labels map[string]string) []string {
	var out []string
	for e := range strings.SplitSeq(labels[labelDependsOn], ",") {
		if service, _, _ := strings.Cut(strings.TrimSpace(e), ":"); service != "" {
			out = append(out, service)
		}
	}
	return out
}

func (c *containerInfo) health() string {
	if h := c.State.Health; h != nil && h.Status != "" && h.Status != "none" {
		return h.Status
	}
	return noHealthCheck
}

func (c *containerInfo) restartPolicy() string {
	p := c.HostConfig.RestartPolicy
	switch {
	case p.Name == "":
		return "no"
	case p.MaximumRetryCount > 0:
		return fmt.Sprintf("%s:%d", p.Name, p.MaximumRetryCount)
	}
	return p.Name
}

// networkOf returns the ID or name of the container whose network this one uses, if any.
func (c *containerInfo) networkOf() string { return borrowedFrom(c.HostConfig.NetworkMode) }

// processesOf returns the ID or name of the container whose processes this one sees, if any.
func (c *containerInfo) processesOf() string { return borrowedFrom(c.HostConfig.PidMode) }

func borrowedFrom(mode string) string {
	if other, ok := strings.CutPrefix(mode, "container:"); ok {
		return other
	}
	return ""
}

func (c *containerInfo) networks() []string {
	var out []string
	for name := range c.NetworkSettings.Networks {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func (c *containerInfo) addresses() []string {
	var out []string
	for _, n := range c.NetworkSettings.Networks {
		if n.IPAddress != "" {
			out = append(out, n.IPAddress)
		}
	}
	slices.Sort(out)
	return out
}

// ports lists the published ports. A stopped container has none open, so its configured ones are shown, which are the same unless Docker picks the port.
func (c *containerInfo) ports() []string {
	bindings := c.NetworkSettings.Ports
	if (c.State.Status != "running" && c.State.Status != "paused") || len(bindings) == 0 {
		bindings = c.HostConfig.PortBindings
	}
	var out []string
	for port, hosts := range bindings {
		for _, b := range hosts {
			published := b.HostPort + ":" + port
			if b.HostPort == "" || b.HostPort == "0" {
				published = "random:" + port
			}
			if ip := net.ParseIP(b.HostIP); ip != nil && !ip.IsUnspecified() {
				published = net.JoinHostPort(b.HostIP, published)
			}
			out = append(out, published)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (c *containerInfo) mounts() []string {
	var out []string
	for _, m := range c.Mounts {
		source := m.Source
		if m.Type == "volume" {
			source = m.Name
		}
		if source == "" {
			source = m.Type
		}
		mount := source + ":" + m.Destination
		if !m.RW {
			mount += ":ro"
		}
		out = append(out, mount)
	}
	slices.Sort(out)
	return out
}
