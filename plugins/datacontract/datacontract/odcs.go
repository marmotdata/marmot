package datacontract

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// contract is the part of an Open Data Contract Standard v3 document the plugin reads. Field names follow the published schema.
type contract struct {
	APIVersion               string          `json:"apiVersion"`
	Kind                     string          `json:"kind"`
	ID                       string          `json:"id"`
	Name                     string          `json:"name"`
	Version                  string          `json:"version"`
	Status                   string          `json:"status"`
	Domain                   string          `json:"domain"`
	Tenant                   string          `json:"tenant"`
	DataProduct              string          `json:"dataProduct"`
	Description              *description    `json:"description"`
	Tags                     []string        `json:"tags"`
	Servers                  []server        `json:"servers"`
	Schema                   []schemaObject  `json:"schema"`
	Team                     json.RawMessage `json:"team"`
	Support                  []supportItem   `json:"support"`
	SLAProperties            []slaProperty   `json:"slaProperties"`
	AuthoritativeDefinitions []authDef       `json:"authoritativeDefinitions"`
}

type description struct {
	Purpose     string `json:"purpose"`
	Usage       string `json:"usage"`
	Limitations string `json:"limitations"`
}

type schemaObject struct {
	Name                       string           `json:"name"`
	PhysicalName               string           `json:"physicalName"`
	PhysicalType               string           `json:"physicalType"`
	BusinessName               string           `json:"businessName"`
	Description                string           `json:"description"`
	DataGranularityDescription string           `json:"dataGranularityDescription"`
	Tags                       []string         `json:"tags"`
	Properties                 []schemaProperty `json:"properties"`
	Quality                    []qualityRule    `json:"quality"`
}

type schemaProperty struct {
	Name                string           `json:"name"`
	PhysicalName        string           `json:"physicalName"`
	PhysicalType        string           `json:"physicalType"`
	LogicalType         string           `json:"logicalType"`
	BusinessName        string           `json:"businessName"`
	Description         string           `json:"description"`
	Required            bool             `json:"required"`
	Unique              bool             `json:"unique"`
	PrimaryKey          bool             `json:"primaryKey"`
	Classification      string           `json:"classification"`
	CriticalDataElement bool             `json:"criticalDataElement"`
	Properties          []schemaProperty `json:"properties"`
	Quality             []qualityRule    `json:"quality"`
}

type qualityRule struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Type        string `json:"type"`
	Metric      string `json:"metric"`
	Rule        string `json:"rule"`
	Dimension   string `json:"dimension"`
	Severity    string `json:"severity"`
}

type supportItem struct {
	Channel string `json:"channel"`
	URL     string `json:"url"`
}

type slaProperty struct {
	Property string `json:"property"`
	Value    any    `json:"value"`
	Unit     string `json:"unit"`
	Element  string `json:"element"`
}

type authDef struct {
	URL  string `json:"url"`
	Type string `json:"type"`
}

type teamMember struct {
	Username string `json:"username"`
	Name     string `json:"name"`
	Role     string `json:"role"`
	DateOut  string `json:"dateOut"`
}

// team is a contract's or product's team: the v3.1+ object with members, or the bare member list v3.0 used.
type team struct {
	Name    string       `json:"name"`
	Members []teamMember `json:"members"`
}

func parseTeam(raw json.RawMessage) team {
	var t team
	trimmed := strings.TrimSpace(string(raw))
	switch {
	case strings.HasPrefix(trimmed, "["):
		_ = json.Unmarshal(raw, &t.Members)
	case strings.HasPrefix(trimmed, "{"):
		_ = json.Unmarshal(raw, &t)
	}
	return t
}

// current is the team's members who have not left it.
func (t team) current() []teamMember {
	var out []teamMember
	for _, m := range t.Members {
		if m.DateOut == "" {
			out = append(out, m)
		}
	}
	return out
}

// owners is who owns the data: the team by name, or else its members whose role says owner, or else all its members.
func (t team) owners() []string {
	if name := strings.TrimSpace(t.Name); name != "" {
		return []string{name}
	}
	var owners, all []string
	for _, m := range t.current() {
		who := m.displayName()
		if who == "" {
			continue
		}
		all = append(all, who)
		if strings.Contains(strings.ToLower(m.Role), "owner") {
			owners = append(owners, who)
		}
	}
	if len(owners) > 0 {
		return owners
	}
	return all
}

func (t team) memberList() []string {
	var out []string
	for _, m := range t.current() {
		who := m.displayName()
		if who == "" {
			continue
		}
		if m.Role != "" {
			who += " (" + m.Role + ")"
		}
		out = append(out, who)
	}
	return out
}

func (m teamMember) displayName() string {
	if n := strings.TrimSpace(m.Name); n != "" {
		return n
	}
	return strings.TrimSpace(m.Username)
}

// objectName is the name a schema object has in its system: its physical name, or else its name.
func (o schemaObject) objectName() string {
	if n := strings.TrimSpace(o.PhysicalName); n != "" {
		return n
	}
	return strings.TrimSpace(o.Name)
}

func (p schemaProperty) columnName() string {
	if n := strings.TrimSpace(p.PhysicalName); n != "" {
		return n
	}
	return strings.TrimSpace(p.Name)
}

// sla is the contract's service level properties by property name, with value and unit; a property given for several elements lists each.
func (c *contract) sla() map[string]string {
	if len(c.SLAProperties) == 0 {
		return nil
	}
	out := map[string]string{}
	for _, p := range c.SLAProperties {
		key := strings.TrimSpace(p.Property)
		if key == "" {
			continue
		}
		v := strings.TrimSpace(fmt.Sprint(formatValue(p.Value)))
		if p.Unit != "" {
			v += " " + p.Unit
		}
		if p.Element != "" {
			v += " (" + p.Element + ")"
		}
		if prev, ok := out[key]; ok {
			v = prev + "; " + v
		}
		out[key] = v
	}
	return out
}

func formatValue(v any) any {
	if f, ok := v.(float64); ok && f == float64(int64(f)) {
		return int64(f)
	}
	return v
}

// rules lists an object's quality rules and its properties', each prefixed with what it checks.
func (o schemaObject) rules() []string {
	var out []string
	name := o.Name
	for _, r := range o.Quality {
		out = append(out, name+": "+r.summary())
	}
	var walk func(prefix string, props []schemaProperty)
	walk = func(prefix string, props []schemaProperty) {
		for _, p := range props {
			path := prefix + "." + p.Name
			for _, r := range p.Quality {
				out = append(out, path+": "+r.summary())
			}
			walk(path, p.Properties)
		}
	}
	walk(name, o.Properties)
	return out
}

// summary says what a quality rule checks in a few words: its name, or its metric or rule, or its type and description.
func (r qualityRule) summary() string {
	what := firstNonEmpty(r.Name, r.Metric, r.Rule, r.Description, r.Type)
	var extra []string
	for _, e := range []string{r.Dimension, r.Severity} {
		if e != "" {
			extra = append(extra, e)
		}
	}
	if len(extra) > 0 {
		what += " (" + strings.Join(extra, ", ") + ")"
	}
	return what
}

// columns lists an object's properties as schema columns, nested properties named by their path.
func (o schemaObject) columns() []column {
	var out []column
	var walk func(prefix string, props []schemaProperty)
	walk = func(prefix string, props []schemaProperty) {
		for _, p := range props {
			name := p.columnName()
			if name == "" {
				continue
			}
			if prefix != "" {
				name = prefix + "." + name
			}
			c := column{
				BusinessName:   p.BusinessName,
				LogicalType:    p.LogicalType,
				Classification: p.Classification,
				Critical:       p.CriticalDataElement,
				Unique:         p.Unique,
			}
			c.Name = name
			c.DataType = firstNonEmpty(p.PhysicalType, p.LogicalType, "unknown")
			c.Nullable = !p.Required && !p.PrimaryKey
			c.PrimaryKey = p.PrimaryKey
			c.Description = p.Description
			out = append(out, c)
			walk(name, p.Properties)
		}
	}
	walk("", o.Properties)
	return out
}

func supportList(items []supportItem) []string {
	var out []string
	for _, s := range items {
		entry := strings.TrimSpace(s.Channel)
		if s.URL != "" {
			entry += ": " + s.URL
		}
		if entry != "" {
			out = append(out, entry)
		}
	}
	return out
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// mergeTags joins tag lists without repeats, in a stable order.
func mergeTags(lists ...[]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range lists {
		for _, t := range l {
			t = strings.TrimSpace(t)
			if t != "" && !seen[t] {
				seen[t] = true
				out = append(out, t)
			}
		}
	}
	sort.Strings(out)
	return out
}
