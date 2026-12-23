package tailscale

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	typeTailnet = "Tailnet"
	typeDevice  = "Device"
	typePolicy  = "Access Policy"

	// Both edges run from what is needed to what needs it, so an asset's downstream is what a change to it touches.
	edgeContains  = "CONTAINS"
	edgeDependsOn = "DEPENDS_ON"

	// maxListed bounds each list of the policy asset.
	maxListed = 200
)

type discovery struct {
	config *Config
	now    time.Time
	result pluginsdk.DiscoveryResult
	// ids holds the exact ID behind each device MRN given out.
	ids map[string]string
}

func discover(ctx context.Context, c *client, config *Config) (*pluginsdk.DiscoveryResult, error) {
	devices, err := c.devices(ctx)
	if err != nil {
		return nil, err
	}
	domain := domainOf(devices)
	name := firstOf(config.Name, domain)
	if name == "" {
		return nil, errors.New("the tailnet has no device of its own, so Marmot can't tell its name. Set the name in the catalog in the advanced settings")
	}
	fields, unread, err := c.policyFields(ctx)
	if err != nil {
		return nil, err
	}
	excess := c.excess()
	for _, warning := range []string{excess, fields.NotRead} {
		if warning != "" {
			log.Warn().Msg(warning)
		}
	}

	d := &discovery{config: config, now: time.Now(), ids: map[string]string{}}
	tailnetMRN := config.AssetMRN(typeTailnet, provider, name)
	d.add(typeTailnet, name, tailnetMRN, TailnetFields{DNSName: domain, Credential: excess})
	policyMRN := config.AssetMRN(typePolicy, provider, name)
	if unread != "" {
		d.result.NotRead = []pluginsdk.NotRead{{Under: policyMRN, Reason: unread}}
	} else {
		d.add(typePolicy, "Access policy of "+name, policyMRN, fields)
		d.link(tailnetMRN, policyMRN, edgeContains)
	}

	same := map[string]int{}
	for _, dev := range devices {
		if !dev.External {
			same[joinName(dev.Hostname)]++
		}
	}
	for _, dev := range devices {
		mrn := d.deviceMRN(dev.NodeID)
		d.add(typeDevice, dev.short(), mrn, dev.fields())
		d.link(tailnetMRN, mrn, edgeContains)
		d.measure(mrn, dev)
		// Two devices with one host name can't be told apart by it, so neither is linked.
		if host := joinName(dev.Hostname); same[host] == 1 && !dev.External && host != "" && host != "localhost" {
			d.linkMachine(mrn, host, dev.OS)
		}
	}
	return &d.result, nil
}

// policyFields reads the policy, or says why the credential has no right to it. Any other failure fails the run.
func (c *client) policyFields(ctx context.Context) (f PolicyFields, unread string, err error) {
	p, version, err := c.policy(ctx)
	if err != nil {
		if lacks := c.missing(err, scopePolicy, scopePosture); lacks != nil {
			return f, lacking("who may reach what", lacks) + ".", nil
		}
		return f, "", err
	}
	count, tests := len(p.ACLs)+len(p.Grants), len(p.Tests)
	f = PolicyFields{
		Version: version, Rules: capped(lines(p.network())), RulesNote: p.note(), SSHRules: capped(lines(p.ssh())), RuleCount: &count, TestCount: &tests,
		Hosts: capped(p.hosts()), Groups: capped(slices.Sorted(maps.Keys(p.Groups))), Tags: capped(slices.Sorted(maps.Keys(p.TagOwners))),
	}
	m, err := c.management(ctx)
	if err != nil {
		if !denied(err) {
			return PolicyFields{}, "", err
		}
		f.NotRead = noManagement
		return f, "", nil
	}
	f.Elsewhere, f.ManagedLink = &m.Elsewhere, m.Link
	return f, "", nil
}

const noManagement = "Tailscale doesn't let Marmot see whether the policy file is kept elsewhere, such as in a Git repository. Check that before you change it"

func denied(err error) bool {
	var refused *apiError
	return errors.As(err, &refused) && refused.status == http.StatusForbidden
}

func lacking(what string, scopes []string) string {
	return fmt.Sprintf("Marmot can't read %s, because its OAuth client lacks the scope %s. Make a client that has it and enter its ID and secret in the pipeline", what, strings.Join(scopes, " and "))
}

func capped(texts []string) []string { return cut(texts, maxListed) }

// cut keeps the first entries of a list and says how many it left out.
func cut(texts []string, most int) []string {
	if len(texts) <= most {
		return texts
	}
	return append(slices.Clone(texts[:most]), fmt.Sprintf("and %d more, %d in all", len(texts)-most, len(texts)))
}

// domainOf is the DNS name of the tailnet: what most of its own devices' names end with.
func domainOf(devices []*device) string {
	seen := map[string]int{}
	best := ""
	for _, d := range devices {
		_, domain, _ := strings.Cut(strings.ToLower(strings.TrimSuffix(d.Name, ".")), ".")
		if d.External || domain == "" {
			continue
		}
		seen[domain]++
		if n := seen[domain]; n > seen[best] || (n == seen[best] && domain < best) {
			best = domain
		}
	}
	return best
}

// deviceMRN names a device by its ID, which stays when the device is renamed. MRNs ignore case and IDs do not, so of two that differ only in case the second carries a digest.
func (d *discovery) deviceMRN(id string) string {
	mrn := d.config.AssetMRN(typeDevice, provider, id)
	if other, taken := d.ids[mrn]; taken && other != id {
		mrn = d.config.AssetMRN(typeDevice, provider, fmt.Sprintf("%s~%.4x", id, sha256.Sum256([]byte(id))))
	}
	d.ids[mrn] = id
	return mrn
}

func (d *discovery) add(assetType, name, mrn string, fields any) {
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
		panic(fmt.Sprintf("tailscale: encoding %T: %v", fields, err))
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		panic(fmt.Sprintf("tailscale: decoding %T: %v", fields, err))
	}
	return out
}

func (d *discovery) link(source, target, edge string) {
	d.result.Lineage = append(d.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edge})
}

// linkMachine sends the edges from what other plugins call the machine a device runs on. Only the edges are sent: Marmot draws one once a pipeline describes its other end and leaves it out otherwise. Phones and televisions run neither.
func (d *discovery) linkMachine(mrn, host, os string) {
	docker := pluginsdk.BaseConfig{Zone: d.config.zoneOf(d.config.DockerZone)}.AssetMRN("Host", "Docker", host)
	proxmox := pluginsdk.BaseConfig{Zone: d.config.zoneOf(d.config.ProxmoxZone)}.AssetMRN("Node", "Proxmox", host)
	switch strings.ToLower(os) {
	case "linux":
		d.link(docker, mrn, edgeDependsOn)
		d.link(proxmox, mrn, edgeDependsOn)
	case "macos", "windows":
		d.link(docker, mrn, edgeDependsOn)
	}
}

func (d *discovery) measure(mrn string, dev *device) {
	count := func(metric string, value float64) {
		d.result.Statistics = append(d.result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: metric, Value: value})
	}
	switch dev.state() {
	case stateOnline:
		count("online", 1)
		count("days_offline", 0)
		return
	case stateOffline:
		count("online", 0)
	}
	if !dev.LastSeen.IsZero() {
		count("days_offline", float64(daysBetween(dev.LastSeen.Time, d.now)))
	}
}

const (
	stateOnline  = "online"
	stateOffline = "offline"
	stateUnknown = "unknown"
)

func (d *device) state() string {
	switch {
	case d.Connected == nil:
		return stateUnknown
	case *d.Connected:
		return stateOnline
	}
	return stateOffline
}

// daysBetween counts whole days, and is negative when to is before from.
func daysBetween(from, to time.Time) int { return int(to.Sub(from) / (24 * time.Hour)) }

// short is the name people use for the device: the first part of its DNS name.
func (d *device) short() string {
	first, _, _ := strings.Cut(d.Name, ".")
	return firstOf(first, d.Hostname, d.NodeID)
}

// joinName is a host name in the form in which plugins compare them: lower case and without its domain.
func joinName(host string) string {
	short, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(host)), ".")
	return short
}

const neverExpires = "never"

func (d *device) keyExpires() string {
	if d.ExpiryDisabled {
		return neverExpires
	}
	return d.Expires.String()
}

func (d *device) fields() DeviceFields {
	routes, exit := splitRoutes(d.approved())
	f := DeviceFields{
		DNSName: strings.TrimSuffix(d.Name, "."), HostName: joinName(d.Hostname), Addresses: d.Addresses, OS: d.OS, Owner: d.owner(), Tags: sorted(d.Tags),
		KeyExpires: d.keyExpires(), ClientVersion: d.ClientVersion, UpdateAvailable: d.UpdateAvailable,
		SubnetRoutes: routes, ExitNode: exit, WaitingRoutes: d.waiting(), SSH: d.SSH, BlocksIncoming: d.BlocksIncoming,
		Authorized: d.Authorized, External: d.External, Ephemeral: d.Ephemeral, Added: d.Created.String(),
	}
	return f
}

// owner is empty for a device with tags: Tailscale still names who signed it in, but the device no longer belongs to them.
func (d *device) owner() string {
	if len(d.Tags) > 0 {
		return ""
	}
	return d.User
}

// approved are the routes that work, which are both offered by the device and approved.
func (d *device) approved() []string {
	return sorted(slices.DeleteFunc(slices.Clone(d.Enabled), func(r string) bool { return !slices.Contains(d.Advertised, r) }))
}

func (d *device) waiting() []string { return sorted(without(d.Advertised, d.Enabled)) }

func sorted(texts []string) []string {
	out := slices.Clone(texts)
	slices.Sort(out)
	return slices.Compact(out)
}

// splitRoutes takes out the two routes to everywhere, which make a device an exit node.
func splitRoutes(routes []string) (subnets []string, exit bool) {
	for _, r := range routes {
		if p, err := netip.ParsePrefix(r); err == nil && p.Bits() == 0 {
			exit = true
			continue
		}
		subnets = append(subnets, r)
	}
	return subnets, exit
}
