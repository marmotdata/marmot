package dbt

import (
	"cmp"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// semanticModel is a table as dbt's semantic layer sees it: measures to add up and dimensions to filter by.
type semanticModel struct {
	Name     string `json:"name"`
	Measures []struct {
		Name string `json:"name"`
		Agg  string `json:"agg"`
		Expr any    `json:"expr"`
		// NonAdditive is set on a measure such as a balance, which is taken at one day and not added up over days.
		NonAdditive any `json:"non_additive_dimension"`
	} `json:"measures"`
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
}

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
		// Aggregation is where dbt 1.12 keeps a metric's own aggregation, without a measure.
		Aggregation *struct {
			Agg         string `json:"agg"`
			Expr        any    `json:"expr"`
			NonAdditive any    `json:"non_additive_dimension"`
		} `json:"metric_aggregation_params"`
	} `json:"type_params"`

	// These are the whole of a metric up to dbt 1.5.
	CalculationMethod string `json:"calculation_method"`
	Expression        string `json:"expression"`
	Window            *struct {
		Count any `json:"count"`
	} `json:"window"`
	Filters []struct {
		Field    string `json:"field"`
		Operator string `json:"operator"`
		Value    string `json:"value"`
	} `json:"filters"`
}

// readMetrics adds to each table the metrics worked out from it, each with how it is worked out where that can be said in one line.
func (s *Source) readMetrics(at func(string) *tableFacts) {
	s.metrics = parseEach[metric]("metric", s.manifest.Metrics)
	s.semanticModels = parseEach[semanticModel]("semantic model", s.manifest.SemanticModels.V)

	for _, id := range slices.Sorted(maps.Keys(s.metrics)) {
		m := s.metrics[id]
		if enabled, said := m.Config["enabled"].(bool); said && !enabled || m.TypeParams.Private {
			continue
		}
		line := oneLine(m.Name)
		// An expression that takes the whole line would be cut, and half of one gives a wrong figure.
		if how := s.expression(m); how != "" && utf8.RuneCountInString(line+how) < maxLineLength-len(" = ") {
			line += " = " + how
		}
		if about := cmp.Or(oneLine(m.Description), oneLine(m.Label)); about != "" {
			line += ": " + about
		}
		for _, mrn := range s.tablesBehind([]string{id}) {
			at(mrn).metrics = append(at(mrn).metrics, cut(line))
		}
	}
}

// expression is how a metric is worked out, in the words of SQL, or empty when part of it can't be said.
func (s *Source) expression(m metric) string {
	p := m.TypeParams
	how, filters := "", []*metricFilter{m.Filter}
	switch {
	case m.Window != nil && m.Window.Count != nil:
		// It adds up the last days only.
	case m.CalculationMethod == "derived" || m.CalculationMethod == "expression":
		how = metricCall.ReplaceAllString(m.Expression, "$1")
	case m.CalculationMethod != "":
		how = aggregated(m.CalculationMethod, m.Expression)
	case m.Type == "simple" && p.Aggregation != nil && p.Aggregation.NonAdditive == nil:
		how = aggregated(p.Aggregation.Agg, cmp.Or(text(p.Aggregation.Expr), text(p.Expr), m.Name))
	case m.Type == "simple" && p.Measure != nil:
		how = s.measure(p.Measure.Name, m.DependsOn.Nodes)
		filters = append(filters, p.Measure.Filter)
	case m.Type == "ratio" && plain(p.Numerator) && plain(p.Denominator):
		how = p.Numerator.Name + " / " + p.Denominator.Name
	case m.Type == "derived" && !slices.ContainsFunc(p.Metrics, func(i metricInput) bool { return !plain(&i) }):
		how = text(p.Expr)
	}
	if how = oneLine(how); how == "" {
		return ""
	}

	var where []string
	for _, f := range m.Filters {
		where = append(where, oneLine(f.Field+" "+f.Operator+" "+f.Value))
	}
	for _, f := range filters {
		for _, w := range f.conditions() {
			condition, ok := s.condition(w.Template, m.DependsOn.Nodes)
			if !ok {
				return ""
			}
			where = append(where, condition)
		}
	}
	if len(where) > 1 {
		how += " where (" + strings.Join(where, ") and (") + ")"
	} else if len(where) == 1 {
		how += " where " + where[0]
	}
	// On one line a comment would swallow what follows it.
	if slices.ContainsFunc([]string{"{{", "{%", "--", "/*", "//", "#"}, func(mark string) bool { return strings.Contains(how, mark) }) {
		return ""
	}
	return how
}

// plain reports whether an input is a metric as it is, without a filter, another name or a shift in time.
func plain(i *metricInput) bool {
	return i != nil && i.Name != "" && (i.Filter == nil || len(i.Filter.conditions()) == 0) && (i.Alias == "" || i.Alias == i.Name) && i.OffsetWindow == nil && i.OffsetToGrain == nil
}

// measure is a measure's aggregation, looked up in the semantic models a metric depends on.
func (s *Source) measure(name string, nodes []string) string {
	for _, id := range nodes {
		for _, m := range s.semanticModels[id].Measures {
			if m.Name == name && m.NonAdditive == nil {
				return aggregated(m.Agg, cmp.Or(text(m.Expr), m.Name))
			}
		}
	}
	return ""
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
	dimensionCall = regexp.MustCompile(`\{\{\s*Dimension\(\s*['"]([\w]+)['"][^)]*\)\s*\}\}`)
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
