package marquez

import (
	"regexp"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The columnLineage facet on an output says which input columns each of its columns came from. This file reads it the way Marmot's OpenLineage endpoint does in internal/core/lineage/openlineage_columns.go, so the column mappings on an imported edge are the ones the endpoint would store.

// ColumnEdge is one column mapping, as the SDK carries it.
type ColumnEdge = pluginsdk.ColumnEdge

type datasetKey struct{ namespace, name string }

// columnSources is, for one input dataset, the mapping onto each output column.
type columnSources map[string]*ColumnEdge

// unresolvedColumn matches the internal binding references, such as #[4.0], that duck_lineage sends as output column names when it could not work out the column's name.
var unresolvedColumn = regexp.MustCompile(`^#\[\d+(\.\d+)*\]$`)

// columnMappings reads an output's columnLineage facet into the column mappings from each input dataset. An output column the producer could not name is skipped. Columns missing from the output's schema facet are kept, since producers such as dbt describe only the columns that are documented.
func columnMappings(out *Dataset) map[datasetKey]columnSources {
	cl := facetMap(out.Facets, "columnLineage")
	fields, _ := cl["fields"].(map[string]interface{})
	if len(fields) == 0 {
		return nil
	}

	result := map[datasetKey]columnSources{}
	for outCol, raw := range fields {
		if unresolvedColumn.MatchString(outCol) {
			continue
		}
		spec, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		// Before facet 1-2-0 the transformation was described once per output column.
		legacyType, _ := spec["transformationType"].(string)
		legacyDesc, _ := spec["transformationDescription"].(string)
		list, _ := spec["inputFields"].([]interface{})
		for _, item := range list {
			f, ok := item.(map[string]interface{})
			if !ok {
				continue
			}
			ns, _ := f["namespace"].(string)
			ns = addressName(ns)
			name, _ := f["name"].(string)
			field, _ := f["field"].(string)
			if ns == "" || name == "" || field == "" {
				continue
			}
			k := datasetKey{ns, name}
			if result[k] == nil {
				result[k] = columnSources{}
			}
			edge := result[k][outCol]
			if edge == nil {
				edge = &ColumnEdge{ToColumn: outCol}
				result[k][outCol] = edge
			}
			if !contains(edge.FromColumns, field) {
				edge.FromColumns = append(edge.FromColumns, field)
			}
			for _, t := range transformationLabels(f, legacyType, legacyDesc) {
				edge.Transform = appendLabel(edge.Transform, t)
			}
		}
	}
	return result
}

// transformationLabels describes how an input field became the output column: the subtype of each transformation, or its type when it has none, with its description and a note when the value is masked. A plain copy, IDENTITY or a bare DIRECT, is no transformation and gets no label, so only columns that really changed are marked as transformed. Producers on facets before 1-2-0 describe it once per output column instead.
func transformationLabels(field map[string]interface{}, legacyType, legacyDesc string) []string {
	var out []string
	list, _ := field["transformations"].([]interface{})
	for _, item := range list {
		t, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		label, _ := t["subtype"].(string)
		if label == "" {
			label, _ = t["type"].(string)
		}
		desc, _ := t["description"].(string)
		masked, _ := t["masking"].(bool)
		if isPlainCopy(label) && desc == "" && !masked {
			continue
		}
		label = strings.TrimSpace(label + " " + desc)
		if masked {
			label = strings.TrimSpace(label + " (masked)")
		}
		if label != "" {
			out = append(out, label)
		}
	}
	if len(list) == 0 && !(isPlainCopy(legacyType) && legacyDesc == "") {
		if label := strings.TrimSpace(legacyType + " " + legacyDesc); label != "" {
			out = append(out, label)
		}
	}
	return out
}

// isPlainCopy reports whether a transformation name says the value was carried over unchanged.
func isPlainCopy(label string) bool {
	return strings.EqualFold(label, "IDENTITY") || strings.EqualFold(label, "DIRECT")
}

func appendLabel(existing, label string) string {
	if existing == "" {
		return label
	}
	for _, part := range strings.Split(existing, ", ") {
		if part == label {
			return existing
		}
	}
	return existing + ", " + label
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// edges lists the column mappings in output column order, so the stored edge is the same whichever order the facet's map was read in.
func (c columnSources) edges() []ColumnEdge {
	names := make([]string, 0, len(c))
	for n := range c {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]ColumnEdge, 0, len(names))
	for _, n := range names {
		e := *c[n]
		sort.Strings(e.FromColumns)
		out = append(out, e)
	}
	return out
}
