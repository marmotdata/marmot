package atlan

import (
	"slices"
	"sort"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Lineage comes from Atlan's Process entities, which list the assets they read as inputs and write as outputs. With include_processes each process is an asset, with a FEEDS edge from every input to it and a PRODUCES edge from it to every output; without, every input has a DEPENDS_ON edge to every output. Column lineage, from the ColumnProcess entities of a process, rides on a DEPENDS_ON edge from the input asset to the output asset, with the process as the edge's job.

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

	var processes, columnProcesses []*entity
	for _, e := range c.processes {
		if e.str("qualifiedName") == "" {
			continue
		}
		if e.TypeName == typeColumnProcess {
			columnProcesses = append(columnProcesses, e)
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
	byQN(columnProcesses)

	jobs := map[string]string{}
	for _, p := range processes {
		ins := c.datasets(p.refs("inputs"))
		outs := c.datasets(p.refs("outputs"))
		if len(ins) == 0 && len(outs) == 0 {
			continue
		}
		if !c.cfg.IncludeProcesses {
			for _, in := range ins {
				for _, out := range outs {
					if in != out {
						set.add(in, out, "DEPENDS_ON")
					}
				}
			}
			continue
		}
		pl, id := c.placeEntity(p)
		if !c.sent[id] {
			c.assets = append(c.assets, c.newAsset(p, pl, id))
			c.sent[id] = true
		}
		c.assetByGUID[p.GUID] = id
		jobs[p.GUID] = id
		for _, in := range ins {
			set.add(in, id, "FEEDS")
		}
		for _, out := range outs {
			set.add(id, out, "PRODUCES")
		}
	}

	for _, cp := range columnProcesses {
		job := ""
		for _, r := range cp.refs("process") {
			job = jobs[r.GUID]
		}
		from := map[string][]string{}
		var order []string
		for _, r := range cp.refs("inputs") {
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
		for _, r := range cp.refs("outputs") {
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
				addColumnEdge(e, pluginsdk.ColumnEdge{FromColumns: from[table], ToColumn: to.name})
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

// datasets resolves a process's inputs or outputs to MRNs, leaving out columns.
func (c *collector) datasets(refs []ref) []string {
	var out []string
	for _, r := range refs {
		if r.TypeName == typeColumn {
			continue
		}
		if m, ok := c.placeRef(r); ok && !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	return out
}

// columnRef finds the table and name of a column: from the table it was read with, or from its qualified name, which is its table's followed by its own name.
func (c *collector) columnRef(r ref) (columnRef, bool) {
	if ref, ok := c.columnOf[r.GUID]; ok {
		return ref, true
	}
	qn := r.qualifiedName()
	if ref, ok := c.columnOf[qn]; ok {
		return ref, true
	}
	parent := parentQN(qn)
	if parent == "" {
		return columnRef{}, false
	}
	name := qn[len(parent)+1:]
	if m, ok := c.mrnByQN[parent]; ok {
		return columnRef{m, name}, true
	}
	pl := place("Table", parent, "")
	if !pl.native {
		return columnRef{}, false
	}
	return columnRef{c.finalMRN(pl), name}, true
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
