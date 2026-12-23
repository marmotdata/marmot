package cloudflare

import (
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

// The answers to who can reach a name from the internet, worst first. None of them is nobody: a load balancer takes the place of the DNS record of its name, a Worker answers before a tunnel does, and Marmot reads neither. When in doubt the answer is the more open one or unknown, never the safer one.
const (
	whoAnyone   = "anyone"
	whoPartly   = "anyone, for part of it"
	whoUnknown  = "unknown"
	whoSignedIn = "anyone who signs in"
	whoAccess   = "only who Access lets in"
	whoNetwork  = "only your own network"
)

var worstFirst = []string{whoAnyone, whoPartly, whoUnknown, whoSignedIn, whoAccess, whoNetwork}

func worse(a, b string) bool { return slices.Index(worstFirst, a) < slices.Index(worstFirst, b) }

// reach is where a name leads, and who gets there.
type reach struct {
	who, why string
	// app is the Access application in front of the name, and tunnel what it leads through.
	app    *application
	tunnel *tunnel
	rules  []*rule
	// addresses and other are where a name without a tunnel ends: at addresses, or at a name outside of what was read.
	addresses []string
	other     string
	// proxied is whether visitors go through Cloudflare to get there.
	proxied bool
	// zone is the domain whose record leads there.
	zone *zone
	// toTunnel is whether the records end at a tunnel, seen or not.
	toTunnel bool
	// apps are all Access applications with a say.
	apps []*application
	// doubt is why the records on the way may not be what the internet sees.
	doubt string
}

// rrset is all records of one name and type, which is what DNS answers with.
type rrset struct {
	zone    *zone
	host    string
	kind    string
	content []string
	proxied bool
	private bool
	ttl     float64
	tags    []string
}

// leads says whether a visitor can follow the record to a service.
func (r *rrset) leads() bool { return r.kind == "A" || r.kind == "AAAA" || r.kind == "CNAME" }

// atlas finds records by name.
type atlas struct {
	*estate
	sets   []*rrset
	byHost map[string][]*rrset
	byID   map[string]*tunnel
}

// kept are the types of record that say where something is. TXT, CAA and the like lead nowhere, and hold verification codes that change with every certificate.
var kept = []string{"A", "AAAA", "CNAME", "HTTPS", "MX", "NS", "SRV", "SVCB"}

var toASCII = idna.New(idna.MapForLookup(), idna.StrictDomainName(false), idna.Transitional(false))

// normalHost gives a name the form DNS uses, so that bücher.example.com and its xn-- form are one name.
func normalHost(host string) string {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if ascii, err := toASCII.ToASCII(host); err == nil && strings.ContainsFunc(host, func(r rune) bool { return r > 127 }) {
		return ascii
	}
	return host
}

func newAtlas(e *estate) *atlas {
	a := &atlas{estate: e, byHost: map[string][]*rrset{}, byID: map[string]*tunnel{}}
	for i := range e.zones {
		z := &e.zones[i]
		found := map[string]*rrset{}
		for _, r := range e.records[z.ID] {
			if !slices.Contains(kept, r.Type) {
				continue
			}
			host := normalHost(r.Name)
			set := found[r.Type+" "+host]
			if set == nil {
				set = &rrset{zone: z, host: host, kind: r.Type, ttl: r.TTL}
				found[r.Type+" "+host] = set
				a.sets = append(a.sets, set)
				a.byHost[host] = append(a.byHost[host], set)
			}
			set.content = append(set.content, r.Content)
			set.proxied = set.proxied || r.Proxied
			set.private = set.private || r.PrivateRouting
			for _, tag := range r.Tags {
				if !slices.Contains(set.tags, tag) {
					set.tags = append(set.tags, tag)
				}
			}
		}
	}
	for _, s := range a.sets {
		// One proxied address makes Cloudflare proxy all addresses of the name.
		if s.kind == "A" || s.kind == "AAAA" {
			for _, o := range a.byHost[s.host] {
				s.proxied = s.proxied || o.proxied && o.zone == s.zone && (o.kind == "A" || o.kind == "AAAA")
			}
		}
		slices.Sort(s.content)
		slices.Sort(s.tags)
	}
	slices.SortFunc(a.sets, func(x, y *rrset) int {
		return strings.Compare(x.host+" "+x.kind+" "+x.zone.ID, y.host+" "+y.kind+" "+y.zone.ID)
	})
	for _, t := range e.tunnels {
		a.byID[t.ID] = t
	}
	return a
}

// zoneOf returns the zone a name is in, or nil when the token doesn't see it.
func (a *atlas) zoneOf(host string) *zone {
	var best *zone
	for i := range a.zones {
		z := &a.zones[i]
		if name := normalHost(z.Name); (host == name || strings.HasSuffix(host, "."+name)) && (best == nil || len(name) > len(normalHost(best.Name))) {
			best = z
		}
	}
	return best
}

// recordsFor returns the records that answer for a name: its own, or those of the closest wildcard above it.
func (a *atlas) recordsFor(host string) []*rrset {
	if own := a.byHost[host]; len(own) > 0 {
		return leading(own)
	}
	for rest := host; ; {
		_, parent, ok := strings.Cut(rest, ".")
		if !ok {
			return nil
		}
		if wild := leading(a.byHost["*."+parent]); len(wild) > 0 {
			return wild
		}
		rest = parent
	}
}

func leading(sets []*rrset) []*rrset {
	return slices.DeleteFunc(slices.Clone(sets), func(s *rrset) bool { return !s.leads() })
}

// tunnelTarget takes a tunnel's id out of the name Cloudflare gives it. The second ending is that of Cloudflare for Government.
func tunnelTarget(name string) (string, bool) {
	for _, suffix := range []string{".cfargotunnel.com", ".fed-cfargotunnel.com"} {
		if id, ok := strings.CutSuffix(name, suffix); ok {
			return id, true
		}
	}
	return "", false
}

const maxHops = 8

const (
	unread      = ". A load balancer or a Worker, which Marmot doesn't read, could still serve it"
	balancer    = ". A load balancer, which Marmot doesn't read, could still serve it"
	gone        = "It leads to a tunnel that Marmot doesn't find"
	whyGone     = gone + unread
	whyNoRecord = "It has no DNS record that leads to a service" + balancer
)

// reachOf follows a record and says who gets to what it ends at. host is the name a visitor asks for, which differs from the record's when that is a wildcard.
func (a *atlas) reachOf(set *rrset, host string) reach {
	out := reach{zone: set.zone, doubt: a.doubt(set.zone, set.host)}
	proxied := set.proxied && !set.zone.Paused
	private := set.private
	ends := []*rrset{set}
	for range maxHops {
		if len(ends) == 0 || ends[0].kind != "CNAME" {
			break
		}
		target := normalHost(ends[0].content[0])
		if id, ok := tunnelTarget(target); ok {
			out.tunnel, out.toTunnel = a.byID[id], true
			if out.tunnel == nil && a.has(partTunnels) {
				out.who, out.why = whoUnknown, whyGone
				return a.placed(set, out)
			}
			a.throughTunnel(&out, host)
			return a.placed(set, out)
		}
		next := a.recordsFor(target)
		if z := a.zoneOf(target); z != nil && len(next) == 0 && a.canRead(partDNS, z.Name) {
			none := a.unrecorded(z, target)
			out.who, out.why = none.who, "It leads to "+target+". About that name: "+none.why
			if none.why == whyNoRecord {
				out.why = "It leads to " + target + ", and that name has no DNS record that leads to a service" + balancer
			}
			return a.placed(set, out)
		}
		if z := a.zoneOf(target); z != nil && out.doubt == "" {
			out.doubt = a.doubt(z, target)
		}
		if len(next) == 0 {
			out.other = target
			break
		}
		ends = next
		for _, end := range ends {
			// A proxied name anywhere in the chain makes Cloudflare proxy the request.
			proxied = proxied || end.proxied && !end.zone.Paused && end.zone.Status == "active" && !set.zone.Paused
			private = private || end.private
		}
	}
	if out.other == "" && ends[0].kind == "CNAME" {
		out.other = normalHost(ends[0].content[0])
	}
	out.proxied = proxied
	inside := out.other == "" && (!private || !proxied)
	for _, end := range ends {
		if out.other == "" {
			out.addresses = append(out.addresses, end.content...)
			inside = inside && !slices.ContainsFunc(end.content, func(s string) bool { return !privateAddress(s) })
		}
	}
	switch {
	case inside && proxied:
		out.who, out.why = whoUnknown, "The address is a private one, which Cloudflare can't reach. A load balancer or a Worker, which Marmot doesn't read, could still answer for the name"
	case inside:
		out.who, out.why = whoNetwork, "The address is a private one, which the internet can't reach. Only a load balancer for this name or one it leads to, which Marmot doesn't read, could change that"
	case !proxied && set.zone.Paused:
		out.who, out.why = whoAnyone, "Cloudflare is paused for this domain, so visitors go straight to the address"
	case !proxied:
		out.who, out.why = whoAnyone, "The record isn't proxied, so visitors go straight to where it points and Access can't stop them"
	default:
		a.throughAccess(&out, host)
	}
	return a.placed(set, out)
}

// placed corrects an answer for a domain that Cloudflare doesn't answer for on the internet.
func (a *atlas) placed(set *rrset, r reach) reach {
	switch {
	case set.zone.Type == "internal":
		r.who, r.why = whoNetwork, "The domain is an internal one, which the internet doesn't see"
	case set.zone.Paused && r.tunnel != nil:
		r.who, r.why = whoUnknown, "Cloudflare is paused for this domain, which turns off its tunnels and Access"
	case set.zone.Status != "active":
		r.who, r.why = whoUnknown, "The domain isn't active in Cloudflare, so its records may not be in use"
	case r.doubt != "" && worse(whoUnknown, r.who):
		r.who, r.why = whoUnknown, r.doubt
	}
	return r
}

// doubt says why the internet may not see a domain's record for a name as Cloudflare has it.
func (a *atlas) doubt(z *zone, host string) string {
	if z.Status != "active" {
		return "The domain " + z.Name + " isn't active in Cloudflare, so its records may not be in use"
	}
	if name, ok := a.delegated(z, host); ok {
		return "The NS record on " + name + " hands it to another DNS provider"
	}
	return ""
}

func privateAddress(text string) bool {
	ip, err := netip.ParseAddr(text)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || sharedRange.Contains(ip)
}

// sharedRange is what providers and Tailscale use for addresses that aren't on the internet.
var sharedRange = netip.MustParsePrefix("100.64.0.0/10")

func (a *atlas) throughTunnel(out *reach, host string) {
	t := out.tunnel
	if t == nil || !t.known() {
		a.throughAccess(out, host)
		return
	}
	out.rules = t.rulesFor(host)
	if a.throughSingles(out, host) {
		return
	}
	serving := slices.DeleteFunc(slices.Clone(out.rules), func(r *rule) bool { return !r.serves() })
	if len(serving) == 0 {
		out.who, out.why = whoUnknown, "The tunnel has no service for this name"+unread
		return
	}
	a.throughAccess(out, host)
	// The connector itself can insist on a visitor whom Access let in, which closes the ways around the application.
	if !a.has(partAccess) || slices.ContainsFunc(serving, func(r *rule) bool { return r.Origin.Access == nil || !r.Origin.Access.Required }) {
		return
	}
	const why = "The tunnel's connector turns away everyone whom Access didn't let in"
	most := whoAccess
	for _, app := range out.apps {
		if who, _ := app.who(); worse(who, most) {
			most = who
		}
	}
	if worse(out.who, most) && !worse(most, whoSignedIn) {
		out.who, out.why = most, why
	}
}

// throughSingles answers for a wildcard when the tunnel serves only single names below it, since every other name ends at nothing.
func (a *atlas) throughSingles(out *reach, host string) bool {
	below := strings.HasPrefix(host, "*.")
	for _, r := range out.rules {
		if below = below && (!r.serves() || !strings.HasPrefix(routeHost(r), "*")); !below {
			return false
		}
	}
	found := false
	for _, r := range out.rules {
		if !r.serves() {
			continue
		}
		one := reach{tunnel: out.tunnel, zone: out.zone}
		if a.throughTunnel(&one, routeHost(r)); !found || worse(one.who, out.who) {
			found, out.who, out.why, out.app, out.apps = true, one.who, one.why, one.app, one.apps
		}
	}
	return found
}

func (r *rule) serves() bool { return !strings.HasPrefix(r.Service, "http_status:") }

// any says whether the rule is for every name, as the last one of a tunnel is.
func (r *rule) any() bool { return r.Hostname == "" || r.Hostname == "*" }

func (r *rule) matches(host string) bool {
	pattern := normalHost(r.Hostname)
	if r.any() || pattern == host {
		return true
	}
	// A connector takes a wildcard for any number of levels.
	return strings.HasPrefix(pattern, "*.") && strings.HasSuffix(host, pattern[1:])
}

// rulesFor returns the rules a request for the name can end at: in their order, up to the first that takes every path. A wildcard stands for all names below it, so it also reaches the rules for single ones of them.
func (t *tunnel) rulesFor(host string) []*rule {
	var out []*rule
	for i := range t.rules {
		r := &t.rules[i]
		below := strings.HasPrefix(host, "*.") && strings.HasSuffix(normalHost(r.Hostname), host[1:])
		if below && normalHost(r.Hostname) != host {
			out = append(out, r)
			continue
		}
		if r.matches(host) {
			out = append(out, r)
			if r.Path == "" {
				break
			}
		}
	}
	return out
}

// guards are the types of Access application that stand in front of a name, and others the types that are known not to.
var (
	guards = []string{"self_hosted", "end_user", "ssh", "vnc", "rdp", "mcp", "mcp_portal"}
	others = []string{"saas", "app_launcher", "warp", "biso", "bookmark", "dash_sso", "infrastructure", "proxy_endpoint"}
)

// cover is one address an Access application stands in front of.
type cover struct {
	app        *application
	host, path string
	// public are paths of it that need no sign-in.
	public []string
}

// covers lists what an application stands in front of. The older fields count only when the newer one is empty, as Cloudflare says.
func (a *application) covers() []cover {
	if !slices.Contains(guards, a.Type) && slices.Contains(others, a.Type) {
		return nil
	}
	var out []cover
	add := func(uri string, public []string) {
		if _, rest, ok := strings.Cut(uri, "://"); ok {
			uri = rest
		}
		host, path, _ := strings.Cut(uri, "/")
		if path = strings.Trim(path, "/"); path == "*" {
			path = ""
		}
		// Only the name counts. What stands before an @ could be a password.
		host = host[strings.LastIndex(host, "@")+1:]
		host, _, _ = strings.Cut(host, ":")
		c := cover{app: a, host: normalHost(host), path: path, public: public}
		if c.host != "" && !slices.ContainsFunc(out, func(o cover) bool { return o.host == c.host && o.path == c.path }) {
			out = append(out, c)
		}
	}
	for _, d := range a.Dests {
		if d.Type != "public" && d.Type != "" {
			continue
		}
		var public []string
		for _, o := range d.Overrides {
			if o.Behavior == "public" {
				public = append(public, o.Path)
			}
		}
		add(d.URI, public)
	}
	if len(a.Dests) == 0 {
		for _, uri := range a.OldDomains {
			add(uri, nil)
		}
		add(a.Domain, nil)
	}
	return out
}

func (c cover) String() string {
	if c.path == "" {
		return c.host
	}
	return c.host + "/" + c.path
}

// labels splits a name as people read it, because a pattern such as bü* has no meaning in the form DNS uses.
func labels(host string) []string {
	if name, err := toASCII.ToUnicode(host); err == nil {
		host = name
	}
	return strings.Split(host, ".")
}

// covers compares label by label, since a * in an application's address stands for a part of one level only.
func (c cover) covers(host string) bool {
	want, have := labels(c.host), labels(host)
	if len(want) != len(have) {
		return false
	}
	for i, label := range want {
		before, after, wild := strings.Cut(label, "*")
		switch {
		case !wild && label != have[i],
			wild && (len(have[i]) < len(before)+len(after) || !strings.HasPrefix(have[i], before) || !strings.HasSuffix(have[i], after)):
			return false
		}
	}
	return true
}

// closest picks the application that counts for a name several cover: one whose pattern has no narrower one inside it. Of those the most open one counts, since Cloudflare doesn't say which goes first.
func closest(all []cover) *cover {
	var best *cover
	for i, c := range all {
		if slices.ContainsFunc(all, func(d cover) bool { return c.covers(d.host) && !d.covers(c.host) }) {
			continue
		}
		if best == nil {
			best = &all[i]
			continue
		}
		who, _ := c.who()
		if than, _ := best.who(); worse(who, than) {
			best = &all[i]
		}
	}
	return best
}

// who is that of the application, unless the whole of the address is public.
func (c cover) who() (who, why string) {
	if slices.ContainsFunc(c.public, func(p string) bool { return strings.Trim(p, "/*") == "" && p != "/" }) {
		return whoAnyone, "The Access application " + c.app.Name + " makes every path of this name public"
	}
	return c.app.who()
}

// throughAccess says who gets past Access to a proxied name. The most open answer of all applications on it counts, those on a path of it included.
func (a *atlas) throughAccess(out *reach, host string) {
	if !a.has(partAccess) {
		out.who, out.why = whoUnknown, "Marmot can't see your Access applications"
		return
	}
	z := out.zone
	if z == nil {
		z = a.zoneOf(strings.TrimPrefix(host, "*."))
	}
	var wholes []cover
	// parts are the applications on a path of the name, and on single names below a wildcard.
	var parts []cover
	for _, app := range a.apps {
		// An application protects only domains of its own account.
		if z != nil && app.account != z.Account.ID {
			continue
		}
		for _, c := range app.covers() {
			switch {
			case !c.covers(host):
				if strings.HasPrefix(host, "*.") && strings.HasSuffix(c.host, host[1:]) {
					parts = append(parts, c)
				}
			case c.path != "":
				parts = append(parts, c)
			default:
				wholes = append(wholes, c)
			}
		}
	}
	for _, p := range parts {
		out.apps = append(out.apps, p.app)
	}
	whole := closest(wholes)
	if whole == nil {
		if out.who, out.why = whoAnyone, "No Access application covers this name"; len(parts) > 0 {
			out.app = parts[0].app
			out.who, out.why = whoPartly, "Access covers only "+parts[0].String()+" and not the rest of the name"
		}
		return
	}
	out.app, out.apps = whole.app, append(out.apps, whole.app)
	if out.who, out.why = whole.who(); out.who == whoAnyone {
		return
	}
	open := slices.Clone(whole.public)
	for _, p := range parts {
		open = append(open, p.public...)
		switch who, why := p.who(); {
		case who == whoAnyone, who == whoPartly:
			open = append(open, p.String())
		case worse(who, out.who):
			out.who, out.why = who, why+". It covers "+p.String()
		}
	}
	slices.Sort(open)
	open = slices.Compact(open)
	switch {
	case len(open) > 0:
		out.who, out.why = whoPartly, "Access lets everyone in to "+strings.Join(open, ", ")
	case strings.HasPrefix(host, "*.") && worse(whoPartly, out.who):
		out.who, out.why = whoPartly, "Access covers only so many levels of names, so a name such as "+a.uncovered(host[1:])+" is open"
	}
}

// uncovered makes up a name that a wildcard record answers for and no application covers, since each * of an application stands for one level.
func (a *atlas) uncovered(ending string) string {
	for name := "a.b" + ending; ; name = "a." + name {
		if len(name) > 253 || !slices.ContainsFunc(a.apps, func(app *application) bool {
			return slices.ContainsFunc(app.covers(), func(c cover) bool { return c.covers(name) })
		}) {
			return name
		}
	}
}

// unrecorded answers for a name without a record that leads to a service.
func (a *atlas) unrecorded(z *zone, host string) reach {
	switch {
	case z.Status != "active":
		return reach{who: whoUnknown, why: "It has no DNS record in Cloudflare, but the domain isn't active there, so another provider may answer for it"}
	case z.Type == "partial":
		return reach{who: whoUnknown, why: "It has no DNS record in Cloudflare, but another provider answers for the rest of this domain"}
	case slices.ContainsFunc(a.byHost[host], func(s *rrset) bool { return s.kind == "HTTPS" || s.kind == "SVCB" || s.kind == "SRV" }):
		return reach{who: whoUnknown, why: "It has a record that can lead some programs to another name, which Marmot doesn't follow"}
	}
	if doubt := a.doubt(z, host); doubt != "" {
		return reach{who: whoUnknown, why: doubt}
	}
	return reach{who: whoUnknown, why: whyNoRecord}
}

// delegated returns the name below the domain that an NS record hands to other servers, if host is in it.
func (a *atlas) delegated(z *zone, host string) (string, bool) {
	for name, ok := host, true; ok && name != normalHost(z.Name); _, name, ok = strings.Cut(name, ".") {
		if slices.ContainsFunc(a.byHost[name], func(s *rrset) bool { return s.kind == "NS" }) {
			return name, true
		}
	}
	return "", false
}

var defaultPorts = map[string]string{"http": "80", "https": "443", "ssh": "22", "rdp": "3389", "smb": "445"}

// place gives a service's address without anything that can hold a credential, and the host and port it is at, if any.
func (r *rule) place() (shown, target string) {
	scheme, rest, ok := strings.Cut(r.Service, ":")
	switch {
	case !r.serves():
		if _, err := strconv.Atoi(rest); err != nil {
			return "http_status", ""
		}
		return r.Service, ""
	case !ok && (scheme == "hello_world" || scheme == "bastion"):
		return r.Service, ""
	case scheme == "unix", scheme == "unix+tls":
		file, _, _ := strings.Cut(rest, "?")
		return scheme + ":" + file, ""
	}
	text := r.Service
	if !strings.Contains(text, "://") {
		text = "http://" + text
	}
	u, err := url.Parse(text)
	if err != nil || u.Hostname() == "" {
		return "a service whose address Marmot can't read", ""
	}
	port := u.Port()
	if port == "" {
		port = defaultPorts[u.Scheme]
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if target = host; port != "" {
		target += ":" + port
	}
	shown = u.Scheme + "://" + host
	if u.Port() != "" {
		shown += ":" + u.Port()
	}
	return shown, target
}

// leadsTo names what a rule sends visitors to, with the paths it is for.
func (r *rule) leadsTo() string {
	shown, _ := r.place()
	if r.Path != "" {
		return shown + " for paths matching " + r.Path
	}
	return shown
}

// reachOfRoute says who gets to what a tunnel publishes under one name, by the records that lead there. The worst answer counts when there are several.
func (a *atlas) reachOfRoute(t *tunnel, host string) reach {
	best := reach{who: whoUnknown, why: "No DNS record leads to this route" + balancer}
	z := a.zoneOf(strings.TrimPrefix(host, "*."))
	if z != nil {
		if r := a.unrecorded(z, host); r.why != whyNoRecord {
			best = r
		}
	}
	found := false
	take := func(r reach) {
		if !found || worse(r.who, best.who) {
			best, found = r, true
		}
	}
	for _, s := range a.sets {
		if !s.leads() {
			continue
		}
		visits := s.host
		if strings.HasPrefix(s.host, "*.") && !strings.HasPrefix(host, "*") {
			// A wildcard record answers for the name only when nothing closer does.
			if !slices.Contains(a.recordsFor(host), s) {
				continue
			}
			visits = host
		}
		r := a.reachOf(s, visits)
		if r.tunnel == t && slices.ContainsFunc(r.rules, func(r *rule) bool { return routeHost(r) == host }) {
			take(r)
		}
	}
	if found || (a.has(partDNS) && (host == "*" || z != nil)) {
		return best
	}
	// Without the records of the domain, the name is taken for published.
	out := reach{tunnel: t}
	a.throughTunnel(&out, host)
	return out
}
