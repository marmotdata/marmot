package alation

import (
	"slices"
	"sort"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Lineage comes from Alation's dataflows, whose paths list the objects each dataflow reads and writes as segments: sources, then dataflows, then targets, possibly repeated. With include_processes each dataflow is a Process asset, with a FEEDS edge from every source to it and a PRODUCES edge from it to every target; without, or for a path with no dataflow, every source FEEDS every target. Column paths add column lineage on a DEPENDS_ON edge between the tables, with the dataflow as the edge's job. Objects are found by their Alation key: a table imported in this run by its own key, any other table of a data source in scope from its key's levels, and a BI report by <server_id>.bi_report.<external_id>. Files, directories and external objects are not catalogued, so their edges are dropped.

type edgeKey struct{ source, target, kind string }

type edgeSet struct {
	edges map[edgeKey]*pluginsdk.LineageEdge
}

func (s *edgeSet) add(source, target, kind string) *pluginsdk.LineageEdge {
	k := edgeKey{source, target, kind}
	if e, ok := s.edges[k]; ok {
		return e
	}
	e := &pluginsdk.LineageEdge{Source: source, Target: target, Type: kind}
	s.edges[k] = e
	return e
}

type columnRef struct{ table, name string }

// segment is one resolved segment of a path.
type segment struct {
	tables  []string
	columns []columnRef
	flows   []string
}

func (c *collector) buildLineage() {
	flows := map[string]dataflow{}
	for _, f := range c.flows {
		if f.ExternalID != "" {
			flows[f.ExternalID] = f
		}
	}
	set := &edgeSet{edges: map[edgeKey]*pluginsdk.LineageEdge{}}

	for _, path := range c.paths {
		var prev *segment
		var between []string
		for _, raw := range path {
			seg := c.resolveSegment(raw, flows)
			if len(seg.flows) > 0 && len(seg.tables) == 0 {
				between = append(between, seg.flows...)
				continue
			}
			if prev != nil {
				c.connect(set, prev, &seg, between, flows)
			}
			prev, between = &seg, nil
		}
	}

	keys := make([]edgeKey, 0, len(set.edges))
	for k := range set.edges {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.source != b.source {
			return a.source < b.source
		}
		if a.target != b.target {
			return a.target < b.target
		}
		return a.kind < b.kind
	})
	for _, k := range keys {
		c.lineage = append(c.lineage, *set.edges[k])
	}
}

// resolveSegment maps a segment's objects to MRNs, leaving out what cannot be named.
func (c *collector) resolveSegment(objs []lineageObject, flows map[string]dataflow) segment {
	var seg segment
	addTable := func(m string) {
		if !slices.Contains(seg.tables, m) {
			seg.tables = append(seg.tables, m)
		}
	}
	for _, o := range objs {
		switch strings.ToLower(o.OType) {
		case "dataflow":
			if o.Key != "" && !slices.Contains(seg.flows, o.Key) {
				seg.flows = append(seg.flows, o.Key)
			}
		case "table":
			if m, ok := c.tableMRN(o.Key); ok {
				addTable(m)
			}
		case "column", "attribute":
			i := strings.LastIndex(o.Key, ".")
			if i <= 0 {
				continue
			}
			if m, ok := c.tableMRN(o.Key[:i]); ok {
				addTable(m)
				seg.columns = append(seg.columns, columnRef{m, o.Key[i+1:]})
			}
		case "bi_report":
			if m, ok := c.biByKey[o.Key]; ok {
				addTable(m)
			}
		}
	}
	return seg
}

// tableMRN finds the MRN of a table by its Alation key: one imported in this run, or else one of a data source in scope whose technology Marmot has a plugin for, named from the key's levels, <ds_id>.[<db>.]<schema>.<table>.
func (c *collector) tableMRN(key string) (string, bool) {
	if m, ok := c.tableByKey[strings.ToLower(key)]; ok {
		return m, true
	}
	dsPart, rest, ok := strings.Cut(key, ".")
	if !ok {
		return "", false
	}
	dsID, err := strconv.Atoi(dsPart)
	if err != nil {
		return "", false
	}
	for _, s := range c.sources {
		if s.ds.ID != dsID || !s.known {
			continue
		}
		i := strings.LastIndex(rest, ".")
		if i <= 0 {
			return "", false
		}
		p := s.tablePlacement(tableObject{DSID: dsID, Key: key, SchemaName: rest[:i], Name: rest[i+1:]})
		if !p.native {
			return "", false
		}
		return c.zoned(p.mrn, true, s), true
	}
	return "", false
}

// connect draws the edges from one data segment to the next through the dataflows between them.
func (c *collector) connect(set *edgeSet, from, to *segment, flowKeys []string, flows map[string]dataflow) {
	if len(from.tables) == 0 || len(to.tables) == 0 {
		return
	}
	job := ""
	if c.cfg.IncludeProcesses && len(flowKeys) > 0 {
		var procs []string
		for _, k := range flowKeys {
			procs = append(procs, c.process(k, flows))
		}
		job = procs[0]
		for _, in := range from.tables {
			for _, p := range procs {
				set.add(in, p, "FEEDS")
			}
		}
		for _, p := range procs {
			for _, out := range to.tables {
				set.add(p, out, "PRODUCES")
			}
		}
	} else {
		for _, in := range from.tables {
			for _, out := range to.tables {
				if in != out {
					set.add(in, out, "FEEDS")
				}
			}
		}
	}

	// Column lineage: every target column is computed from the source columns of the path, grouped by their table.
	if len(from.columns) == 0 || len(to.columns) == 0 {
		return
	}
	bySource := map[string][]string{}
	var order []string
	for _, col := range from.columns {
		if _, ok := bySource[col.table]; !ok {
			order = append(order, col.table)
		}
		if !slices.Contains(bySource[col.table], col.name) {
			bySource[col.table] = append(bySource[col.table], col.name)
		}
	}
	for _, out := range to.columns {
		for _, src := range order {
			if src == out.table {
				continue
			}
			e := set.add(src, out.table, "DEPENDS_ON")
			if e.JobMRN == "" {
				e.JobMRN = job
			}
			addColumnEdge(e, pluginsdk.ColumnEdge{FromColumns: bySource[src], ToColumn: out.name})
		}
	}
}

// process sends the Process asset of a dataflow, once, and returns its MRN. A dataflow the listing did not describe is still named by its external ID.
func (c *collector) process(externalID string, flows map[string]dataflow) string {
	id := c.cfg.AssetMRN("Process", providerAlation, externalID)
	if c.sent[id] {
		return id
	}
	f := flows[externalID]
	fid := int(f.ID)
	flags, tags := c.trust(objectKey{OType: "dataflow", OID: fid})
	meta := map[string]any{"alation": fields("id", fid, "otype", "dataflow", "external_id", externalID, "group_name", oneLine(f.GroupName), "trust_flags", flags)}
	a := newAsset(firstNonEmpty(oneLine(f.Title), externalID), id, "Process", providerAlation, meta)
	a.Tags = tags
	setDescription(&a, f.Description)
	if q := strings.TrimSpace(f.Content); q != "" && !embedsSecret(q) {
		q = capText(q, maxQuery)
		a.Query = &q
	}
	c.add(a)
	return id
}

// addColumnEdge adds a column edge, merging it into one that already produces the same column.
func addColumnEdge(e *pluginsdk.LineageEdge, ce pluginsdk.ColumnEdge) {
	for i := range e.ColumnLineage {
		if e.ColumnLineage[i].ToColumn == ce.ToColumn {
			for _, f := range ce.FromColumns {
				if !slices.Contains(e.ColumnLineage[i].FromColumns, f) {
					e.ColumnLineage[i].FromColumns = append(e.ColumnLineage[i].FromColumns, f)
				}
			}
			return
		}
	}
	e.ColumnLineage = append(e.ColumnLineage, ce)
}
