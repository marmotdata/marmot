package dbt

import (
	"cmp"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/rs/zerolog/log"
)

// semanticModel is a table as dbt's semantic layer sees it: measures to add up and dimensions to filter by.
type semanticModel struct {
	Name     string `json:"name"`
	Measures []struct {
		Name string `json:"name"`
		Agg  string `json:"agg"`
		Expr any    `json:"expr"`
		// NonAdditive is set on a measure such as a balance, which is taken at one day and not added up over days.
		NonAdditive any    `json:"non_additive_dimension"`
		Time        string `json:"agg_time_dimension"`
	} `json:"measures"`
	Defaults struct {
		Time string `json:"agg_time_dimension"`
	} `json:"defaults"`
	Dimensions []struct {
		Name string `json:"name"`
		Type string `json:"type"`
		Expr any    `json:"expr"`
	} `json:"dimensions"`
	Entities []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"entities"`
	PrimaryEntity string         `json:"primary_entity"`
	DependsOn     NodeDependency `json:"depends_on"`
}

// isAbout reports whether an entity is what a row of the table is, and not another table's it points to.
func (m semanticModel) isAbout(entity string) bool {
	if m.PrimaryEntity == entity {
		return true
	}
	for _, e := range m.Entities {
		if e.Name == entity {
			return e.Type != "foreign"
		}
	}
	return false
}

// metricInput is a metric or measure another metric is made of.
type metricInput struct {
	Name          string        `json:"name"`
	Alias         string        `json:"alias"`
	Filter        *metricFilter `json:"filter"`
	OffsetWindow  any           `json:"offset_window"`
	OffsetToGrain any           `json:"offset_to_grain"`
	timeSpine
}

// timeSpine is set on a metric that also counts the days it has no rows for.
type timeSpine struct {
	FillNulls any  `json:"fill_nulls_with"`
	Join      bool `json:"join_to_timespine"`
}

func (t timeSpine) isSet() bool { return t.FillNulls != nil || t.Join }

// metricFilter is one condition in dbt 1.6 and a list of them since.
type metricFilter struct {
	whereFilter
	Where []whereFilter `json:"where_filters"`
}

type whereFilter struct {
	Template string `json:"where_sql_template"`
}

func (f *metricFilter) conditions() []whereFilter {
	switch {
	case f == nil:
		return nil
	case f.Template != "":
		return append([]whereFilter{f.whereFilter}, f.Where...)
	}
	return f.Where
}

type metric struct {
	Name        string         `json:"name"`
	Label       string         `json:"label"`
	Description string         `json:"description"`
	Type        string         `json:"type"`
	Config      map[string]any `json:"config"`
	DependsOn   NodeDependency `json:"depends_on"`
	Filter      *metricFilter  `json:"filter"`
	TypeParams  struct {
		Measure     *metricInput  `json:"measure"`
		Numerator   *metricInput  `json:"numerator"`
		Denominator *metricInput  `json:"denominator"`
		Expr        any           `json:"expr"`
		Metrics     []metricInput `json:"metrics"`
		Private     bool          `json:"is_private"`
		timeSpine
		// Aggregation is where dbt 1.12 keeps a metric's own aggregation, without a measure.
		Aggregation *struct {
			Agg         string `json:"agg"`
			Expr        any    `json:"expr"`
			NonAdditive any    `json:"non_additive_dimension"`
			Time        string `json:"agg_time_dimension"`
		} `json:"metric_aggregation_params"`
	} `json:"type_params"`

	// These are the whole of a metric up to dbt 1.5.
	CalculationMethod string `json:"calculation_method"`
	Expression        string `json:"expression"`
	Timestamp         string `json:"timestamp"`
	Window            *struct {
		Count any `json:"count"`
	} `json:"window"`
	Filters []struct {
		Field    string `json:"field"`
		Operator string `json:"operator"`
		Value    string `json:"value"`
	} `json:"filters"`
}

// readMetrics adds to each table the metrics worked out from it. How one is worked out is told whole or not at all, and then the line says why, since half of it gives a wrong figure.
func (s *Source) readMetrics(at func(string) *tableFacts) {
	s.metrics = parseEach[metric]("metric", s.manifest.Metrics)
	s.semanticModels = parseEach[semanticModel]("semantic model", s.manifest.SemanticModels.V)

	told := map[string]string{}
	for _, id := range slices.Sorted(maps.Keys(s.manifest.Metrics)) {
		m, ok := s.metrics[id]
		if !ok {
			m = unread(id, s.manifest.Metrics[id])
			s.metrics[id] = m
			told[id] = "it could not be read"
		}
		if enabled, said := m.Config["enabled"].(bool); said && !enabled || m.TypeParams.Private {
			continue
		}
		tables, whole := s.tablesOfMetric(id)
		if len(tables) == 0 {
			log.Warn().Str("metric", m.Name).Msg("Leaving out a dbt metric that is made of no table")
			continue
		}
		line, why := oneLine(m.Name), s.leftOut(id, told)
		how, _ := s.expression(m)
		switch {
		case why != "":
		case !whole:
			why = "it is made of a model that is no table"
		case utf8.RuneCountInString(line+how) >= maxLineLength-len(" = "):
			why = "it is too long"
		default:
			line += " = " + how
		}
		if why != "" {
			line += " (how it is worked out is left out here: " + why + ")"
		}
		if about := cmp.Or(oneLine(m.Description), oneLine(m.Label)); about != "" {
			line += ": " + about
		}
		for _, mrn := range tables {
			at(mrn).metrics = append(at(mrn).metrics, cut(line))
		}
	}
}

// unread is what can be said of a metric in a form this plugin does not know: its name and what it is made of.
func unread(id string, raw json.RawMessage) metric {
	var known struct {
		DependsOn loose[NodeDependency] `json:"depends_on"`
	}
	_ = json.Unmarshal(raw, &known)
	return metric{Name: id[strings.LastIndex(id, ".")+1:], DependsOn: known.DependsOn.V}
}

// leftOut is why a metric can't be told whole, or empty when it can. One made of others needs each of those told too.
func (s *Source) leftOut(id string, told map[string]string) string {
	if why, done := told[id]; done {
		return why
	}
	told[id] = "it is made of itself"
	_, why := s.expression(s.metrics[id])
	for _, on := range s.metrics[id].DependsOn.Nodes {
		if other, ok := s.metrics[on]; ok && why == "" && (other.TypeParams.Private || s.leftOut(on, told) != "") {
			why = "it is made of " + oneLine(other.Name) + ", which is left out"
		}
	}
	told[id] = why
	return why
}

// tablesOfMetric is the MRNs of the tables a metric is made of, and whether those are all it is made of. For a model that is no table, such as an ephemeral one or one switched off, it goes on to what that is made of, so that somebody sees the metric.
func (s *Source) tablesOfMetric(id string) ([]string, bool) {
	whole, seen := true, map[string]bool{}
	var out []string
	for queue := []string{id}; len(queue) > 0; queue = queue[1:] {
		on := queue[0]
		if seen[on] {
			continue
		}
		seen[on] = true
		if mrn, ok := s.tableMRN(on); ok {
			if !slices.Contains(out, mrn) {
				out = append(out, mrn)
			}
		} else if m, ok := s.metrics[on]; ok {
			queue = append(queue, m.DependsOn.Nodes...)
		} else if m, ok := s.semanticModels[on]; ok {
			queue = append(queue, m.DependsOn.Nodes...)
		} else {
			whole = false
			if node, ok := s.lookupNode(on); ok {
				queue = append(queue, node.DependsOn.Nodes...)
			}
			for _, node := range s.disabled[on] {
				queue = append(queue, node.DependsOn.Nodes...)
			}
		}
	}
	return out, whole
}

// expression is how a metric is worked out, in the words of SQL, or why part of it can't be said.
func (s *Source) expression(m metric) (how, why string) {
	p := m.TypeParams
	time, filters := "", []*metricFilter{m.Filter}
	switch {
	case m.Window != nil && m.Window.Count != nil || m.Type == "cumulative":
		return "", "it adds up a window of time"
	case p.isSet() || p.Measure != nil && p.Measure.isSet():
		return "", "it also counts the days without a row"
	case m.CalculationMethod == "derived" || m.CalculationMethod == "expression":
		how = metricCall.ReplaceAllString(m.Expression, "$1")
	case m.CalculationMethod != "":
		how, time = aggregated(m.CalculationMethod, m.Expression), m.Timestamp
	case m.Type == "simple" && p.Aggregation != nil:
		if p.Aggregation.NonAdditive != nil {
			return "", "it is not added up over time"
		}
		how = aggregated(p.Aggregation.Agg, cmp.Or(text(p.Aggregation.Expr), text(p.Expr), m.Name))
		time = s.timeColumn(p.Aggregation.Time, m.DependsOn.Nodes)
	case m.Type == "simple" && p.Measure != nil:
		how, time = s.measure(p.Measure.Name, m.DependsOn.Nodes)
		filters = append(filters, p.Measure.Filter)
	case m.Type == "ratio" && plain(p.Numerator) && plain(p.Denominator):
		how = p.Numerator.Name + " / " + p.Denominator.Name
	case m.Type == "derived" && len(p.Metrics) > 0 && !slices.ContainsFunc(p.Metrics, func(i metricInput) bool { return !plain(&i) }):
		how = text(p.Expr)
	case m.Type == "ratio" || m.Type == "derived":
		return "", "a metric in it has a filter, another name or a shift in time"
	}
	if how = oneLine(how); how == "" {
		return "", "its aggregation takes more than its name to say"
	}

	var where []string
	for _, f := range m.Filters {
		where = append(where, oneLine(f.Field+" "+f.Operator+" "+f.Value))
	}
	for _, f := range filters {
		for _, w := range f.conditions() {
			condition, ok := s.condition(w.Template, m.DependsOn.Nodes)
			if !ok || condition == "" {
				return "", "its filter is on time, on another table or in a form of its own"
			}
			where = append(where, condition)
		}
	}
	if len(where) > 1 {
		how += " where (" + strings.Join(where, ") and (") + ")"
	} else if len(where) == 1 {
		how += " where " + where[0]
	}
	if time = oneLine(time); time != "" {
		how += ", dated by " + time
	}
	// On one line a comment would swallow what follows it.
	if slices.ContainsFunc([]string{"{{", "{%", "--", "/*", "//", "#"}, func(mark string) bool { return strings.Contains(how, mark) }) {
		return "", "it holds a template or a comment"
	}
	return how, ""
}

// timeColumn is the column a metric's rows are dated by, from the dimension named for it or else the semantic model's own.
func (s *Source) timeColumn(name string, nodes []string) string {
	for _, id := range nodes {
		m := s.semanticModels[id]
		named := cmp.Or(name, m.Defaults.Time)
		for _, d := range m.Dimensions {
			if d.Name == named {
				return cmp.Or(text(d.Expr), d.Name)
			}
		}
		if named != "" {
			return named
		}
	}
	return name
}

// plain reports whether an input is a metric as it is, without a filter, another name or a shift in time.
func plain(i *metricInput) bool {
	return i != nil && i.Name != "" && (i.Filter == nil || len(i.Filter.conditions()) == 0) && (i.Alias == "" || i.Alias == i.Name) && i.OffsetWindow == nil && i.OffsetToGrain == nil
}

// measure is a measure's aggregation and the column its rows are dated by, looked up in the semantic models a metric depends on.
func (s *Source) measure(name string, nodes []string) (how, time string) {
	for _, id := range nodes {
		for _, m := range s.semanticModels[id].Measures {
			if m.Name == name && m.NonAdditive == nil {
				return aggregated(m.Agg, cmp.Or(text(m.Expr), m.Name)), s.timeColumn(m.Time, []string{id})
			}
		}
	}
	return "", ""
}

// aggregated writes an aggregation in SQL, or nothing for one that takes more than its name to say, such as a percentile.
func aggregated(agg, of string) string {
	switch agg = strings.ToLower(agg); agg {
	case "sum", "min", "max", "count", "median":
		return agg + "(" + of + ")"
	case "average", "avg":
		return "avg(" + of + ")"
	case "count_distinct":
		return "count(distinct " + of + ")"
	case "sum_boolean":
		return "sum(case when " + of + " then 1 else 0 end)"
	}
	return ""
}

var (
	metricCall    = regexp.MustCompile(`\{\{\s*metric\(\s*['"]([\w.]+)['"]\s*\)\s*\}\}`)
	dimensionCall = regexp.MustCompile(`\{\{\s*Dimension\(\s*['"]([\w]+)['"]\s*,?\s*\)\s*\}\}`)
)

// condition is a filter with its dimensions written as the columns they stand for, or false when it names one of another table or one of time, which dbt cuts to a day or a month first.
func (s *Source) condition(template string, nodes []string) (string, bool) {
	ok := true
	out := dimensionCall.ReplaceAllStringFunc(template, func(call string) string {
		name, entity := dimensionCall.FindStringSubmatch(call)[1], ""
		if i := strings.LastIndex(name, "__"); i >= 0 {
			entity, name = name[:i], name[i+2:]
		}
		for _, id := range nodes {
			if entity != "" && !s.semanticModels[id].isAbout(entity) {
				continue
			}
			for _, d := range s.semanticModels[id].Dimensions {
				if d.Name != name || d.Type == "time" {
					continue
				}
				if expr := text(d.Expr); expr != "" && !plainColumn.MatchString(expr) {
					return "(" + expr + ")"
				}
				return cmp.Or(text(d.Expr), d.Name)
			}
		}
		ok = false
		return ""
	})
	return oneLine(out), ok && !strings.Contains(out, "{{")
}

// text is an expression, which YAML may have read as a number or a truth value.
func text(v any) string {
	switch x := v.(type) {
	case string:
		return oneLine(x)
	case float64, bool:
		return oneLine(strings.TrimSpace(jsonText(x)))
	}
	return ""
}
