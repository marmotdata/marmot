package tailscale

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/tailscale/hujson"
)

// policy is what Marmot reads of a policy file: who may reach what. Comments and the settings of applications and nodes are where people leave secrets, so they are only compared and never shown.
type policy struct {
	ACLs          []rule              `json:"acls"`
	Grants        []rule              `json:"grants"`
	SSH           []rule              `json:"ssh"`
	Tests         []policyTest        `json:"tests"`
	SSHTests      []json.RawMessage   `json:"sshTests"`
	Groups        map[string][]string `json:"groups"`
	Hosts         map[string]string   `json:"hosts"`
	TagOwners     map[string][]string `json:"tagOwners"`
	IPSets        map[string][]string `json:"ipsets"`
	AutoApprovers struct {
		Routes   map[string][]string `json:"routes"`
		ExitNode []string            `json:"exitNode"`
		Services map[string][]string `json:"services"`
	} `json:"autoApprovers"`
	DefaultPosture []string `json:"defaultSrcPosture"`

	// sections holds each top-level section in one fixed form, to compare those that are not shown.
	sections map[string]string
}

// rule is an entry of acls, grants or ssh. users and ports are the older names of src and dst in acls.
type rule struct {
	Action  string                     `json:"action"`
	Src     []string                   `json:"src"`
	Dst     []string                   `json:"dst"`
	Users   []string                   `json:"users"`
	Ports   []string                   `json:"ports"`
	Proto   string                     `json:"proto"`
	IP      []string                   `json:"ip"`
	App     map[string]json.RawMessage `json:"app"`
	Posture []string                   `json:"srcPosture"`
	Via     []string                   `json:"via"`

	// exact is the whole rule in one fixed form.
	exact string
}

func (r *rule) UnmarshalJSON(data []byte) error {
	type plain rule
	if err := json.Unmarshal(data, (*plain)(r)); err != nil {
		return err
	}
	r.exact = fixed(data)
	return nil
}

type policyTest struct {
	Src    string   `json:"src"`
	User   string   `json:"user"`
	Proto  string   `json:"proto"`
	Accept []string `json:"accept"`
	Allow  []string `json:"allow"`
	Deny   []string `json:"deny"`
}

func (t *policyTest) from() string { return firstOf(t.Src, t.User) }

func (t *policyTest) line() string {
	var parts []string
	if to := slices.Concat(t.Accept, t.Allow); len(to) > 0 {
		parts = append(parts, "must reach "+list(to))
	}
	if len(t.Deny) > 0 {
		parts = append(parts, "must not reach "+list(t.Deny))
	}
	line := plain(t.from()) + " " + strings.Join(parts, " and ")
	if t.Proto != "" {
		line += " over " + plain(t.Proto)
	}
	return line
}

// syntaxError says where a policy file cannot be read, without quoting it.
type syntaxError struct{ where string }

func (e *syntaxError) Error() string { return "it is not a valid policy file" + e.where }

var place = regexp.MustCompile(`line (\d{1,7}), column (\d{1,7})`)

// placeIn takes only the line and column out of an error.
func placeIn(text string) string {
	if m := place.FindStringSubmatch(text); m != nil {
		return fmt.Sprintf(" at line %s, column %s", m[1], m[2])
	}
	return ""
}

// parsePolicy reads JSON with comments, which is how Tailscale keeps the file.
func parsePolicy(text []byte) (*policy, error) {
	data, err := hujson.Standardize(slices.Clone(text))
	if err != nil {
		return nil, &syntaxError{placeIn(err.Error())}
	}
	var p policy
	var sections map[string]json.RawMessage
	if json.Unmarshal(data, &sections) != nil || sections == nil {
		return nil, &syntaxError{": it must be one object in braces"}
	}
	if err := json.Unmarshal(data, &p); err != nil {
		var kind *json.UnmarshalTypeError
		if errors.As(err, &kind) && known[strings.ToLower(strings.Split(kind.Field, ".")[0])] != "" {
			return nil, &syntaxError{": the section " + known[strings.ToLower(strings.Split(kind.Field, ".")[0])] + " has a value of the wrong kind"}
		}
		return nil, &syntaxError{": a section has a value of the wrong kind"}
	}
	p.sections = map[string]string{}
	for name, value := range sections {
		p.sections[strings.ToLower(name)] = fixed(value)
	}
	return &p, nil
}

// known maps the lower-case name of each section Tailscale documents to its usual form. The name of any other is not shown.
var known = func() map[string]string {
	out := map[string]string{}
	for _, name := range []string{"acls", "grants", "ssh", "tests", "sshTests", "groups", "hosts", "tagOwners", "ipsets", "autoApprovers", "nodeAttrs", "postures", "defaultSrcPosture", "derpMap", "disableIPv4", "oneCGNATRoute", "randomizeClientPort", "externalTailnets", "attrConfig"} {
		out[strings.ToLower(name)] = name
	}
	return out
}()

// fixed writes JSON without spaces and with sorted keys, so two texts that mean the same are equal.
func fixed(data []byte) string {
	var v any
	if json.Unmarshal(data, &v) != nil {
		return string(data)
	}
	out, err := json.Marshal(v)
	if err != nil {
		return string(data)
	}
	return string(out)
}

// anyKey finds a Tailscale key, which belongs nowhere in a policy file.
var anyKey = regexp.MustCompile(`tskey-[A-Za-z0-9_-]+`)

func plain(text string) string { return anyKey.ReplaceAllString(text, "(a key)") }

func list(texts []string) string { return plain(strings.Join(texts, ", ")) }

// line is a network rule in words.
func (r *rule) line() string {
	from, to := slices.Concat(r.Src, r.Users), slices.Concat(r.Dst, r.Ports)
	var what string
	switch {
	case len(r.IP) > 0:
		what = fmt.Sprintf("%s can reach %s on %s", list(from), list(to), list(r.IP))
	case len(r.App) > 0:
		what = fmt.Sprintf("%s can use %s on %s", list(from), list(slices.Sorted(maps.Keys(r.App))), list(to))
	default:
		what = fmt.Sprintf("%s can reach %s", list(from), list(to))
	}
	if len(r.IP) > 0 && len(r.App) > 0 {
		what += " and use " + list(slices.Sorted(maps.Keys(r.App)))
	}
	if r.Proto != "" {
		what += " over " + plain(r.Proto)
	}
	if len(r.Via) > 0 {
		what += " through " + list(r.Via)
	}
	return what + r.condition()
}

func (r *rule) condition() string {
	if len(r.Posture) == 0 {
		return ""
	}
	return " if the device meets " + list(r.Posture)
}

// sshLine is an SSH rule in words. Its users are the accounts on the machine.
func (r *rule) sshLine() string {
	what := fmt.Sprintf("%s can use SSH to %s as %s", list(r.Src), list(r.Dst), list(r.Users))
	if r.Action == "check" {
		what += " after signing in again"
	}
	return what + r.condition()
}

// described pairs each rule in words with its exact form.
type described struct{ line, exact string }

func (p *policy) network() []described {
	var out []described
	for _, r := range slices.Concat(p.ACLs, p.Grants) {
		out = append(out, described{r.line(), r.exact})
	}
	return out
}

func (p *policy) ssh() []described {
	var out []described
	for _, r := range p.SSH {
		out = append(out, described{r.sshLine(), r.exact})
	}
	return out
}

func (p *policy) tests() []described {
	var out []described
	for _, t := range p.Tests {
		out = append(out, described{line: t.line()})
	}
	return out
}

func lines(all []described) []string {
	out := []string{}
	for _, d := range all {
		out = append(out, d.line)
	}
	return out
}

func (p *policy) hosts() []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(p.Hosts)) {
		out = append(out, plain(name+" is "+p.Hosts[name]))
	}
	return out
}

// hasPostures reports whether some rule also asks something of the device, which a plain test of who may reach what does not meet.
func (p *policy) hasPostures() bool {
	return len(p.DefaultPosture) > 0 || slices.ContainsFunc(slices.Concat(p.ACLs, p.Grants), func(r rule) bool { return len(r.Posture) > 0 })
}

// difference is what a proposed policy file changes.
type difference struct {
	AddedRules      []string `json:"added_rules,omitempty"`
	RemovedRules    []string `json:"removed_rules,omitempty"`
	AddedSSHRules   []string `json:"added_ssh_rules,omitempty"`
	RemovedSSHRules []string `json:"removed_ssh_rules,omitempty"`
	AddedTests      []string `json:"added_tests,omitempty"`
	RemovedTests    []string `json:"removed_tests,omitempty"`
	// Names are the changes to groups, hosts and other names that rules use.
	Names []string `json:"changed_names,omitempty"`
	// Hidden says where something changed whose value is not shown.
	Hidden []string `json:"changed_without_details,omitempty"`
}

func (d *difference) empty() bool {
	return len(d.AddedRules)+len(d.RemovedRules)+len(d.AddedSSHRules)+len(d.RemovedSSHRules)+len(d.AddedTests)+len(d.RemovedTests)+len(d.Names)+len(d.Hidden) == 0
}

func compare(now, next *policy) *difference {
	d := &difference{}
	var changed []string
	d.AddedRules, d.RemovedRules, changed = compareLines(now.network(), next.network())
	d.Hidden = append(d.Hidden, prefixed("other settings of the rule: ", changed)...)
	d.AddedSSHRules, d.RemovedSSHRules, changed = compareLines(now.ssh(), next.ssh())
	d.Hidden = append(d.Hidden, prefixed("other settings of the SSH rule: ", changed)...)
	d.AddedTests, d.RemovedTests, _ = compareLines(now.tests(), next.tests())

	for _, s := range []struct {
		what      string
		now, next map[string][]string
	}{
		{"", now.Groups, next.Groups},
		{"host ", single(now.Hosts), single(next.Hosts)},
		{"owners of ", now.TagOwners, next.TagOwners},
		{"", now.IPSets, next.IPSets},
		{"who may offer the route ", now.AutoApprovers.Routes, next.AutoApprovers.Routes},
		{"who may offer ", map[string][]string{"an exit node": now.AutoApprovers.ExitNode}, map[string][]string{"an exit node": next.AutoApprovers.ExitNode}},
		{"who may offer the service ", now.AutoApprovers.Services, next.AutoApprovers.Services},
	} {
		d.Names = append(d.Names, compareNames(s.what, s.now, s.next)...)
	}

	unnamed := false
	for _, name := range slices.Sorted(maps.Keys(merged(now.sections, next.sections))) {
		if now.sections[name] == next.sections[name] {
			continue
		}
		switch usual := known[name]; usual {
		case "":
			unnamed = true
		case "acls", "grants", "ssh", "groups", "hosts", "tagOwners", "ipsets", "autoApprovers":
		case "tests":
			if len(d.AddedTests)+len(d.RemovedTests) == 0 {
				d.Hidden = append(d.Hidden, "the section tests")
			}
		default:
			d.Hidden = append(d.Hidden, "the section "+usual)
		}
	}
	if unnamed {
		d.Hidden = append(d.Hidden, "a section this plugin doesn't know")
	}
	return d
}

func merged(a, b map[string]string) map[string]string {
	out := maps.Clone(a)
	maps.Copy(out, b)
	return out
}

func single(m map[string]string) map[string][]string {
	out := map[string][]string{}
	for k, v := range m {
		out[k] = []string{v}
	}
	return out
}

func prefixed(prefix string, texts []string) []string {
	var out []string
	for _, t := range texts {
		out = append(out, prefix+t)
	}
	return out
}

// compareLines returns the lines only in next, those only in now, and those in both whose exact form differs.
func compareLines(now, next []described) (added, removed, changed []string) {
	forms := func(all []described) map[string][]string {
		out := map[string][]string{}
		for _, d := range all {
			out[d.line] = append(out[d.line], d.exact)
		}
		return out
	}
	before, after := forms(now), forms(next)
	for _, line := range slices.Sorted(maps.Keys(after)) {
		if before[line] == nil {
			added = append(added, line)
		}
	}
	for _, line := range slices.Sorted(maps.Keys(before)) {
		if after[line] == nil {
			removed = append(removed, line)
			continue
		}
		slices.Sort(before[line])
		slices.Sort(after[line])
		if !slices.Equal(slices.Compact(before[line]), slices.Compact(after[line])) {
			changed = append(changed, line)
		}
	}
	return added, removed, changed
}

func compareNames(what string, now, next map[string][]string) []string {
	keys := map[string]bool{}
	for _, m := range []map[string][]string{now, next} {
		for k := range m {
			keys[k] = true
		}
	}
	var out []string
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		before, had := now[k]
		after, has := next[k]
		var parts []string
		if gained := without(after, before); len(gained) > 0 {
			parts = append(parts, "added "+list(gained))
		}
		if lost := without(before, after); len(lost) > 0 {
			parts = append(parts, "removed "+list(lost))
		}
		switch {
		case !has:
			parts = []string{"removed, was " + firstOf(list(before), "empty")}
		case !had:
			parts = []string{"new, " + firstOf(list(after), "empty")}
		}
		if len(parts) > 0 {
			out = append(out, what+plain(k)+": "+strings.Join(parts, ", "))
		}
	}
	return out
}

func without(all, some []string) []string {
	var out []string
	for _, a := range all {
		if !slices.Contains(some, a) && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

func firstOf(texts ...string) string {
	for _, t := range texts {
		if t != "" {
			return t
		}
	}
	return ""
}

// selectors are the users, groups, tags, hosts and addresses a policy names in its rules and tests.
func (p *policy) selectors() map[string]bool {
	out := map[string]bool{}
	for _, r := range slices.Concat(p.ACLs, p.Grants, p.SSH) {
		for _, s := range slices.Concat(r.Src, r.Users, r.Dst, r.Ports) {
			out[s] = true
			if i := strings.LastIndex(s, ":"); i > 0 {
				out[s[:i]] = true
			}
		}
	}
	for _, t := range p.Tests {
		out[t.from()] = true
		for _, s := range slices.Concat(t.Accept, t.Allow, t.Deny) {
			out[s] = true
			if i := strings.LastIndex(s, ":"); i > 0 {
				out[s[:i]] = true
			}
		}
	}
	return out
}

var (
	wrongReach  = regexp.MustCompile(`address "([^"]+)": want: (Accept|Drop), got: (Accept|Drop)`)
	unknownName = regexp.MustCompile(`unknown user or host: "([^"]+)"`)
)

// reasons turns Tailscale's answer into sentences of Marmot's own. It repeats only names the policy uses in its rules and tests, since the rest of the text can quote anything in the file.
func (v *verdict) reasons(p *policy) []string {
	var out []string
	names := p.selectors()
	show := func(name, otherwise string) string {
		if names[name] {
			return plain(name)
		}
		return otherwise
	}
	where := placeIn(v.Message)
	if where != "" {
		out = append(out, "Tailscale can't accept the file"+where)
	}
	for _, d := range v.Data {
		who := show(d.User, "someone")
		for _, text := range d.Errors {
			if m := wrongReach.FindStringSubmatch(text); m != nil {
				switch m[2] {
				case "Accept":
					out = append(out, fmt.Sprintf("a test says %s must reach %s, and it can't", who, show(m[1], "something")))
				default:
					out = append(out, fmt.Sprintf("a test says %s must not reach %s, and it can", who, show(m[1], "something")))
				}
			} else if m := unknownName.FindStringSubmatch(text); m != nil {
				out = append(out, fmt.Sprintf("a test of %s names %s, which Tailscale doesn't know as a user or host", who, show(m[1], "something")))
			} else {
				out = append(out, fmt.Sprintf("a test of %s fails for another reason", who)+placeIn(text))
			}
		}
	}
	if len(out) == 0 {
		out = append(out, "Tailscale gives a reason that Marmot doesn't know. Paste the file into the editor on the Access controls page of the admin console to see it, without saving")
	}
	slices.Sort(out)
	return slices.Compact(out)
}
