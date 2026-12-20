package datahub

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Lineage comes from each imported entity's upstream relationships, so every edge between two imported entities is seen once, from its downstream end. An edge out of a data job is PRODUCES and an edge into one is FEEDS; any other edge is DEPENDS_ON, which is also where column lineage is carried. Column lineage a data job records between its input and output datasets becomes a DEPENDS_ON edge between them with the job as the edge's job.

type edgeKey struct{ source, target, kind string }

// buildLineage resolves every pending upstream list into edges between imported assets.
func (c *collector) buildLineage(ctx context.Context, cl *client) error {
	edges := map[edgeKey]*pluginsdk.LineageEdge{}
	edge := func(source, target, kind string) *pluginsdk.LineageEdge {
		k := edgeKey{source, target, kind}
		if e, ok := edges[k]; ok {
			return e
		}
		e := &pluginsdk.LineageEdge{Source: source, Target: target, Type: kind}
		edges[k] = e
		return e
	}

	for _, p := range c.pending {
		target, ok := c.resolve(p.urn)
		if !ok {
			continue
		}

		if p.upstream != nil {
			relationships, err := c.allUpstreams(ctx, cl, p)
			if err != nil {
				return err
			}
			for _, r := range relationships {
				source, ok := c.resolve(r.urn)
				if !ok || source == target {
					continue
				}
				kind := "DEPENDS_ON"
				switch {
				case r.entityType == "DATA_JOB":
					kind = "PRODUCES"
				case p.kind == kindDataJob:
					kind = "FEEDS"
				}
				edge(source, target, kind)
			}
		}

		for _, f := range p.fine {
			for _, down := range f.Downstreams {
				downMRN, ok := c.resolve(down.URN)
				if !ok {
					continue
				}
				// A dataset's own column lineage names it as the downstream; a job's names its output datasets.
				if p.kind != kindDataJob && downMRN != target {
					continue
				}
				from := map[string][]string{}
				var order []string
				for _, up := range f.Upstreams {
					upMRN, ok := c.resolve(up.URN)
					if !ok || upMRN == downMRN {
						continue
					}
					if _, seen := from[upMRN]; !seen {
						order = append(order, upMRN)
					}
					if name := fieldName(up.Path); name != "" && !slices.Contains(from[upMRN], name) {
						from[upMRN] = append(from[upMRN], name)
					}
				}
				to := fieldName(down.Path)
				if to == "" {
					continue
				}
				for _, upMRN := range order {
					if len(from[upMRN]) == 0 {
						continue
					}
					e := edge(upMRN, downMRN, "DEPENDS_ON")
					if p.kind == kindDataJob && e.JobMRN == "" {
						e.JobMRN = target
					}
					addColumnEdge(e, pluginsdk.ColumnEdge{FromColumns: from[upMRN], ToColumn: to, Transform: strings.TrimSpace(f.TransformOperation)})
				}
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
	log.Debug().Int("count", len(keys)).Msg("Built DataHub lineage")
	return nil
}

func addColumnEdge(e *pluginsdk.LineageEdge, ce pluginsdk.ColumnEdge) {
	for _, existing := range e.ColumnLineage {
		if existing.ToColumn == ce.ToColumn && slices.Equal(existing.FromColumns, ce.FromColumns) {
			return
		}
	}
	e.ColumnLineage = append(e.ColumnLineage, ce)
}

// resolve is the MRN of an imported entity, following a dbt source to the warehouse table it stands for.
func (c *collector) resolve(urn string) (string, bool) {
	if sibling, ok := c.aliases[urn]; ok {
		urn = sibling
	}
	m, ok := c.mrnByURN[urn]
	return m, ok
}

type upstreamRef struct {
	urn        string
	entityType string
}

// allUpstreams is every upstream relationship of an entity, reading on in pages when DataHub has more than the first page held. A page that fails fails the run, since a partial graph would withdraw edges that still exist.
func (c *collector) allUpstreams(ctx context.Context, cl *client, p pendingLineage) ([]upstreamRef, error) {
	var out []upstreamRef
	appendAll := func(r *lineageResult) int {
		for _, rel := range r.Relationships {
			if rel.Entity != nil && rel.Entity.URN != "" {
				out = append(out, upstreamRef{urn: rel.Entity.URN, entityType: rel.Entity.Type})
			}
		}
		return len(r.Relationships)
	}

	read := appendAll(p.upstream)
	total := p.upstream.Total
	for read < total {
		var page struct {
			Entity *struct {
				Upstream *lineageResult `json:"upstream"`
			} `json:"entity"`
		}
		vars := map[string]any{"urn": p.urn, "start": read, "count": lineagePage}
		if err := cl.query(ctx, opLineage, lineageQuery, vars, &page); err != nil {
			return nil, fmt.Errorf("reading lineage of %s: %w", p.urn, err)
		}
		if page.Entity == nil || page.Entity.Upstream == nil {
			return nil, fmt.Errorf("reading lineage of %s: DataHub returned no lineage", p.urn)
		}
		n := appendAll(page.Entity.Upstream)
		if n == 0 {
			return nil, fmt.Errorf("reading lineage of %s: DataHub reported %d upstreams but returned %d", p.urn, total, read)
		}
		read += n
	}
	return out, nil
}
