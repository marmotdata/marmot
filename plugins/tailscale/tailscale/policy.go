package tailscale

import (
	"bytes"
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

	// text is the file as it came, kept only to notice that nothing but comments changed.
	text string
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

func (t *policyTest) UnmarshalJSON(data []byte) error {
	type plain policyTest
	if err := json.Unmarshal(data, (*plain)(t)); err != nil {
		return err
	}
	t.exact = fixed(data)
	return nil
}

type policyTest struct {
	Src    string   `json:"src"`
	User   string   `json:"user"`
	Proto  string   `json:"proto"`
	Accept []string `json:"accept"`
	Allow  []string `json:"allow"`
	Deny   []string `json:"deny"`

	exact string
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

// syntaxError says where a file is not JSON with comments, without quoting it.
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
	p := policy{text: string(text)}
	if p.sections, err = sectionsOf(data); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &p); err != nil {
		var kind *json.UnmarshalTypeError
		if errors.As(err, &kind) {
			if section := known[strings.ToLower(strings.Split(kind.Field, ".")[0])]; section != "" {
				return nil, &syntaxError{": the section " + section + " has a value of the wrong kind"}
			}
		}
		return nil, &syntaxError{": a section has a value of the wrong kind"}
	}
	return &p, nil
}

// sectionsOf returns each top-level section in one fixed form, by its name in lower case.
func sectionsOf(data []byte) (map[string]string, error) {
	in := json.NewDecoder(bytes.NewReader(data))
	if start, err := in.Token(); err != nil || start != json.Delim('{') {
		return nil, &syntaxError{": it must be one object in braces"}
	}
	out := map[string]string{}
	for in.More() {
		key, err := in.Token()
		if err != nil {
			return nil, &syntaxError{}
		}
		var value json.RawMessage
		if err := in.Decode(&value); err != nil {
			return nil, &syntaxError{}
		}
		name := strings.ToLower(fmt.Sprint(key))
		if _, twice := out[name]; twice {
			return nil, &syntaxError{": " + strings.TrimSpace("the section "+known[name]) + " is written twice, so it isn't clear which one counts"}
		}
		out[name] = fixed(value)
	}
	return out, nil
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
	in := json.NewDecoder(bytes.NewReader(data))
	// A number keeps every digit, or a change in the last ones would go unseen.
	in.UseNumber()
	if in.Decode(&v) != nil {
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

// openToAll is the rule Tailscale applies to a file without the section acls. It doesn't hold beside grants, since the admin console replaces acls with equivalent grants.
const openToAll = "everyone can reach everything, because the policy file has no section acls"

func (p *policy) has(section string) bool {
	return p.sections[section] != "" && p.sections[section] != "null"
}

func (p *policy) open() bool { return !p.has("acls") && !p.has("grants") }

// unclear reports a file with an empty list of grants and no acls. Grants deny what they do not name, and no acls and no grants allow everything, but Tailscale documents nothing for this one.
func (p *policy) unclear() bool { return !p.has("acls") && p.has("grants") && len(p.Grants) == 0 }

const (
	unclearAccess = "The policy file has an empty list of grants and no section acls. Tailscale's documentation doesn't say whether that allows everything or nothing. To allow nothing, keep an empty section acls"
	noAccess      = "The policy file has no access rule, so no device could reach another"
)

// note says what the list of rules alone doesn't.
func (p *policy) note() string {
	switch {
	case p.unclear():
		return unclearAccess
	case p.has("acls") && len(p.ACLs)+len(p.Grants) == 0:
		return noAccess
	}
	return ""
}

func (p *policy) network() []described {
	var out []described
	if p.open() {
		out = append(out, described{line: openToAll})
	}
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
		out = append(out, described{t.line(), t.exact})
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
	lines := func(what string, now, next []described) (added, removed []string, any bool) {
		added, removed, changed := compareLines(now, next)
		d.Hidden = append(d.Hidden, prefixed("other settings of the "+what+": ", changed)...)
		return added, removed, len(added)+len(removed)+len(changed) > 0
	}
	var entries, ssh, tests bool
	d.AddedRules, d.RemovedRules, entries = lines("rule", now.network(), next.network())
	d.AddedSSHRules, d.RemovedSSHRules, ssh = lines("SSH rule", now.ssh(), next.ssh())
	d.AddedTests, d.RemovedTests, tests = lines("test", now.tests(), next.tests())

	// An empty section acls and a missing one hold the same rules and mean the opposite.
	rules := entries && now.has("acls") == next.has("acls") || slices.Contains(slices.Concat(d.AddedRules, d.RemovedRules), openToAll)
	listed := map[string]bool{"acls": rules, "grants": rules, "ssh": ssh, "tests": tests}
	for _, s := range []struct {
		section, what string
		now, next     map[string][]string
	}{
		{"groups", "", now.Groups, next.Groups},
		{"hosts", "host ", single(now.Hosts), single(next.Hosts)},
		{"tagowners", "owners of ", now.TagOwners, next.TagOwners},
		{"ipsets", "", now.IPSets, next.IPSets},
		{"autoapprovers", "who may offer the route ", now.AutoApprovers.Routes, next.AutoApprovers.Routes},
		{"autoapprovers", "who may offer ", map[string][]string{"an exit node": now.AutoApprovers.ExitNode}, map[string][]string{"an exit node": next.AutoApprovers.ExitNode}},
		{"autoapprovers", "who may offer the service ", now.AutoApprovers.Services, next.AutoApprovers.Services},
	} {
		if names := compareNames(s.what, s.now, s.next); len(names) > 0 {
			d.Names = append(d.Names, names...)
			listed[s.section] = true
		}
	}

	// Whatever differs and was not listed is named, so that no change goes unseen.
	unknown := false
	for _, name := range slices.Sorted(maps.Keys(merged(now.sections, next.sections))) {
		if now.sections[name] == next.sections[name] || listed[name] && (name != "autoapprovers" || others(now.sections[name]) == others(next.sections[name])) {
			continue
		}
		if known[name] == "" {
			unknown = true
			continue
		}
		d.Hidden = append(d.Hidden, "the section "+known[name])
	}
	if unknown {
		d.Hidden = append(d.Hidden, "a section this plugin doesn't know")
	}
	if d.empty() && now.text != next.text {
		d.Hidden = append(d.Hidden, onlyComments)
	}
	return d
}

const onlyComments = "comments or layout, and nothing else"

// others is what a section autoApprovers holds beside the parts that are listed.
func others(section string) string {
	var all map[string]json.RawMessage
	if json.Unmarshal([]byte(section), &all) != nil {
		return section
	}
	maps.DeleteFunc(all, func(key string, _ json.RawMessage) bool {
		return slices.Contains([]string{"routes", "exitnode", "services"}, strings.ToLower(key))
	})
	if len(all) == 0 {
		return ""
	}
	out, _ := json.Marshal(all)
	return string(out)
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
		// An IP set is worked out entry by entry, so order and repeats matter.
		if !slices.Equal(shared(before, after), shared(after, before)) {
			parts = append(parts, "the order of its entries changed, or one is repeated")
		}
		switch {
		case !has && !had:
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

// shared keeps the entries of all that are also in other, repeats included.
func shared(all, other []string) []string {
	return slices.DeleteFunc(slices.Clone(all), func(a string) bool { return !slices.Contains(other, a) })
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

// shower returns a function that shows a name only when the policy uses it in its rules and tests.
func (p *policy) shower() func(name, otherwise string) string {
	names := p.selectors()
	return func(name, otherwise string) string {
		if names[name] {
			return plain(name)
		}
		return otherwise
	}
}

// remarks turns Tailscale's warnings about a policy it accepts into sentences of Marmot's own.
func (v *verdict) remarks(p *policy) []string {
	var out []string
	show := p.shower()
	for _, d := range v.Data {
		for _, text := range d.Warnings {
			if strings.Contains(text, "not syncing from SCIM") {
				out = append(out, fmt.Sprintf("Tailscale ignores %s in the rules, because the group isn't synced from your identity provider", show(d.User, "a group")))
			} else {
				out = append(out, fmt.Sprintf("Tailscale warns about %s in words Marmot doesn't know. %s", show(d.User, "something in the file"), seeEditor))
			}
		}
	}
	if len(out) == 0 && v.Message == onlyWarnings {
		out = append(out, "Tailscale has a warning. "+seeEditor)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

const seeEditor = "Paste the file into the editor on the Access controls page of the admin console to see it, without saving"

// reasons turns Tailscale's answer into sentences of Marmot's own. It repeats only names the policy uses in its rules and tests, since the rest of the text can quote anything in the file.
func (v *verdict) reasons(p *policy) []string {
	var out []string
	show := p.shower()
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
		out = append(out, "Tailscale gives a reason that Marmot doesn't know. "+seeEditor)
	}
	slices.Sort(out)
	return slices.Compact(out)
}
