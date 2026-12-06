package markdown

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// This file mirrors the kinds in Marmot's internal/core/knowledge/kinds.go.
// The plugin SDK carries no knowledge types, so the plugin keeps its own
// copy to check what a file declares before it reaches Marmot: an entry
// whose fields Marmot would refuse is reported now, by file, rather than
// silently dropped later. Keep it in step with the server's list.

type fieldType string

const (
	fieldText     fieldType = "text"
	fieldLongText fieldType = "long_text"
	fieldDate     fieldType = "date"
	fieldSelect   fieldType = "select"
	fieldURL      fieldType = "url"
	fieldList     fieldType = "list"
	fieldTable    fieldType = "table"
)

// The server's limits, so a value is refused here exactly when Marmot would
// refuse it.
const (
	maxText     = 500
	maxLongText = 20000
	maxListLen  = 100
	maxRows     = 200
	dateLayout  = "2006-01-02"
)

type field struct {
	key          string
	typ          fieldType
	required     bool
	requiredWhen []string
	maxRows      int
	options      []string
	columns      []field
}

type kindStatus struct {
	value string
	label string
}

type kind struct {
	id            string
	assetType     string
	statuses      []kindStatus
	defaultStatus string
	fields        []field
}

var lifecycle = []kindStatus{
	{"draft", "Draft"}, {"in_review", "In review"}, {"active", "Active"},
	{"superseded", "Superseded"}, {"retired", "Retired"},
}

var kinds = []kind{
	{id: "policy", assetType: "Policy", statuses: lifecycle, defaultStatus: "active", fields: []field{
		{key: "audience", typ: fieldText},
		{key: "approver", typ: fieldText},
		{key: "approved_at", typ: fieldDate},
		{key: "exceptions_contact", typ: fieldText},
	}},
	{id: "decision", assetType: "Decision", defaultStatus: "accepted", statuses: []kindStatus{
		{"proposed", "Proposed"}, {"accepted", "Accepted"}, {"rejected", "Rejected"},
		{"superseded", "Superseded"}, {"deprecated", "Deprecated"},
	}, fields: []field{
		{key: "decided_at", typ: fieldDate, requiredWhen: []string{"accepted", "rejected"}},
		{key: "deciders", typ: fieldList},
	}},
	{id: "runbook", assetType: "Runbook", statuses: lifecycle, defaultStatus: "active", fields: []field{
		{key: "triggers", typ: fieldList},
		{key: "escalation_contact", typ: fieldText},
	}},
	{id: "incident", assetType: "Incident", defaultStatus: "active", statuses: []kindStatus{
		{"draft", "Draft"}, {"in_review", "In review"}, {"active", "Published"},
		{"superseded", "Superseded"}, {"retired", "Retired"},
	}, fields: []field{
		{key: "started_at", typ: fieldDate, requiredWhen: []string{"active"}},
		{key: "resolved_at", typ: fieldDate},
		{key: "severity", typ: fieldSelect, options: []string{"sev1", "sev2", "sev3", "sev4"}},
		{key: "incident_url", typ: fieldURL},
		{key: "follow_ups", typ: fieldTable, maxRows: 20, columns: []field{
			{key: "action", typ: fieldText},
			{key: "owner", typ: fieldText},
			{key: "status", typ: fieldSelect, options: []string{"open", "done", "wont_do"}},
			{key: "url", typ: fieldURL},
		}},
	}},
	{id: "guide", assetType: "Guide", statuses: lifecycle, defaultStatus: "active", fields: []field{
		{key: "audience", typ: fieldText},
	}},
	{id: "reference", assetType: "Reference", statuses: lifecycle, defaultStatus: "active", fields: []field{
		{key: "url", typ: fieldURL, required: true},
		{key: "location", typ: fieldSelect, options: []string{"confluence", "google-drive", "notion", "sharepoint", "github", "vendor", "website", "other"}},
		{key: "access", typ: fieldText},
	}},
	{id: "fact", assetType: "Fact", statuses: lifecycle, defaultStatus: "active", fields: []field{
		{key: "question", typ: fieldText},
		{key: "as_of", typ: fieldDate},
		{key: "sources", typ: fieldTable, maxRows: 10, columns: []field{
			{key: "url", typ: fieldURL},
			{key: "label", typ: fieldText},
		}},
	}},
	{id: "brand-voice", assetType: "Brand Voice", statuses: lifecycle, defaultStatus: "active", fields: []field{
		{key: "traits", typ: fieldTable, maxRows: 6, columns: []field{
			{key: "trait", typ: fieldText},
			{key: "not", typ: fieldText},
		}},
		{key: "samples", typ: fieldTable, maxRows: 10, columns: []field{
			{key: "audience", typ: fieldText},
			{key: "text", typ: fieldLongText},
		}},
	}},
	{id: "writing-style", assetType: "Writing Style", statuses: lifecycle, defaultStatus: "active", fields: []field{
		{key: "locale", typ: fieldSelect, options: []string{"en-GB", "en-US", "en-AU", "en-CA", "other"}},
		{key: "base_guide", typ: fieldText},
		{key: "terms", typ: fieldTable, columns: []field{
			{key: "term", typ: fieldText},
			{key: "guidance", typ: fieldSelect, options: []string{"preferred", "avoid", "caution"}},
			{key: "replacement", typ: fieldText},
			{key: "note", typ: fieldText},
		}},
	}},
	{id: "design-system", assetType: "Design System", statuses: lifecycle, defaultStatus: "active", fields: []field{
		{key: "sources", typ: fieldTable, required: true, columns: []field{
			{key: "kind", typ: fieldSelect, options: []string{"storybook", "figma", "tokens", "repository", "package", "docs", "mcp", "other"}},
			{key: "url", typ: fieldURL},
			{key: "label", typ: fieldText},
		}},
		{key: "version", typ: fieldText},
		{key: "platforms", typ: fieldList},
		{key: "themes", typ: fieldList},
	}},
}

// kindIDs lists every kind's id, for config validation and messages.
func kindIDs() []string {
	out := make([]string, len(kinds))
	for i, k := range kinds {
		out[i] = k.id
	}
	return out
}

// kindOf finds a kind by its id or asset type, forgiving case, spaces and
// underscores, so "Brand Voice", "brand_voice" and "brand-voice" all name
// the same kind, as a person writing frontmatter by hand would expect.
func kindOf(name string) (kind, bool) {
	norm := normaliseKindName(name)
	for _, k := range kinds {
		if norm == k.id || norm == normaliseKindName(k.assetType) {
			return k, true
		}
	}
	return kind{}, false
}

func normaliseKindName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.NewReplacer(" ", "-", "_", "-").Replace(s)
}

// statusOf matches a status by value or label, ignoring case, so an incident
// written as "Published" is the server's "active".
func (k kind) statusOf(s string) (string, bool) {
	s = strings.TrimSpace(s)
	for _, st := range k.statuses {
		if strings.EqualFold(s, st.value) || strings.EqualFold(s, st.label) || normaliseKindName(s) == strings.ReplaceAll(st.value, "_", "-") {
			return st.value, true
		}
	}
	return "", false
}

func (k kind) statusValues() []string {
	out := make([]string, len(k.statuses))
	for i, st := range k.statuses {
		out[i] = st.value
	}
	return out
}

func (k kind) field(key string) (field, bool) {
	for _, f := range k.fields {
		if f.key == key {
			return f, true
		}
	}
	return field{}, false
}

// cleanFields checks a file's details against its kind as Marmot's
// cleanFields does. A value Marmot would refuse is dropped and described in
// problems, so one bad detail does not cost the whole entry.
func (k kind) cleanFields(statusValue string, in map[string]any) (map[string]any, []string) {
	out := map[string]any{}
	var problems []string
	keys := make([]string, 0, len(in))
	for key := range in {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		f, ok := k.field(key)
		if !ok {
			problems = append(problems, fmt.Sprintf("a %s has no detail %q", k.id, key))
			continue
		}
		v, err := cleanValue(f, in[key])
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		if v != nil {
			out[key] = v
		}
	}
	for _, f := range k.fields {
		if _, ok := out[f.key]; ok {
			continue
		}
		if f.required {
			problems = append(problems, fmt.Sprintf("a %s needs %s", k.id, f.key))
		} else if slices.Contains(f.requiredWhen, statusValue) {
			problems = append(problems, fmt.Sprintf("a %s needs %s once it is %s", k.id, f.key, statusValue))
		}
	}
	return out, problems
}

// cleanValue returns nil for an empty value.
func cleanValue(f field, v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	switch f.typ {
	case fieldText, fieldLongText, fieldDate, fieldSelect, fieldURL:
		s, ok := scalarString(v)
		if !ok {
			return nil, fmt.Errorf("%s must be text", f.key)
		}
		return cleanScalar(f, s)
	case fieldList:
		items := listOf(v)
		if items == nil {
			return nil, fmt.Errorf("%s must be a list of text", f.key)
		}
		if len(items) > maxListLen {
			return nil, fmt.Errorf("%s can hold at most %d items", f.key, maxListLen)
		}
		var out []any
		for _, item := range items {
			s, ok := scalarString(item)
			if !ok {
				return nil, fmt.Errorf("%s must be a list of text", f.key)
			}
			if s = strings.TrimSpace(s); s == "" {
				continue
			}
			if utf8.RuneCountInString(s) > maxText {
				return nil, fmt.Errorf("each item of %s must be at most %d characters", f.key, maxText)
			}
			out = append(out, s)
		}
		if len(out) == 0 {
			return nil, nil
		}
		return out, nil
	case fieldTable:
		rows, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("%s must be a list of rows", f.key)
		}
		limit := maxRows
		if f.maxRows > 0 {
			limit = f.maxRows
		}
		if len(rows) > limit {
			return nil, fmt.Errorf("%s can hold at most %d rows", f.key, limit)
		}
		var out []any
		for _, r := range rows {
			row, ok := r.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("each row of %s must be a mapping", f.key)
			}
			cleaned := map[string]any{}
			for key := range row {
				if !slices.ContainsFunc(f.columns, func(c field) bool { return c.key == key }) {
					return nil, fmt.Errorf("%s has no column %q", f.key, key)
				}
			}
			for _, c := range f.columns {
				if row[c.key] == nil {
					continue
				}
				s, ok := scalarString(row[c.key])
				if !ok {
					return nil, fmt.Errorf("%s in %s must be text", c.key, f.key)
				}
				cell, err := cleanScalar(c, s)
				if err != nil {
					return nil, err
				}
				if cell != nil {
					cleaned[c.key] = cell
				}
			}
			if len(cleaned) > 0 {
				out = append(out, cleaned)
			}
		}
		if len(out) == 0 {
			return nil, nil
		}
		return out, nil
	}
	return nil, fmt.Errorf("%s has an unknown type", f.key)
}

func cleanScalar(f field, s string) (any, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	limit := maxText
	if f.typ == fieldLongText {
		limit = maxLongText
	}
	if utf8.RuneCountInString(s) > limit {
		return nil, fmt.Errorf("%s must be at most %d characters", f.key, limit)
	}
	switch f.typ {
	case fieldDate:
		d, ok := normaliseDate(s)
		if !ok {
			return nil, fmt.Errorf("%s must be a date written as YYYY-MM-DD", f.key)
		}
		return d, nil
	case fieldURL:
		u, err := url.Parse(s)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("%s must be a link starting with http:// or https://", f.key)
		}
	case fieldSelect:
		if !slices.Contains(f.options, s) {
			return nil, fmt.Errorf("%s must be one of %s", f.key, strings.Join(f.options, ", "))
		}
	}
	return s, nil
}

// normaliseDate accepts a date, or a timestamp whose date part is taken, as
// YAML parsers differ on whether an unquoted 2026-04-02 is a string or a
// time.
func normaliseDate(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if len(s) > len(dateLayout) && (s[len(dateLayout)] == 'T' || s[len(dateLayout)] == ' ') {
		s = s[:len(dateLayout)]
	}
	if _, err := time.Parse(dateLayout, s); err != nil {
		return "", false
	}
	return s, true
}

// scalarString renders the scalars YAML can produce as text, so a version
// written as 4.2 or a year written as 2026 is not refused for being a
// number.
func scalarString(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case time.Time:
		return x.UTC().Format(dateLayout), true
	case int, int64, uint64, float64, bool:
		return fmt.Sprint(x), true
	}
	return "", false
}

// listOf accepts a list, or a single scalar as a one-item list, since
// "owners: team:Billing" is as natural to write as a list.
func listOf(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case nil:
		return nil
	}
	if _, ok := scalarString(v); ok {
		return []any{v}
	}
	return nil
}
