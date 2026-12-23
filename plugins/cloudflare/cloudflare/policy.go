package cloudflare

import (
	"encoding/json"
	"net/netip"
	"slices"
	"strings"
)

type policy struct {
	Name       string      `json:"name"`
	Decision   string      `json:"decision"`
	Precedence int         `json:"precedence"`
	Include    []condition `json:"include"`
	Exclude    []condition `json:"exclude"`
	Require    []condition `json:"require"`
}

// scope is how many people meet a condition. Only a condition known to be narrow counts as one that keeps strangers out.
type scope int

const (
	narrow scope = iota
	// unsure is a condition whose content Marmot doesn't see, or a kind it doesn't know.
	unsure
	wide
	everybody
)

// condition is one condition of a policy: its kind, such as email or geo, and how many people meet it. Whom it names is not kept.
type condition struct {
	kind  string
	scope scope
	// domain is the ending of an email condition, held only until it is known whether it is one of the account's own.
	domain string
	// group is the ID of the rule group the condition names.
	group string
}

// narrowKinds name people, machines or groups that someone chose.
var narrowKinds = []string{
	"email", "email_list", "service_token", "any_valid_service_token", "service_token_tag", "certificate", "common_name", "github-organization", "gsuite", "azureAD", "okta", "cloudflare_account_member", "linked_app_token",
}

// wideKinds are met by people nobody chose. Anyone can have an account at most sign-in methods.
var wideKinds = []string{"geo", "login_method", "auth_method"}

// publicMail are providers where anyone can make an address. A provider that isn't here still counts as unsure, never as narrow.
var publicMail = []string{"gmail.com", "googlemail.com", "outlook.com", "hotmail.com", "live.com", "msn.com", "yahoo.com", "icloud.com", "me.com", "aol.com", "proton.me", "protonmail.com", "gmx.com", "gmx.de", "gmx.net", "web.de", "mail.com", "zoho.com"}

func (c *condition) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	kinds := make([]string, 0, len(fields))
	for kind := range fields {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	c.kind, c.scope = strings.Join(kinds, "+"), unsure
	switch {
	case c.kind == "everyone":
		c.scope = everybody
	case slices.Contains(narrowKinds, c.kind):
		c.scope = narrow
	case slices.Contains(wideKinds, c.kind):
		c.scope = wide
	case c.kind == "ip":
		var ip struct {
			IP string `json:"ip"`
		}
		if json.Unmarshal(fields["ip"], &ip) == nil {
			c.scope = scopeOfRange(ip.IP)
		}
	case c.kind == "group":
		var g struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(fields["group"], &g) == nil {
			c.group = g.ID
		}
	case c.kind == "email_domain":
		var email struct {
			Domain string `json:"domain"`
		}
		if json.Unmarshal(fields["email_domain"], &email) == nil {
			if c.domain = normalHost(strings.TrimPrefix(email.Domain, "@")); slices.Contains(publicMail, c.domain) {
				c.scope = wide
			}
		}
	}
	return nil
}

// scopeOfRange takes a range no larger than what one home or office gets for a narrow one.
func scopeOfRange(text string) scope {
	if ip, err := netip.ParseAddr(text); err == nil {
		text = netip.PrefixFrom(ip, ip.BitLen()).String()
	}
	ip, err := netip.ParsePrefix(text)
	if err != nil {
		return unsure
	}
	// All of IPv4 can also be written as a part of IPv6.
	if ip.Addr().Is4In6() && ip.Bits() >= 96 {
		ip = netip.PrefixFrom(ip.Addr().Unmap(), ip.Bits()-96)
	} else if ip.Addr().Is6() && netip.PrefixFrom(netip.MustParseAddr("::ffff:0:0"), ip.Bits()).Masked() == ip.Masked() {
		return everybody
	}
	if slices.ContainsFunc(privateRanges, func(p netip.Prefix) bool { return p.Contains(ip.Addr()) && ip.Bits() >= p.Bits() }) {
		return narrow
	}
	home, most := 24, 7
	if ip.Addr().Is6() {
		home, most = 48, 15
	}
	switch {
	case ip.Bits() <= most:
		return everybody
	case ip.Bits() >= home:
		return narrow
	}
	return wide
}

var privateRanges = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("192.168.0.0/16"), netip.MustParsePrefix("fc00::/7"), sharedRange}

// settle makes an email ending narrow when it is one of the account's own domains, since nobody else can make such an address.
func settle(conditions []condition, zones []zone) {
	for i := range conditions {
		c := &conditions[i]
		if c.domain != "" && slices.ContainsFunc(zones, func(z zone) bool { return z.Status == "active" && normalHost(z.Name) == c.domain }) {
			c.scope = narrow
		}
		c.domain = ""
	}
}

// scope says how many people a policy applies to: whoever meets one of the first conditions and all of the required ones. Whom it excludes doesn't count, since that still leaves nearly everyone.
func (p *policy) scope() scope { return scopeOf(p.Include, p.Require) }

func scopeOf(include, require []condition) scope {
	out := narrow
	// Conditions that weren't sent are not conditions nobody meets.
	if len(include) == 0 {
		out = unsure
	}
	for _, c := range include {
		out = max(out, c.scope)
	}
	for _, c := range require {
		out = min(out, c.scope)
	}
	return out
}

// maxNesting is how deep rule groups are followed into each other.
const maxNesting = 5

// resolve sets the scope of conditions that name a rule group, also of those inside the group. One that isn't there or leads back to itself stays unsure.
func resolve(conditions []condition, groups map[string]*group, inside []string) {
	for i := range conditions {
		c := &conditions[i]
		g := groups[c.group]
		if c.group == "" || g == nil || slices.Contains(inside, c.group) || len(inside) == maxNesting {
			continue
		}
		// The group's own conditions stay as they are, since what they mean depends on the way there.
		include, require := slices.Clone(g.Include), slices.Clone(g.Require)
		way := append(slices.Clone(inside), c.group)
		resolve(include, groups, way)
		resolve(require, groups, way)
		c.scope = scopeOf(include, require)
	}
}

// groupPermission is the one permission nobody has to give.
const groupPermission = "Access: Groups Read"

// who says whom the application lets in. The most open of its policies counts.
func (a *application) who() (who, why string) {
	app := "The Access application " + a.Name
	if !slices.Contains(guards, a.Type) {
		return whoUnknown, "Marmot doesn't know what an Access application of the type " + a.Type + " does"
	}
	// Applications of this type have no policies of their own.
	if a.Type == "end_user" && (a.Policies == nil || len(*a.Policies) == 0) {
		return whoSignedIn, app + " lets in everyone who makes an account"
	}
	if a.Policies == nil {
		return whoUnknown, "Cloudflare doesn't show the policies of the Access application " + a.Name
	}
	found := false
	for _, p := range *a.Policies {
		got, says := whoUnknown, app+" has a condition that Marmot can't look into, such as an IP list or a device check, so strangers may meet it"
		if a.hidden {
			says = app + " rests on a rule group, and the token can't read those. With the permission " + groupPermission + " Marmot can look into it"
		}
		s := p.scope()
		switch p.Decision {
		case "deny":
			continue
		case "bypass", "non_identity":
			switch s {
			case everybody:
				got, says = whoAnyone, app+" lets everyone past without signing in"
			case wide:
				got, says = whoPartly, app+" lets visitors past without signing in on a condition many meet, such as their country"
			case narrow:
				got, says = whoAccess, app+" decides who gets in"
			}
		case "allow":
			switch s {
			case everybody:
				got, says = whoSignedIn, app+" lets in everyone who signs in"
			case wide:
				got, says = whoSignedIn, app+" lets in everyone who signs in and meets a condition many do, such as an account at a sign-in method or their country"
			case narrow:
				got, says = whoAccess, app+" decides who gets in"
			}
		default:
			says = app + " has a policy that Marmot doesn't know the effect of"
		}
		if !found || worse(got, who) {
			found, who, why = true, got, says
		}
	}
	if !found {
		return whoUnknown, "Cloudflare shows no policy that lets anyone in for the Access application " + a.Name + ", and Marmot can't tell whether that is all of them"
	}
	return who, why
}
