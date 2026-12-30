package cloudflare

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	toolName     = "name_status"
	toolExposure = "exposure"

	kindName    pluginsdk.TargetKind = "cloudflare/hostname"
	kindAccount pluginsdk.TargetKind = "cloudflare/account"

	toolTimeout = 25 * time.Second
	// maxNames keeps an answer readable. The most open names come first, so what is cut is the least urgent.
	maxNames = 200
)

// Tools is the plugin's tool manifest. Every tool here only reads.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolName, Version: 1, Title: "Read where a name leads",
			Description:   "Returns for one name, such as photos.example.com, who can reach it from the internet and why, its DNS records, the service it leads to, the tunnel in between and whether that is up, and the Access policies in front of it. It reads Cloudflare's settings and doesn't visit the name. The people that policies name are never returned.",
			Targets:       []pluginsdk.TargetKind{kindName},
			Params:        []pluginsdk.ToolParam{{Name: "name", Description: "Full name to look up, such as photos.example.com", Type: pluginsdk.ParamString, Required: true, MaxLength: 300}},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolExposure, Version: 1, Title: "Read what is open to the internet",
			Description:   "Returns every name in Cloudflare that leads to an address or through a tunnel, the most open first, with who can reach it, why and where it leads. A note says when a name leads outside your domains or to an address that may no longer be yours. Names that start with an underscore, such as those for mail and certificates, are listed apart and not counted. It also returns what looks wrong, such as a tunnel that is down. Use it for questions about what is open, what is behind a sign-in and what points at your home address.",
			Targets:       []pluginsdk.TargetKind{kindAccount},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
	}
}

// PlanTool refuses, because a read has no plan.
func (s *Source) PlanTool(_ context.Context, _ pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	return nil, status.Errorf(codes.InvalidArgument, "%s only reads, so there is nothing to plan", req.Tool)
}

// ExecuteTool runs a read. Unlike a run it goes on without a part the token can't read, and says so.
func (s *Source) ExecuteTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if _, err := pluginsdk.CheckToolRequest(s.Tools(), req, true); err != nil {
		return nil, err
	}
	config, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, toolTimeout)
	defer cancel()
	c := newClient(ctx, config)
	defer c.close()
	host := ""
	if req.Tool == toolName {
		if host = askedHost(req.StringParam("name")); host == "" {
			return nil, status.Error(codes.InvalidArgument, "name must be a full name, such as photos.example.com")
		}
	}
	e, err := gather(ctx, c, config)
	if err != nil {
		return nil, wireError(err)
	}
	a := newAtlas(e)
	result := &pluginsdk.ToolResult{}
	var out any
	if req.Tool == toolName {
		result.Target, result.TargetKind = host, kindName
		out, result.Summary, err = a.nameStatus(host)
	} else {
		result.Target, result.TargetKind = "account", kindAccount
		out, result.Summary = a.exposure()
	}
	if err != nil {
		return nil, err
	}
	if warning := e.changeWarning(); warning != "" {
		result.Warnings = append(result.Warnings, warning)
	}
	if result.Output, err = json.Marshal(out); err != nil {
		return nil, fmt.Errorf("encoding the read: %w", err)
	}
	// Whoever may edit the account picks the names of tunnels, applications and policies, so no answer is trusted.
	result.Untrusted = true
	return result, nil
}

// askedHost takes a name as a person pastes it, from an address bar too.
func askedHost(text string) string {
	text = strings.TrimSpace(text)
	if _, rest, ok := strings.Cut(text, "://"); ok {
		text = rest
	}
	text, _, _ = strings.Cut(text, "/")
	if _, rest, ok := strings.Cut(text, "@"); ok {
		text = rest
	}
	text, _, _ = strings.Cut(text, ":")
	if text = normalHost(text); !strings.Contains(text, ".") || strings.ContainsAny(text, " \t\r\n?#") {
		return ""
	}
	return text
}

// notRead names the parts an answer is without.
func (e *estate) notRead() []string {
	var out []string
	for _, g := range e.gaps {
		out = append(out, g.String())
	}
	for _, t := range e.tunnels {
		if t.unset && !t.partial {
			out = append(out, "Cloudflare has no settings for the tunnel "+t.Name+", so where it leads is unknown")
		}
	}
	for _, p := range optionalParts {
		if e.left[p] {
			out = append(out, "the "+p.what()+" are left out in the plugin's settings")
		}
	}
	return out
}

type throughAnswer struct {
	Name        string   `json:"name"`
	State       string   `json:"state"`
	Connections int      `json:"connections"`
	Configured  string   `json:"configured,omitempty"`
	LeadsTo     []string `json:"leads_to,omitempty"`
}

type accessAnswer struct {
	Application string   `json:"application"`
	Covers      []string `json:"covers"`
	Public      []string `json:"public_paths,omitempty"`
	Policies    []string `json:"policies"`
}

type recordAnswer struct {
	Name    string   `json:"name"`
	Kind    string   `json:"type"`
	Content []string `json:"content"`
	Proxied bool     `json:"proxied"`
}

type nameAnswer struct {
	Name     string         `json:"name"`
	Who      string         `json:"who_can_reach"`
	Why      string         `json:"why"`
	Note     string         `json:"note,omitempty"`
	Records  []recordAnswer `json:"dns_records"`
	Tunnel   *throughAnswer `json:"tunnel,omitempty"`
	Access   *accessAnswer  `json:"access,omitempty"`
	Problems []string       `json:"problems"`
	NotRead  []string       `json:"not_read,omitempty"`
}

func (a *atlas) nameStatus(host string) (*nameAnswer, string, error) {
	out := &nameAnswer{Name: host, Who: whoUnknown, Records: []recordAnswer{}, Problems: []string{}, NotRead: a.notRead()}
	sets, r := a.look(host)
	if a.zoneOf(host) == nil && r.tunnel == nil {
		var names []string
		for i := range a.zones {
			names = append(names, a.zones[i].Name)
		}
		if len(names) > 10 {
			names = append(names[:10:10], "and others")
		}
		return nil, "", status.Errorf(codes.NotFound, "%s isn't in a domain the token sees. It sees %s", host, strings.Join(names, ", "))
	}
	out.Who, out.Why, out.Note = r.who, r.why, a.note(r)
	out.Problems = append(out.Problems, a.problems(host, r)...)
	if r.why == whyNoRecord {
		for _, t := range a.tunnels {
			if slices.ContainsFunc(t.rules, func(r rule) bool { return normalHost(r.Hostname) == host }) {
				out.Problems = append(out.Problems, "The tunnel "+t.Name+" has a route for this name, but no DNS record leads there")
			}
		}
	}
	for _, s := range sets {
		out.Records = append(out.Records, recordAnswer{s.host, s.kind, s.content, s.proxied})
	}
	if r.tunnel != nil {
		t := r.tunnel
		out.Tunnel = &throughAnswer{Name: t.Name, State: t.Status, Connections: t.connections()}
		if !t.known() {
			out.Tunnel.Configured = "on the machine it runs on, so Marmot can't see where the name leads"
			if t.unset {
				out.Tunnel.Configured = "unknown, because Cloudflare has no settings for it"
			} else if t.partial {
				out.Tunnel.Configured = "unknown, because the token can't read it"
			}
		}
		for _, rule := range r.rules {
			out.Tunnel.LeadsTo = append(out.Tunnel.LeadsTo, rule.leadsTo())
		}
	}
	if r.app != nil {
		out.Access = &accessAnswer{Application: r.app.Name, Policies: r.app.policies()}
		for _, c := range r.app.covers() {
			out.Access.Covers = append(out.Access.Covers, c.String())
			out.Access.Public = append(out.Access.Public, c.public...)
		}
	}
	return out, host + " can be reached by: " + out.Who, nil
}

// canRead says whether a part was read for one domain.
func (e *estate) canRead(p part, zone string) bool {
	return !e.left[p] && !slices.ContainsFunc(e.gaps, func(g gap) bool { return g.part == p && (g.zone == "" || g.zone == zone) })
}

// look says where a name leads. Without the DNS records of its domain, a tunnel's route for the name is taken for published.
func (a *atlas) look(host string) ([]*rrset, reach) {
	z := a.zoneOf(host)
	sets := a.recordsFor(host)
	if z != nil && len(a.byHost[host]) == 0 {
		// A wildcard above it doesn't answer for a name that was handed to other servers.
		if _, ok := a.delegated(z, host); ok {
			sets = nil
		}
	}
	if len(sets) > 0 {
		return sets, a.worst(sets, host)
	}
	if z != nil && a.canRead(partDNS, z.Name) {
		return nil, a.unrecorded(z, host)
	}
	out, found := reach{who: whoUnknown, why: "Marmot can't see the DNS records of its domain"}, false
	for _, t := range a.tunnels {
		if !slices.ContainsFunc(t.rulesFor(host), func(r *rule) bool { return r.serves() && !r.any() }) {
			continue
		}
		r := reach{tunnel: t}
		a.throughTunnel(&r, host)
		if !found || worse(r.who, out.who) {
			out, found = r, true
		}
	}
	return nil, out
}

// worst is the most open answer of a name's records, since a visitor may take any of them.
func (a *atlas) worst(sets []*rrset, host string) reach {
	var out reach
	for i, s := range sets {
		if r := a.reachOf(s, host); i == 0 || worse(r.who, out.who) {
			out = r
		}
	}
	return out
}

func (t *tunnel) connections() int {
	n := 0
	for _, c := range t.connectors {
		n += len(c.Conns)
	}
	return n
}

// problems says what looks wrong with where a name leads.
func (a *atlas) problems(host string, r reach) []string {
	out := []string{}
	if t := r.tunnel; t != nil {
		if t.Status != "healthy" && t.Status != "" {
			out = append(out, fmt.Sprintf("The tunnel %s is %s", t.Name, t.Status))
		}
		if t.known() && !slices.ContainsFunc(r.rules, (*rule).serves) {
			out = append(out, "The tunnel "+t.Name+" has no route for "+host)
		}
	} else if r.why == whyGone {
		out = append(out, gone)
	}
	return out
}

const (
	isHome  = "This is where one of your tunnels connects from"
	notHome = "None of your tunnels connects from this address. If it should be your home address, it is out of date"
)

// addressNote compares addresses with those the tunnels connect from. It says nothing without one of the same family to compare with.
func (a *atlas) addressNote(addresses []string) string {
	compared := false
	for _, text := range addresses {
		ip, err := netip.ParseAddr(text)
		if err != nil || privateAddress(text) || placeholder(text) {
			continue
		}
		for _, t := range a.tunnels {
			for _, c := range t.connectors {
				for _, conn := range c.Conns {
					from, err := netip.ParseAddr(conn.OriginIP)
					if err != nil || privateAddress(conn.OriginIP) || from.Unmap().Is4() != ip.Unmap().Is4() {
						continue
					}
					// Each machine at home has an IPv6 address of its own, in one network.
					bits := 32
					if ip.Unmap().Is6() {
						bits = 64
					}
					if home, err := from.Unmap().WithZone("").Prefix(bits); err == nil && home.Contains(ip.Unmap()) {
						return isHome
					}
					compared = true
				}
			}
		}
	}
	if compared {
		return notHome
	}
	return ""
}

// placeholder says whether an address is one people enter when nothing is meant to be there, as for a redirect in Cloudflare.
func placeholder(text string) bool {
	ip, err := netip.ParseAddr(text)
	return err == nil && (netip.MustParsePrefix("100::/64").Contains(ip) || netip.MustParsePrefix("192.0.2.0/24").Contains(ip))
}

// technical says whether a name is for programs, such as those of mail providers and certificates, and not for visitors. One that goes through Cloudflare or to an address counts as any other.
func technical(host string, r reach) bool {
	return !r.proxied && !r.toTunnel && len(r.addresses) == 0 && slices.ContainsFunc(strings.Split(host, "."), func(label string) bool { return strings.HasPrefix(label, "_") })
}

// note says what a person should know about where a name ends.
func (a *atlas) note(r reach) string {
	if r.other != "" {
		return "It leads to " + r.other + ", outside the domains Marmot sees. That can be a hosting service, or your home through dynamic DNS"
	}
	note := a.addressNote(r.addresses)
	if r.proxied && slices.ContainsFunc(r.addresses, func(ip string) bool { return !privateAddress(ip) && !placeholder(ip) }) {
		if note != "" {
			note += ". "
		}
		note += "Someone who knows the address can go around Cloudflare, unless your router or server lets in only Cloudflare"
	}
	return note
}

type exposedName struct {
	Name     string   `json:"name"`
	Who      string   `json:"who_can_reach"`
	Why      string   `json:"why"`
	Through  string   `json:"through"`
	LeadsTo  []string `json:"leads_to"`
	Note     string   `json:"note,omitempty"`
	Problems []string `json:"problems,omitempty"`
}

type exposureAnswer struct {
	Counts    map[string]int `json:"names_by_who_can_reach"`
	Names     []exposedName  `json:"names"`
	More      int            `json:"names_not_shown,omitempty"`
	Technical []string       `json:"names_for_mail_and_checks,omitempty"`
	Problems  []string       `json:"problems"`
	NotRead   []string       `json:"not_read,omitempty"`
}

// names lists every name a visitor could ask for: those with a record, and those a tunnel or an application knows that a wildcard record answers for.
func (a *atlas) names() []string {
	var out []string
	add := func(host string) {
		if host == "" || slices.Contains(out, host) {
			return
		}
		z := a.zoneOf(host)
		if len(a.recordsFor(host)) > 0 || z == nil || !a.canRead(partDNS, z.Name) || a.unrecorded(z, host).why != whyNoRecord {
			out = append(out, host)
		}
	}
	for _, s := range a.sets {
		add(s.host)
	}
	for _, t := range a.tunnels {
		for i := range t.rules {
			if !t.rules[i].any() {
				add(normalHost(t.rules[i].Hostname))
			}
		}
	}
	for _, app := range a.apps {
		for _, c := range app.covers() {
			if len(a.recordsFor(c.host)) > 0 && !strings.Contains(c.host, "*") {
				add(c.host)
			}
		}
	}
	return out
}

func (a *atlas) exposure() (*exposureAnswer, string) {
	out := &exposureAnswer{Counts: map[string]int{}, Names: []exposedName{}, Problems: []string{}, NotRead: a.notRead()}
	hosts := a.names()
	for _, host := range hosts {
		_, r := a.look(host)
		if technical(host, r) {
			out.Technical = append(out.Technical, host)
			continue
		}
		n := exposedName{Name: host, Who: r.who, Why: r.why, Note: a.note(r)}
		n.Problems = a.problems(host, r)
		switch {
		case r.tunnel != nil:
			n.Through = "the tunnel " + r.tunnel.Name
			for _, rule := range r.rules {
				n.LeadsTo = append(n.LeadsTo, rule.leadsTo())
			}
			if !r.tunnel.known() {
				n.LeadsTo = []string{"set on the machine the tunnel runs on, so Marmot can't see it"}
				if r.tunnel.unset {
					n.LeadsTo = []string{"unknown, because Cloudflare has no settings for the tunnel"}
				} else if r.tunnel.partial {
					n.LeadsTo = []string{"unknown, because the token can't read the tunnel"}
				}
			}
		case len(r.addresses) > 0 || r.other != "":
			if n.LeadsTo = r.addresses; r.other != "" {
				n.LeadsTo = []string{r.other}
			}
			n.Through = "nothing, visitors go straight there"
			if r.proxied {
				n.Through = "Cloudflare"
			}
		default:
			switch n.Through = "nothing"; {
			case r.toTunnel:
				n.Through = "a tunnel"
			case n.Who == whoUnknown:
				n.Through = "unknown"
			}
		}
		out.Counts[n.Who]++
		out.Names = append(out.Names, n)
	}
	slices.SortStableFunc(out.Names, func(x, y exposedName) int {
		if x.Who != y.Who {
			return slices.Index(worstFirst, x.Who) - slices.Index(worstFirst, y.Who)
		}
		return strings.Compare(x.Name, y.Name)
	})
	for _, t := range a.tunnels {
		if t.Status != "healthy" && t.Status != "" {
			out.Problems = append(out.Problems, fmt.Sprintf("The tunnel %s is %s", t.Name, t.Status))
		}
		for i := range t.rules {
			r := &t.rules[i]
			if host := normalHost(r.Hostname); !r.any() && !strings.HasPrefix(host, "*") && a.reachOfRoute(t, host).tunnel == nil {
				out.Problems = append(out.Problems, "The tunnel "+t.Name+" has a route for "+host+", but no DNS record leads there")
			}
		}
	}
	for _, z := range a.zones {
		switch {
		case z.Status != "active":
			out.Problems = append(out.Problems, "The domain "+z.Name+" is "+z.Status+" in Cloudflare")
		case z.Paused:
			out.Problems = append(out.Problems, "Cloudflare is paused for "+z.Name+", so it protects nothing there")
		}
	}
	out.Problems = slices.Compact(out.Problems)
	summary := fmt.Sprintf("%d of %d names are open to anyone, in full or in part", out.Counts[whoAnyone]+out.Counts[whoPartly], len(out.Names))
	if unknown := out.Counts[whoUnknown]; unknown > 0 {
		summary += fmt.Sprintf(", and Marmot can't tell for %d", unknown)
	}
	if !a.has(partDNS) {
		summary = "Marmot can't tell all that is open without the DNS records"
	}
	if more := len(out.Names) - maxNames; more > 0 {
		out.Names, out.More = out.Names[:maxNames], more
	}
	return out, summary
}

// wireError gives an error the gRPC code that says what to do about it, since errors otherwise all arrive as Unknown.
func wireError(err error) error {
	switch {
	case hasStatus(err, http.StatusUnauthorized), hasStatus(err, http.StatusBadRequest):
		return status.Error(codes.Unauthenticated, err.Error())
	case hasStatus(err, http.StatusTooManyRequests):
		return status.Error(codes.ResourceExhausted, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, err.Error())
	}
	return err
}
