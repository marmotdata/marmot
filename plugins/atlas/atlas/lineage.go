package atlas

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Lineage comes from Atlas's Process entities, which list the datasets they read as inputs and write as outputs. With include_processes each process is an asset, with a FEEDS edge from every input to it and a PRODUCES edge from it to every output; without, every input has a DEPENDS_ON edge to every output. Column lineage, from hive_column_lineage entities or the columnMapping attribute Purview's processes carry, rides on a DEPENDS_ON edge from the input dataset to the output dataset, with the process as the edge's job.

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

func (c *collector) buildLineage() {
	set := &edgeSet{edges: map[edgeKey]*pluginsdk.LineageEdge{}}

	var processes, columnLineages []*entity
	for _, e := range c.entities {
		if !e.isProcess() || e.deleted() || e.str("qualifiedName") == "" && !e.isColumnLineage() {
			continue
		}
		if e.isColumnLineage() {
			columnLineages = append(columnLineages, e)
		} else {
			processes = append(processes, e)
		}
	}
	byQN := func(list []*entity) {
		sort.Slice(list, func(i, j int) bool {
			a, b := list[i].str("qualifiedName"), list[j].str("qualifiedName")
			if a != b {
				return a < b
			}
			return list[i].GUID < list[j].GUID
		})
	}
	byQN(processes)
	byQN(columnLineages)

	for _, p := range processes {
		ins, inQN := c.datasets(p.refs("inputs"))
		outs, outQN := c.datasets(p.refs("outputs"))
		if len(ins) == 0 && len(outs) == 0 {
			continue
		}
		job := ""
		if c.cfg.IncludeProcesses {
			pl, id := c.placeEntity(p)
			if !c.sent[id] {
				c.assets = append(c.assets, c.newAsset(p, pl, id))
				c.sent[id] = true
			}
			c.assetByGUID[p.GUID] = id
			job = id
			for _, in := range ins {
				set.add(in, id, "FEEDS")
			}
			for _, out := range outs {
				set.add(id, out, "PRODUCES")
			}
		} else {
			for _, in := range ins {
				for _, out := range outs {
					if in != out {
						set.add(in, out, "DEPENDS_ON")
					}
				}
			}
		}
		c.columnMapping(set, p, job, inQN, outQN)
	}

	for _, cl := range columnLineages {
		job := ""
		if c.cfg.IncludeProcesses {
			for _, q := range cl.refs("query") {
				job = c.assetByGUID[q.GUID]
			}
		}
		from := map[string][]string{}
		var order []string
		for _, r := range cl.refs("inputs") {
			ref, ok := c.columnRef(r)
			if !ok {
				continue
			}
			if _, seen := from[ref.table]; !seen {
				order = append(order, ref.table)
			}
			if !slices.Contains(from[ref.table], ref.name) {
				from[ref.table] = append(from[ref.table], ref.name)
			}
		}
		for _, r := range cl.refs("outputs") {
			to, ok := c.columnRef(r)
			if !ok {
				continue
			}
			for _, table := range order {
				if table == to.table {
					continue
				}
				e := set.add(table, to.table, "DEPENDS_ON")
				if e.JobMRN == "" {
					e.JobMRN = job
				}
				addColumnEdge(e, pluginsdk.ColumnEdge{FromColumns: from[table], ToColumn: to.name, Transform: cl.str("expression")})
			}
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

// datasets resolves a process's inputs or outputs to MRNs, leaving out columns, and returns them with the MRN of each qualifiedName, which Purview's column mappings refer to datasets by.
func (c *collector) datasets(refs []objectID) ([]string, map[string]string) {
	var out []string
	byQN := map[string]string{}
	for _, r := range refs {
		if isColumnType(r.TypeName) {
			continue
		}
		m, ok := c.placeRef(r)
		if !ok {
			continue
		}
		if !slices.Contains(out, m) {
			out = append(out, m)
		}
		qn := r.qualifiedName()
		if e := c.entities[r.GUID]; qn == "" && e != nil {
			qn = e.str("qualifiedName")
		}
		if qn != "" {
			byQN[qn] = m
		}
	}
	return out, byQN
}

// columnRef finds the table and name of a column: from the table it was read with, from the column entity's table relationship, or from a Hive column's qualifiedName, db.table.column@cluster.
func (c *collector) columnRef(r objectID) (columnRef, bool) {
	if ref, ok := c.columnOf[r.GUID]; ok {
		return ref, true
	}
	if e := c.entities[r.GUID]; e != nil {
		for _, t := range e.refs("table") {
			if m, ok := c.placeRef(t); ok && e.str("name") != "" {
				return columnRef{m, e.str("name")}, true
			}
		}
	}
	qn := r.qualifiedName()
	if e := c.entities[r.GUID]; qn == "" && e != nil {
		qn = e.str("qualifiedName")
	}
	if strings.EqualFold(r.TypeName, "hive_column") {
		name, cluster := splitCluster(qn)
		if i := strings.LastIndex(name, "."); i > 0 {
			table := name[:i]
			if cluster != "" {
				table += "@" + cluster
			}
			return columnRef{c.finalMRN(place(c.cfg.Flavor, "hive_table", table, nil, nil)), name[i+1:]}, true
		}
	}
	return columnRef{}, false
}

// columnMapping reads the columnMapping attribute of a Purview process: a JSON list of dataset pairs by qualifiedName, each with its column pairs.
func (c *collector) columnMapping(set *edgeSet, p *entity, job string, inQN, outQN map[string]string) {
	raw := p.str("columnMapping")
	if raw == "" {
		return
	}
	var mappings []struct {
		DatasetMapping struct {
			Source string `json:"Source"`
			Sink   string `json:"Sink"`
		} `json:"DatasetMapping"`
		ColumnMapping []struct {
			Source string `json:"Source"`
			Sink   string `json:"Sink"`
		} `json:"ColumnMapping"`
	}
	if json.Unmarshal([]byte(raw), &mappings) != nil {
		return
	}
	for _, dm := range mappings {
		source, ok1 := inQN[dm.DatasetMapping.Source]
		sink, ok2 := outQN[dm.DatasetMapping.Sink]
		if !ok1 || !ok2 || source == sink {
			continue
		}
		bySink := map[string][]string{}
		var sinks []string
		for _, cm := range dm.ColumnMapping {
			if cm.Source == "" || cm.Sink == "" {
				continue
			}
			if _, seen := bySink[cm.Sink]; !seen {
				sinks = append(sinks, cm.Sink)
			}
			if !slices.Contains(bySink[cm.Sink], cm.Source) {
				bySink[cm.Sink] = append(bySink[cm.Sink], cm.Source)
			}
		}
		if len(sinks) == 0 {
			continue
		}
		e := set.add(source, sink, "DEPENDS_ON")
		if e.JobMRN == "" {
			e.JobMRN = job
		}
		for _, s := range sinks {
			addColumnEdge(e, pluginsdk.ColumnEdge{FromColumns: bySink[s], ToColumn: s})
		}
	}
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
