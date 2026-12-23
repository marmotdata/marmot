package tailscale

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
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
	// maxEntries bounds each list of tailnet_health, so a large tailnet fits in one answer.
	maxEntries = 50
)

type deviceStatus struct {
	Name     string `json:"name"`
	State    string `json:"state"`
	LastSeen string `json:"last_seen,omitempty"`
	DeviceFields
	KeyDaysLeft *int     `json:"key_days_left,omitempty"`
	Problems    []string `json:"problems"`
	Reach       *reach   `json:"reach,omitempty"`
}

// reach answers whether the access policy lets one device reach another on a port.
type reach struct {
	From string `json:"from"`
	Port int    `json:"port"`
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
		switch out.Reach.Allowed {
		case "yes":
			summary += fmt.Sprintf(". The access policy lets %s reach it on port %d", other.short(), port)
		case "no":
			summary += fmt.Sprintf(". The access policy doesn't let %s reach it on port %d", other.short(), port)
		default:
			summary += fmt.Sprintf(". Marmot can't tell whether %s may reach it on port %d", other.short(), port)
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
		out = append(out, "routes wait for approval: "+strings.Join(w, ", "))
	}
	if d.UpdateAvailable {
		out = append(out, "Tailscale on it needs an update")
	}
	return out
}

// reach asks Tailscale to test the policy in force for everything the other device counts as: its owner or its tags, and its own address. One that passes is enough, since each rule only ever allows.
func (c *client) reach(ctx context.Context, from, to *device, port int) (*reach, error) {
	out := &reach{From: from.short(), Port: port, Allowed: "unknown"}
	if from.External {
		out.Notes = append(out.Notes, from.short()+" is shared in from another tailnet, and such a device can't start connections here")
		out.Allowed = "no"
		return out, nil
	}
	target := addressOf(to)
	if target == "" {
		out.Notes = append(out.Notes, to.short()+" has no Tailscale address")
		return out, nil
	}
	who := sorted(from.Tags)
	if len(who) == 0 && from.User != "" {
		who = []string{from.User}
	}
	denied := 0
	for i, source := range append(slices.Clone(who), addressOf(from)) {
		if source == "" {
			continue
		}
		body, err := json.Marshal([]map[string]any{{"src": source, "accept": []string{net.JoinHostPort(target, strconv.Itoa(port))}}})
		if err != nil {
			return nil, fmt.Errorf("encoding the test: %w", err)
		}
		v, err := c.validate(ctx, jsonType, body)
		if err != nil {
			if lacks := c.missing(err, scopePolicy, scopePosture); lacks != nil {
				out.Notes = append(out.Notes, lacking("who may reach what", lacks))
				return out, nil
			}
			return nil, err
		}
		switch {
		case v.passed():
			out.Allowed, out.TestedAs = "yes", []string{source}
		case v.drops():
			out.TestedAs = append(out.TestedAs, source)
			if i < len(who) {
				denied++
			}
			continue
		default:
			continue
		}
		break
	}
	if out.Allowed != "yes" && len(who) > 0 && denied == len(who) {
		out.Allowed = "no"
		p, _, err := c.policy(ctx)
		if err != nil {
			return nil, err
		}
		if p.hasPostures() {
			out.Allowed = "unknown"
			out.Notes = append(out.Notes, "Some rules also ask something of the device itself, such as its operating system, and this test can't meet those")
		}
	}
	if to.BlocksIncoming {
		out.Notes = append(out.Notes, to.short()+" is set to refuse every incoming connection, whatever the policy says")
	}
	return out, nil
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
	if len(e.Devices) < maxEntries {
		e.Devices = append(e.Devices, x)
	}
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
	Result  string   `json:"result"`
	Reasons []string `json:"reasons,omitempty"`
	*difference
	Warnings []string `json:"warnings,omitempty"`
}

func (c *client) checkPolicy(ctx context.Context, text string) (any, string, error) {
	next, err := parsePolicy([]byte(text))
	if err != nil {
		var where *syntaxError
		if !errors.As(err, &where) {
			return nil, "", err
		}
		return policyCheck{Result: "refused", Reasons: []string{where.Error()}}, "The policy can't be used: " + where.Error(), nil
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
	if !v.passed() {
		out.Result, out.Reasons = "refused", v.reasons(next)
	}
	out.Warnings = warnings(now, next, out.difference)
	if m, err := c.management(ctx); err == nil && m.Elsewhere {
		out.Warnings = append(out.Warnings, strings.TrimSpace("The policy file is kept outside Tailscale, so make the change there. "+m.Link))
	} else if err != nil && c.missing(err, scopePolicy) == nil {
		return nil, "", err
	}
	switch {
	case out.Result == "refused":
		return out, "Tailscale would refuse this policy: " + strings.Join(out.Reasons, "; "), nil
	case out.empty():
		return out, "Tailscale would accept this policy, and it changes no rule", nil
	}
	return out, fmt.Sprintf("Tailscale would accept this policy. It adds %s and removes %s, and nothing was changed", rules(len(out.AddedRules)+len(out.AddedSSHRules)), rules(len(out.RemovedRules)+len(out.RemovedSSHRules))), nil
}

func rules(n int) string {
	if n == 1 {
		return "1 rule"
	}
	return fmt.Sprintf("%d rules", n)
}

// warnings say what an accepted policy can still do wrong.
func warnings(now, next *policy, d *difference) []string {
	var out []string
	if len(next.Tests) == 0 {
		out = append(out, "The file has no tests, so Tailscale checked its form and not whether people keep the access they need")
	}
	if len(d.RemovedTests) > 0 {
		out = append(out, "The change removes tests, which could have caught a mistake")
	}
	if len(next.ACLs)+len(next.Grants) == 0 && len(now.ACLs)+len(now.Grants) > 0 {
		out = append(out, "The change removes every access rule, so no device could reach another")
	}
	for name, what := range map[string]string{"tagowners": "who may give devices a tag, and a tag brings the access of its rules", "autoapprovers": "whose routes work without approval", "ssh": "who may use SSH"} {
		if now.sections[name] != next.sections[name] {
			out = append(out, "The change touches "+what)
		}
	}
	slices.Sort(out)
	return out
}
