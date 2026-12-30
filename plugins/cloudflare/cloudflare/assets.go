package cloudflare

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	typeZone        = "Zone"
	typeRecord      = "DNS Record"
	typeTunnel      = "Tunnel"
	typeRoute       = "Tunnel Route"
	typeApplication = "Access Application"

	// Both edges run from what is needed to what needs it, so an asset's downstream is what a change to it touches.
	edgeContains  = "CONTAINS"
	edgeDependsOn = "DEPENDS_ON"
)

// notRead names the parts the token could not read, so that Marmot keeps what it knew of them and warns. In several accounts a refused part covers its type in all of them, since no asset stands for an account.
func (d *discovery) notRead(e *estate) {
	add := func(under, assetType, reason string) {
		d.result.NotRead = append(d.result.NotRead, pluginsdk.NotRead{Under: under, Type: assetType, Reason: reason})
	}
	for _, g := range e.gaps {
		under := ""
		for i := range e.zones {
			if g.zone != "" && e.zones[i].Name == g.zone {
				under = d.zoneMRN(&e.zones[i])
			}
		}
		says := g.String()
		add(under, holds[g.part], strings.ToUpper(says[:1])+says[1:]+". Edit the token in Cloudflare to add it, or add "+string(g.part)+" to the parts to leave out in the advanced settings.")
	}
	for _, t := range e.tunnels {
		if t.unset && !t.partial {
			add(d.tunnelMRN(t), "", "Cloudflare lists the tunnel "+t.Name+" and has no settings for it, so where it leads is unknown. If you never set it up, remove it in Cloudflare.")
		}
	}
}

// holds is the type of the assets in each part. The routes are inside their tunnels.
var holds = map[part]string{partDNS: typeRecord, partTunnels: typeTunnel, partAccess: typeApplication}

// discovery builds the assets of everything one token sees.
type discovery struct {
	config *Config
	atlas  *atlas
	result pluginsdk.DiscoveryResult
}

func discover(ctx context.Context, c *client, config *Config) (*pluginsdk.DiscoveryResult, error) {
	e, err := gather(ctx, c, config)
	if err != nil {
		return nil, err
	}
	if warning := e.changeWarning(); warning != "" {
		log.Warn().Msg(warning)
	}
	d := &discovery{config: config, atlas: newAtlas(e)}
	if err := d.build(); err != nil {
		return nil, err
	}
	d.notRead(e)
	return &d.result, nil
}

func (d *discovery) zoneMRN(z *zone) string { return d.config.AssetMRN(typeZone, provider, z.Name) }

func (d *discovery) recordMRN(s *rrset) string {
	return d.config.AssetMRN(typeRecord, provider, s.zone.Name, s.host, s.kind)
}

func (d *discovery) tunnelMRN(t *tunnel) string {
	return d.config.AssetMRN(typeTunnel, provider, t.ID)
}

func (d *discovery) routeMRN(t *tunnel, host string) string {
	return d.config.AssetMRN(typeRoute, provider, t.ID, host)
}

func (d *discovery) appMRN(a *application) string {
	return d.config.AssetMRN(typeApplication, provider, a.ID)
}

func (d *discovery) build() error {
	a := d.atlas
	for i := range a.zones {
		z := &a.zones[i]
		if i > 0 && normalHost(a.zones[i-1].Name) == normalHost(z.Name) {
			return fmt.Errorf("the token sees the domain %s in two accounts, which would share their assets. Limit the token to one of them", z.Name)
		}
		d.add(typeZone, z.Name, d.zoneMRN(z), ZoneFields{Status: z.Status, Kind: z.Type, Plan: z.Plan.Name, Paused: z.Paused})
	}
	for _, t := range a.tunnels {
		if !t.partial {
			d.addTunnel(t)
		}
	}
	for _, app := range a.apps {
		if covers := app.covers(); len(covers) > 0 {
			d.addApplication(app, covers)
		}
	}
	for _, s := range a.sets {
		d.addRecord(s)
	}
	for _, t := range a.tunnels {
		if !t.partial {
			d.addRoutes(t)
		}
	}
	return nil
}

// add sends one asset, tagged as the config says.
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
		panic(fmt.Sprintf("cloudflare: encoding %T: %v", fields, err))
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		panic(fmt.Sprintf("cloudflare: decoding %T: %v", fields, err))
	}
	return out
}

func (d *discovery) link(source, target, edge string) {
	e := pluginsdk.LineageEdge{Source: source, Target: target, Type: edge}
	if !slices.ContainsFunc(d.result.Lineage, func(o pluginsdk.LineageEdge) bool { return o.Source == source && o.Target == target }) {
		d.result.Lineage = append(d.result.Lineage, e)
	}
}

func (d *discovery) addRecord(s *rrset) {
	mrn := d.recordMRN(s)
	fields := RecordFields{HostName: s.host, Kind: s.kind, Content: s.content, Proxied: s.proxied, Tags: s.tags}
	// Cloudflare says 1 when it decides.
	if s.ttl > 1 {
		fields.TTL = int(s.ttl)
	}
	d.link(d.zoneMRN(s.zone), mrn, edgeContains)
	if s.kind == "CNAME" {
		for _, next := range d.atlas.recordsFor(normalHost(s.content[0])) {
			if next != s {
				d.link(d.recordMRN(next), mrn, edgeDependsOn)
			}
		}
	}
	if s.leads() {
		r := d.atlas.reachOf(s, s.host)
		fields.Who, fields.Why = r.who, r.why
		if r.app != nil {
			d.link(d.appMRN(r.app), mrn, edgeDependsOn)
		}
		for _, rule := range r.rules {
			d.link(d.routeMRN(r.tunnel, routeHost(rule)), mrn, edgeDependsOn)
		}
		if r.tunnel != nil && len(r.rules) == 0 {
			d.link(d.tunnelMRN(r.tunnel), mrn, edgeDependsOn)
		}
	}
	d.add(typeRecord, s.host+" ("+s.kind+")", mrn, fields)
}

func (d *discovery) addTunnel(t *tunnel) {
	mrn := d.tunnelMRN(t)
	fields := TunnelFields{ID: t.ID, Status: t.Status, Configured: "in Cloudflare"}
	if !t.known() {
		fields.Configured = "on the machine it runs on, so Marmot can't see where it leads"
	}
	if t.unset {
		fields.Configured = "unknown, because Cloudflare has no settings for it"
	}
	conns := 0
	for _, c := range t.connectors {
		conns += len(c.Conns)
		if c.Version != "" && !slices.Contains(fields.Versions, c.Version) {
			fields.Versions = append(fields.Versions, c.Version)
		}
	}
	slices.Sort(fields.Versions)
	d.add(typeTunnel, t.Name, mrn, fields)
	d.result.Statistics = append(d.result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: "connections", Value: float64(conns)})
}

// routeHost names a route. The last rule of a tunnel has no name and takes what is left.
func routeHost(r *rule) string {
	if r.any() {
		return "*"
	}
	return normalHost(r.Hostname)
}

// addRoutes sends one asset for each name a tunnel publishes, whatever number of paths it has.
func (d *discovery) addRoutes(t *tunnel) {
	byHost := map[string][]*rule{}
	var hosts []string
	for i := range t.rules {
		r := &t.rules[i]
		host := routeHost(r)
		if len(byHost[host]) == 0 {
			hosts = append(hosts, host)
		}
		byHost[host] = append(byHost[host], r)
	}
	slices.Sort(hosts)
	for _, host := range hosts {
		rules := byHost[host]
		fields := RouteFields{HostName: host, Tunnel: t.Name}
		serves := false
		for _, r := range rules {
			serves = serves || r.serves()
			fields.LeadsTo = append(fields.LeadsTo, r.leadsTo())
			if _, target := r.place(); target != "" && !slices.Contains(fields.Targets, target) {
				fields.Targets = append(fields.Targets, target)
			}
		}
		// The rule that turns away every other name is there in each tunnel and publishes nothing.
		if host == "*" && !serves {
			d.dropLinks(d.routeMRN(t, host), d.tunnelMRN(t))
			continue
		}
		mrn := d.routeMRN(t, host)
		r := d.atlas.reachOfRoute(t, host)
		fields.Who, fields.Why = r.who, r.why
		name := host
		if host == "*" {
			name = "every other name"
		}
		d.add(typeRoute, name, mrn, fields)
		// A tunnel holds its routes, so one that can't be read keeps them.
		d.link(d.tunnelMRN(t), mrn, edgeContains)
		// Where a record is known, the application is linked to that instead.
		if r.app != nil && !slices.ContainsFunc(d.result.Lineage, func(e pluginsdk.LineageEdge) bool { return e.Source == mrn }) {
			d.link(d.appMRN(r.app), mrn, edgeDependsOn)
		}
	}
}

// dropLinks points the links of a route that isn't sent at its tunnel.
func (d *discovery) dropLinks(from, to string) {
	for i := range d.result.Lineage {
		if e := &d.result.Lineage[i]; e.Source == from {
			e.Source = to
		}
	}
}

func (d *discovery) addApplication(a *application, covers []cover) {
	fields := ApplicationFields{Kind: a.Type}
	for _, c := range covers {
		fields.Covers = append(fields.Covers, c.String())
		for _, p := range c.public {
			if !slices.Contains(fields.Public, p) {
				fields.Public = append(fields.Public, p)
			}
		}
	}
	slices.Sort(fields.Covers)
	slices.Sort(fields.Public)
	fields.Policies = a.policies()
	fields.Who, _ = a.who()
	for _, c := range covers {
		if who, _ := c.who(); worse(who, fields.Who) {
			fields.Who = who
		}
	}
	if len(fields.Public) > 0 && worse(whoPartly, fields.Who) {
		fields.Who = whoPartly
	}
	d.add(typeApplication, a.Name, d.appMRN(a), fields)
}

//nolint:gosec // G101: words about credentials, not one
var decisions = map[string]string{"allow": "lets in after signing in", "deny": "turns away", "bypass": "lets past without signing in", "non_identity": "lets in with a service credential"}

// kinds are the conditions a person may not know by their name in the API.
var kinds = map[string]string{
	"everyone": "everyone", "geo": "country", "ip": "IP range", "email": "email address", "email_domain": "email ending", "email_list": "email list", "ip_list": "IP list",
	"group": "rule group", "login_method": "sign-in method", "auth_method": "authentication method", "service_token": "service token", "any_valid_service_token": "any service token",
	"certificate": "client certificate", "common_name": "client certificate", "device_posture": "device check", "github-organization": "GitHub organisation", "gsuite": "Google group", "azureAD": "Entra ID group",
}

func words(conditions []condition) string {
	var out []string
	for _, c := range conditions {
		word := kinds[c.kind]
		if word == "" {
			word = c.kind
		}
		if !slices.Contains(out, word) {
			out = append(out, word)
		}
	}
	return strings.Join(out, ", ")
}

// policies says in words what each policy does and by what, without whom it names.
func (a *application) policies() []string {
	if a.Policies == nil {
		return nil
	}
	out := []string{}
	for _, p := range *a.Policies {
		does := decisions[p.Decision]
		if does == "" {
			does = p.Decision
		}
		text := p.Name + ": " + does + " by " + words(p.Include)
		if len(p.Require) > 0 {
			text += ", requires " + words(p.Require)
		}
		if len(p.Exclude) > 0 {
			text += ", except by " + words(p.Exclude)
		}
		out = append(out, text)
	}
	return out
}
