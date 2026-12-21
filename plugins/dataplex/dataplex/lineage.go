package dataplex

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"cloud.google.com/go/datacatalog/lineage/apiv1/lineagepb"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
)

// Lineage comes from the Data Lineage API: for every imported entry the plugin asks for the links that end at it, in each configured project and the entry's location, then for the process each link was recorded by. With include_processes each process is an asset with a FEEDS edge from every source and a PRODUCES edge to every target; without, every source has a DEPENDS_ON edge to its target. Column-level links ride on a DEPENDS_ON edge from source to target, with the process as the edge's job. A link endpoint is named like an entry with the same fully qualified name, so lineage lands on the native assets; a Cloud Storage path lands on its bucket.

// linkBatch is how many links one BatchSearchLinkProcesses call asks about.
const linkBatch = 100

type edgeKey struct{ source, target, kind string }

type foundLink struct {
	link   *lineagepb.Link
	parent string
}

func (c *collector) buildLineage(ctx context.Context) error {
	// Ask once per fully qualified name, project and location.
	type query struct{ parent, fqn string }
	seen := map[query]bool{}
	var queries []query
	for _, se := range c.entries {
		fqn := se.entry.GetFullyQualifiedName()
		if fqn == "" {
			continue
		}
		for _, project := range c.cfg.ProjectIDs {
			q := query{fmt.Sprintf("projects/%s/locations/%s", project, se.location), fqn}
			if !seen[q] {
				seen[q] = true
				queries = append(queries, q)
			}
		}
	}

	links := map[string]foundLink{}
	var linkNames []string
	for _, q := range queries {
		found, err := c.client.searchLinks(ctx, q.parent, q.fqn)
		if err != nil {
			return fmt.Errorf("searching lineage links to %s in %s: %w", q.fqn, q.parent, err)
		}
		for _, l := range found {
			if l.GetName() == "" || l.GetSource().GetFullyQualifiedName() == "" || l.GetTarget().GetFullyQualifiedName() == "" {
				continue
			}
			if _, ok := links[l.GetName()]; !ok {
				links[l.GetName()] = foundLink{l, q.parent}
				linkNames = append(linkNames, l.GetName())
			}
		}
	}
	sort.Strings(linkNames)

	// processOf maps each link to the processes that recorded it.
	processOf := map[string][]string{}
	var processNames []string
	processParent := map[string]string{}
	if c.cfg.IncludeProcesses {
		byParent := map[string][]string{}
		var parents []string
		for _, n := range linkNames {
			p := links[n].parent
			if _, ok := byParent[p]; !ok {
				parents = append(parents, p)
			}
			byParent[p] = append(byParent[p], n)
		}
		for _, parent := range parents {
			names := byParent[parent]
			for start := 0; start < len(names); start += linkBatch {
				batch := names[start:min(start+linkBatch, len(names))]
				pls, err := c.client.linkProcesses(ctx, parent, batch)
				if err != nil {
					return fmt.Errorf("reading the processes of lineage links in %s: %w", parent, err)
				}
				for _, pl := range pls {
					if pl.GetProcess() == "" {
						continue
					}
					if _, ok := processParent[pl.GetProcess()]; !ok {
						processParent[pl.GetProcess()] = parent
						processNames = append(processNames, pl.GetProcess())
					}
					for _, li := range pl.GetLinks() {
						if !slices.Contains(processOf[li.GetLink()], pl.GetProcess()) {
							processOf[li.GetLink()] = append(processOf[li.GetLink()], pl.GetProcess())
						}
					}
				}
			}
		}
	}

	processMRN := map[string]string{}
	if c.cfg.IncludeProcesses {
		sort.Strings(processNames)
		for _, name := range processNames {
			p, err := c.client.getProcess(ctx, name)
			if err != nil {
				return fmt.Errorf("reading lineage process %s: %w", name, err)
			}
			processMRN[name] = c.processAsset(p, processParent[name])
		}
	}

	edges := map[edgeKey]*pluginsdk.LineageEdge{}
	add := func(source, target, kind string) *pluginsdk.LineageEdge {
		k := edgeKey{source, target, kind}
		if e, ok := edges[k]; ok {
			return e
		}
		e := &pluginsdk.LineageEdge{Source: source, Target: target, Type: kind}
		edges[k] = e
		return e
	}
	for _, n := range linkNames {
		l := links[n].link
		source, target := c.endpoint(l.GetSource().GetFullyQualifiedName()), c.endpoint(l.GetTarget().GetFullyQualifiedName())
		if source == target {
			continue
		}
		job := ""
		if c.cfg.IncludeProcesses {
			for _, p := range processOf[n] {
				pm := processMRN[p]
				if pm == "" {
					continue
				}
				if job == "" {
					job = pm
				}
				add(source, pm, "FEEDS")
				add(pm, target, "PRODUCES")
			}
		}
		if job == "" {
			add(source, target, "DEPENDS_ON")
		}
		from, to := l.GetSource().GetField(), l.GetTarget().GetField()
		if len(from) > 0 && len(to) > 0 {
			e := add(source, target, "DEPENDS_ON")
			if e.JobMRN == "" {
				e.JobMRN = job
			}
			for _, t := range to {
				addColumnEdge(e, pluginsdk.ColumnEdge{FromColumns: append([]string{}, from...), ToColumn: t})
			}
		}
	}

	keys := make([]edgeKey, 0, len(edges))
	for k := range edges {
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
		c.lineage = append(c.lineage, *edges[k])
	}
	return nil
}

// endpoint names a lineage endpoint: the asset of an imported entry with that fully qualified name, else the native asset the name maps to, else a Dataplex dataset named by the fully qualified name.
func (c *collector) endpoint(fqn string) string {
	if m, ok := c.byFQN[fqn]; ok {
		return m
	}
	if p, ok := place(fqn, "", true); ok {
		return c.nativeMRN(p)
	}
	return mrn.Asset("Dataset", providerDataplex, fqn).WithZone(c.cfg.Zone).String()
}

// processAsset sends the asset of a lineage process and returns its MRN. parent is the project and location it was found in, which names it, since a response may name the project by number.
func (c *collector) processAsset(p *lineagepb.Process, parent string) string {
	id := lastSegment(p.GetName())
	project, location := "", ""
	if parts := strings.Split(parent, "/"); len(parts) == 4 {
		project, location = parts[1], parts[3]
	}
	m := c.cfg.AssetMRN("Process", providerDataplex, project, location, id)
	if c.sent[m] {
		return m
	}
	name := firstNonEmpty(p.GetDisplayName(), id)
	prov := map[string]any{"process": p.GetName(), "project": project, "location": location}
	if o := p.GetOrigin(); o != nil {
		if st := o.GetSourceType(); st != lineagepb.Origin_SOURCE_TYPE_UNSPECIFIED {
			prov["process_origin"] = st.String()
		}
		if n := strings.TrimSpace(o.GetName()); n != "" {
			prov["process_origin_name"] = n
		}
	}
	c.assets = append(c.assets, pluginsdk.Asset{Name: &name, MRN: &m, Type: "Process", Providers: []string{providerDataplex}, Metadata: map[string]any{"dataplex": prov}})
	c.sent[m] = true
	return m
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
