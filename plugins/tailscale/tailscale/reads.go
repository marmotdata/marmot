package tailscale

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	// daysAway is how long nobody has seen a device before it counts as away.
	daysAway = 30
	// maxLine bounds one line of an answer. A summary gets fewer and shorter ones, because Marmot passes on 1,000 bytes of it.
	maxLine     = 400
	maxNamed    = 3
	maxNameLine = 120
)

type deviceStatus struct {
	Name     string `json:"name"`
	State    string `json:"state"`
	LastSeen string `json:"last_seen,omitempty"`
	Reach    *reach `json:"reach,omitempty"`
	DeviceFields
	KeyDaysLeft *int     `json:"key_days_left,omitempty"`
	Problems    []string `json:"problems"`
}

func (d deviceStatus) short(most int) any {
	for _, list := range []*[]string{&d.SubnetRoutes, &d.WaitingRoutes, &d.Tags} {
		*list = cut(*list, most)
	}
	return d
}

// reach answers whether the access policy lets one device reach another on a port.
type reach struct {
	From     string `json:"from"`
	Port     int    `json:"port"`
	Protocol string `json:"protocol"`
	// Allowed is yes, no or unknown.
	Allowed string `json:"allowed"`
	// TestedAs are the names Tailscale was asked about for the other device.
	TestedAs []string `json:"tested_as,omitempty"`
	Notes    []string `json:"notes,omitempty"`
}

func (c *client) deviceStatus(ctx context.Context, name, from string, port int) (*device, any, string, error) {
	if (strings.TrimSpace(from) == "") != (port == 0) {
		return nil, nil, "", status.Error(codes.InvalidArgument, "give both from and port to test whether one device may reach another, such as port 443 for a web page or 22 for SSH")
	}
	devices, err := c.devices(ctx)
	if err != nil {
		return nil, nil, "", err
	}
	d, err := find(devices, name)
	if err != nil {
		return nil, nil, "", err
	}
	now := time.Now()
	out := deviceStatus{Name: d.short(), State: d.state(), LastSeen: d.LastSeen.String(), DeviceFields: d.fields(), Problems: d.problems(now, defaultDays)}
	if !d.ExpiryDisabled && !d.Expires.IsZero() {
		left := daysBetween(now, d.Expires.Time)
		out.KeyDaysLeft = &left
	}
	summary := fmt.Sprintf("%s is %s", d.short(), d.state())
	if d.state() == stateUnknown {
		summary = fmt.Sprintf("Tailscale doesn't say whether %s is online", d.short())
	}
	if len(out.Problems) > 0 {
		summary += ": " + strings.Join(out.Problems, "; ")
	}
	if port != 0 {
		other, err := find(devices, from)
		if err != nil {
			return nil, nil, "", err
		}
		if out.Reach, err = c.reach(ctx, other, d, port); err != nil {
			return nil, nil, "", err
		}
		switch {
		case d.BlocksIncoming:
			summary += fmt.Sprintf(". %s can't reach it, because it is set to refuse every incoming connection", other.short())
		case out.Reach.Allowed == "yes":
			summary += fmt.Sprintf(". The access policy lets %s reach it on TCP port %d", other.short(), port)
		case out.Reach.Allowed == "no":
			summary += fmt.Sprintf(". The access policy doesn't let %s reach it on TCP port %d", other.short(), port)
		default:
			summary += fmt.Sprintf(". Marmot can't tell whether %s may reach it on TCP port %d", other.short(), port)
		}
	}
	return d, out, summary, nil
}

// find looks a device up by its ID, a Tailscale address, its DNS name or its host name.
func find(devices []*device, asked string) (*device, error) {
	asked = strings.TrimSuffix(strings.TrimSpace(asked), ".")
	address, _ := netip.ParseAddr(asked)
	for _, matches := range []func(*device) bool{
		func(d *device) bool { return d.NodeID == asked },
		func(d *device) bool {
			return address.IsValid() && slices.ContainsFunc(d.Addresses, func(a string) bool { ip, err := netip.ParseAddr(a); return err == nil && ip == address })
		},
		func(d *device) bool { return strings.EqualFold(strings.TrimSuffix(d.Name, "."), asked) },
		func(d *device) bool { return strings.EqualFold(d.short(), asked) },
		func(d *device) bool { return strings.EqualFold(d.Hostname, asked) },
	} {
		var found []*device
		for _, d := range devices {
			if asked != "" && matches(d) {
				found = append(found, d)
			}
		}
		switch len(found) {
		case 0:
			continue
		case 1:
			return found[0], nil
		}
		var which []string
		for _, d := range found[:min(len(found), 10)] {
			which = append(which, strings.TrimSuffix(d.Name, "."))
		}
		return nil, status.Errorf(codes.InvalidArgument, "%d devices are called %q: %s. Ask with the full name", len(found), asked, strings.Join(which, ", "))
	}
	return nil, status.Errorf(codes.NotFound, "the tailnet has no device %q. Ask with its name in the Tailscale admin console", asked)
}

// server reports whether a device is meant to stay connected: someone gave it a tag or switched its key expiry off.
func (d *device) server() bool { return !d.External && (len(d.Tags) > 0 || d.ExpiryDisabled) }

// keyProblem says that the key has expired or does so within some days.
func (d *device) keyProblem(now time.Time, days int) string {
	if d.External || d.ExpiryDisabled || d.Expires.IsZero() {
		return ""
	}
	switch left := d.Expires.Sub(now); {
	case left <= 0:
		return "its key has expired, so nothing reaches it until someone signs in on it again"
	case left < 24*time.Hour:
		return "its key expires within a day"
	case left <= time.Duration(days)*24*time.Hour:
		return fmt.Sprintf("its key expires in %d days", daysBetween(now, d.Expires.Time))
	}
	return ""
}

func (d *device) away(now time.Time) bool {
	return d.state() != stateOnline && !d.LastSeen.IsZero() && daysBetween(d.LastSeen.Time, now) >= daysAway
}

func (d *device) problems(now time.Time, days int) []string {
	out := []string{}
	if p := d.keyProblem(now, days); p != "" {
		out = append(out, p)
	}
	if d.away(now) {
		out = append(out, fmt.Sprintf("it was last seen %d days ago", daysBetween(d.LastSeen.Time, now)))
	}
	if !d.External && !d.Authorized {
		out = append(out, "it waits for approval to join the tailnet")
	}
	if d.LockError != "" {
		out = append(out, "tailnet lock keeps it out, because its key isn't signed")
	}
	if w := d.waiting(); len(w) > 0 {
		out = append(out, "routes wait for approval: "+strings.Join(cut(w, maxNamed), ", "))
	}
	if d.UpdateAvailable {
		out = append(out, "Tailscale on it needs an update")
	}
	return out
}

// reach asks Tailscale to test the policy in force for everything the other device counts as: its owner or its tags, and its own address. One that passes is enough, since each rule only ever allows. It is a no only when Tailscale said so for all of them.
func (c *client) reach(ctx context.Context, from, to *device, port int) (*reach, error) {
	out := &reach{From: from.short(), Port: port, Protocol: "tcp", Allowed: "unknown"}
	target := addressOf(to)
	switch {
	case to.BlocksIncoming:
		out.Allowed, out.Notes = "no", []string{to.short() + " is set to refuse every incoming connection, whatever the policy says"}
		return out, nil
	case from.External:
		out.Notes = []string{from.short() + " is shared in from another tailnet. By default such a device can't start connections here, unless devices are shared both ways"}
		return out, nil
	case to.External:
		out.Notes = []string{to.short() + " is shared in from another tailnet, whose own policy decides who may reach it. Ask its owner"}
		return out, nil
	case target == "":
		out.Notes = []string{to.short() + " has no Tailscale address"}
		return out, nil
	}
	p, _, err := c.policy(ctx)
	if err != nil {
		return out.withoutRight(c, err)
	}
	who := sorted(from.Tags)
	if len(who) == 0 && from.User != "" {
		who = []string{from.User}
	}
	if address := addressOf(from); address != "" {
		who = append(who, address)
	}
	for _, source := range who {
		body, err := json.Marshal([]map[string]any{{"src": source, "proto": "tcp", "accept": []string{net.JoinHostPort(target, strconv.Itoa(port))}}})
		if err != nil {
			return nil, fmt.Errorf("encoding the test: %w", err)
		}
		v, err := c.validate(ctx, jsonType, body)
		if err != nil {
			return out.withoutRight(c, err)
		}
		if v.passed() {
			out.Allowed, out.TestedAs = "yes", []string{source}
			break
		}
		if v.drops() {
			out.TestedAs = append(out.TestedAs, source)
		}
	}
	switch {
	case out.Allowed == "yes" || len(who) == 0 || len(out.TestedAs) < len(who):
	case p.hasPostures():
		out.Notes = append(out.Notes, "Some rules also ask something of the device itself, such as its operating system, and this test can't check that")
	default:
		out.Allowed = "no"
	}
	return out, nil
}

// withoutRight leaves the question open when the credential may not ask it, and passes any other error on.
func (r *reach) withoutRight(c *client, err error) (*reach, error) {
	lacks := c.missing(err, scopePolicy, scopePosture)
	if lacks == nil {
		return nil, err
	}
	r.Notes = append(r.Notes, lacking("who may reach what", lacks))
	return r, nil
}

// drops reports whether every error of a test is that the policy lets nothing through.
func (v *verdict) drops() bool {
	found := false
	for _, d := range v.Data {
		for _, text := range d.Errors {
			m := wrongReach.FindStringSubmatch(text)
			if m == nil || m[2] != "Accept" {
				return false
			}
			found = true
		}
	}
	return found
}

// addressOf prefers the IPv4 address of a device.
func addressOf(d *device) string {
	other := ""
	for _, a := range d.Addresses {
		ip, err := netip.ParseAddr(a)
		if err == nil && ip.Is4() {
			return a
		}
		if err == nil && other == "" {
			other = a
		}
	}
	return other
}

type entry struct {
	Name     string   `json:"name"`
	Owner    string   `json:"owner,omitempty"`
	Tags     []string `json:"tags,omitempty"`
	Expires  string   `json:"key_expires,omitempty"`
	DaysLeft *int     `json:"key_days_left,omitempty"`
	LastSeen string   `json:"last_seen,omitempty"`
	Days     *int     `json:"days_offline,omitempty"`
	Version  string   `json:"client_version,omitempty"`
	Routes   []string `json:"routes,omitempty"`
}

// entries is a list with its full length, since only the first of a long one are returned.
type entries struct {
	Count   int     `json:"count"`
	Devices []entry `json:"devices"`
}

func (e *entries) add(x entry) {
	e.Count++
	e.Devices = append(e.Devices, x)
}

func (e *entries) short(most int) *entries {
	if e == nil {
		return nil
	}
	out := &entries{Count: e.Count, Devices: slices.Clone(e.Devices[:min(len(e.Devices), most)])}
	for i := range out.Devices {
		out.Devices[i].Routes, out.Devices[i].Tags = cut(out.Devices[i].Routes, most), cut(out.Devices[i].Tags, most)
	}
	return out
}

type tailnetHealth struct {
	Devices  int      `json:"devices"`
	Online   int      `json:"online"`
	Warning  string   `json:"credential_warning,omitempty"`
	Expired  *entries `json:"keys_expired,omitempty"`
	Expiring *entries `json:"keys_expiring,omitempty"`
	Servers  *entries `json:"servers_offline,omitempty"`
	Away     *entries `json:"not_seen_for_a_month,omitempty"`
	Updates  *entries `json:"need_an_update,omitempty"`
	Routes   *entries `json:"routes_waiting,omitempty"`
	Waiting  *entries `json:"devices_waiting,omitempty"`
	Locked   *entries `json:"kept_out_by_tailnet_lock,omitempty"`
}

func (h tailnetHealth) short(most int) any {
	for _, list := range []**entries{&h.Expired, &h.Expiring, &h.Servers, &h.Away, &h.Updates, &h.Routes, &h.Waiting, &h.Locked} {
		*list = (*list).short(most)
	}
	return h
}

func (c *client) health(ctx context.Context, days int) (any, string, error) {
	devices, err := c.devices(ctx)
	if err != nil {
		return nil, "", err
	}
	now := time.Now()
	out := tailnetHealth{Devices: len(devices), Warning: c.excess()}
	// The most urgent first: keys by date, and what has been away longest.
	byKey := slices.SortedStableFunc(slices.Values(devices), func(a, b *device) int { return a.Expires.Compare(b.Expires.Time) })
	bySeen := slices.SortedStableFunc(slices.Values(devices), func(a, b *device) int { return a.LastSeen.Compare(b.LastSeen.Time) })
	byName := slices.SortedStableFunc(slices.Values(devices), func(a, b *device) int { return cmp.Compare(a.short(), b.short()) })
	put := func(to **entries, x entry) {
		if *to == nil {
			*to = &entries{}
		}
		(*to).add(x)
	}
	for _, d := range byKey {
		if d.keyProblem(now, days) == "" {
			continue
		}
		left := daysBetween(now, d.Expires.Time)
		x := entry{Name: d.short(), Owner: d.owner(), Tags: d.Tags, Expires: d.Expires.String(), DaysLeft: &left}
		if d.Expires.After(now) {
			put(&out.Expiring, x)
		} else {
			x.DaysLeft = nil
			put(&out.Expired, x)
		}
	}
	for _, d := range bySeen {
		x := entry{Name: d.short(), Owner: d.owner(), Tags: d.Tags, LastSeen: d.LastSeen.String()}
		if !d.LastSeen.IsZero() {
			gone := daysBetween(d.LastSeen.Time, now)
			x.Days = &gone
		}
		if d.server() && (d.state() == stateOffline || d.away(now)) {
			put(&out.Servers, x)
		} else if d.away(now) {
			put(&out.Away, x)
		}
	}
	for _, d := range byName {
		x := entry{Name: d.short(), Owner: d.owner(), Tags: d.Tags}
		if d.state() == stateOnline {
			out.Online++
		}
		if d.UpdateAvailable {
			u := x
			u.Version = d.ClientVersion
			put(&out.Updates, u)
		}
		if w := d.waiting(); len(w) > 0 {
			r := x
			r.Routes = w
			put(&out.Routes, r)
		}
		if !d.External && !d.Authorized {
			put(&out.Waiting, x)
		}
		if d.LockError != "" {
			put(&out.Locked, x)
		}
	}
	var parts []string
	for _, p := range []struct {
		list *entries
		what string
	}{
		{out.Expired, "with an expired key"}, {out.Expiring, fmt.Sprintf("with a key that expires within %d days", days)}, {out.Servers, "that look like servers and are offline"},
		{out.Away, "not seen for a month"}, {out.Routes, "with routes that wait for approval"}, {out.Waiting, "waiting for approval"},
		{out.Locked, "kept out by tailnet lock"}, {out.Updates, "that need a Tailscale update"},
	} {
		if p.list != nil {
			parts = append(parts, fmt.Sprintf("%d %s", p.list.Count, p.what))
		}
	}
	if len(parts) == 0 {
		return out, fmt.Sprintf("None of the %d devices needs attention", len(devices)), nil
	}
	return out, fmt.Sprintf("Of %d devices: %s", len(devices), strings.Join(parts, ", ")), nil
}

type policyCheck struct {
	// Result is accepted or refused.
	Result   string   `json:"result"`
	Warnings []string `json:"warnings,omitempty"`
	Reasons  []string `json:"reasons,omitempty"`
	*difference
}

func (p policyCheck) short(most int) any {
	d := difference{}
	if p.difference != nil {
		d = *p.difference
	}
	for _, list := range []*[]string{&p.Warnings, &p.Reasons, &d.AddedRules, &d.RemovedRules, &d.AddedSSHRules, &d.RemovedSSHRules, &d.AddedTests, &d.RemovedTests, &d.Names, &d.Hidden} {
		*list = slices.Clone(cut(*list, most))
		for i, line := range *list {
			(*list)[i] = shortLine(line, maxLine)
		}
	}
	p.difference = &d
	return p
}

func shortLine(line string, most int) string {
	if len(line) <= most {
		return line
	}
	return strings.ToValidUTF8(line[:most], "") + " (cut)"
}

func (c *client) checkPolicy(ctx context.Context, text string) (any, string, error) {
	next, err := parsePolicy([]byte(text))
	if err != nil {
		return policyCheck{Result: "refused", Reasons: []string{err.Error()}}, "The policy can't be used: " + err.Error(), nil
	}
	now, _, err := c.policy(ctx)
	var v *verdict
	if err == nil {
		v, err = c.validate(ctx, hujsonType, []byte(text))
	}
	if err != nil {
		if lacks := c.missing(err, scopePolicy, scopePosture); lacks != nil {
			return nil, "", status.Error(codes.PermissionDenied, lacking("the policy file", lacks))
		}
		return nil, "", err
	}
	out := policyCheck{Result: "accepted", difference: compare(now, next)}
	out.Warnings = append(warnings(now, next, out.difference), v.remarks(next)...)
	switch m, err := c.management(ctx); {
	case denied(err):
		out.Warnings = append(out.Warnings, noManagement)
	case err != nil:
		return nil, "", err
	case m.Elsewhere:
		out.Warnings = append(out.Warnings, strings.TrimSpace("The policy file is kept outside Tailscale, so make the change there. "+m.Link))
	}
	if !v.passed() {
		out.Result, out.Reasons = "refused", v.reasons(next)
		return out, "Tailscale would refuse this policy: " + strings.Join(cutLines(out.Reasons), "; "), nil
	}
	return out, "Tailscale would accept this policy. " + out.summary() + ". This was only a check", nil
}

func cutLines(texts []string) []string {
	out := cut(slices.Clone(texts), maxNamed)
	for i, t := range out {
		out[i] = shortLine(t, maxNameLine)
	}
	return out
}

// summary says everything that changes, since many read nothing else.
func (d *difference) summary() string {
	if d.empty() {
		return "It changes no rule"
	}
	if slices.Equal(d.Hidden, []string{onlyComments}) {
		return "It changes no rule, only comments or layout"
	}
	var parts, sentences []string
	if slices.Contains(d.AddedRules, openToAll) {
		parts = append(parts, "lets everyone reach everything")
	}
	if n := len(d.AddedRules) + len(d.AddedSSHRules); n > 0 {
		parts = append(parts, "adds "+rules(n))
	}
	if n := len(d.RemovedRules) + len(d.RemovedSSHRules); n > 0 {
		parts = append(parts, "removes "+rules(n))
	}
	if len(d.AddedTests)+len(d.RemovedTests) > 0 {
		parts = append(parts, "changes the tests")
	}
	if last := len(parts) - 1; last > 0 {
		parts = []string{strings.Join(parts[:last], ", ") + " and " + parts[last]}
	}
	if len(parts) > 0 {
		sentences = append(sentences, "It "+parts[0])
	}
	if len(d.Hidden) > 0 {
		sentences = append(sentences, "What changes in these isn't shown: "+strings.Join(cutLines(d.Hidden), "; "))
	}
	if len(d.Names) > 0 {
		sentences = append(sentences, "Names that change: "+strings.Join(cutLines(d.Names), "; "))
	}
	return strings.Join(sentences, ". ")
}

func rules(n int) string {
	if n == 1 {
		return "1 rule"
	}
	return fmt.Sprintf("%d rules", n)
}

// warnings say what an accepted policy can still do wrong, the widest first.
func warnings(now, next *policy, d *difference) []string {
	var out []string
	add := func(when bool, text string) {
		if when {
			out = append(out, text)
		}
	}
	touched := func(section string) bool { return now.sections[section] != next.sections[section] }
	add(next.open(), "The file has no section acls, and then Tailscale lets everyone reach everything. To allow nothing, keep an empty section acls")
	add(next.unclear() && (!now.unclear() || len(next.Grants) == 0), unclearAccess)
	add(next.note() == noAccess, noAccess)
	add(touched("groups") || touched("hosts") || touched("ipsets"), "The change touches groups, hosts or IP sets, so rules that stay the same reach other people or machines")
	add(touched("tagowners"), "The change touches who may give devices a tag, and a tag brings the access of its rules")
	add(touched("autoapprovers"), "The change touches whose routes work without approval")
	add(touched("nodeattrs"), "The change touches node attributes, which can switch on features such as Funnel")
	add(touched("ssh"), "The change touches who may use SSH")
	add(len(d.RemovedTests) > 0, "The change removes tests, which could have caught a mistake")
	add(len(next.Tests) == 0, "The file has no tests, so Tailscale checked its form and not whether people keep the access they need")
	return out
}
