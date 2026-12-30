package assetlinks

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/lineage"
)

const (
	// drawn is how many assets one lineage has through links, each with a lineage of its own.
	drawn = 200
	// lookedAt is how many assets of one lineage have their links read, the nearest first.
	lookedAt = 50
)

// Origin is the origin of an edge of lineage that is a link between sources, which nobody declared and nobody can delete.
const Origin = "linked"

// edges are the relations as edges of lineage, whose target is what depends on the other. forward is set where that is the one that answers.
var edges = map[pluginsdk.Relation]struct {
	kind    string
	forward bool
}{
	pluginsdk.RelationServedBy:     {"SERVES", false},
	pluginsdk.RelationWatches:      {"WATCHED_BY", false},
	pluginsdk.RelationStoredOn:     {"STORES", false},
	pluginsdk.RelationDeployedFrom: {"DEPLOYED_AS", false},
	pluginsdk.RelationBuiltFrom:    {"BUILT_INTO", false},
	pluginsdk.RelationReachedAt:    {"LEADS_TO", false},
	pluginsdk.RelationRuns:         {"RUNS", true},
	pluginsdk.RelationSameAs:       {"SAME_AS", true},
	pluginsdk.RelationLinksTo:      {"REFERENCES", true},
}

// Lineage reads the lineage around an asset together with the links between sources. Whoever tells what depends on something reads it here, so that all of them tell the same.
type Lineage struct {
	stored lineage.Service
	links  *Service
}

// NewLineage returns a reader of lineage. Without links it reads the lineage alone.
func NewLineage(stored lineage.Service, links *Service) *Lineage { return &Lineage{stored, links} }

// Around returns up to depth steps of lineage on the sides that direction names, as viewer may see it. A link is followed like any other edge, and what is linked brings its own lineage along.
func (l *Lineage) Around(ctx context.Context, viewer auth.Principal, assetID string, depth int, direction string) (*lineage.LineageResponse, error) {
	resp, err := l.stored.GetAssetLineage(ctx, assetID, depth, direction)
	if err != nil || l.links == nil {
		return resp, err
	}
	a := &around{LineageResponse: resp, depth: depth, at: map[string]int{}, had: map[string]bool{}, between: map[[3]string]bool{}, linked: map[string]bool{}, looked: map[string]bool{}}
	for i, n := range resp.Nodes {
		a.at[n.ID] = i
	}
	a.hold(resp.Edges)
	for {
		node, err := l.next(ctx, a)
		if err != nil {
			return nil, err
		}
		if node == nil {
			break
		}
		if len(a.looked) == lookedAt {
			resp.MoreLinks++
			break
		}
		a.looked[node.ID] = true
		links, err := l.links.of(ctx, viewer, node.Asset.ID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		// The node may move when others are added
		mrn, away := node.ID, node.Depth
		for _, link := range links {
			as, ok := edges[pluginsdk.Relation(link.Relation)]
			if !ok {
				continue
			}
			seen := link.SeenAt
			e := lineage.LineageEdge{ID: "link:" + link.Relation + ":" + mrn + ":" + link.Asset.MRN, Source: link.Asset.MRN, Target: mrn, Type: as.kind, Origin: Origin, LastSeenAt: &seen}
			if link.Outgoing == as.forward {
				e.Source, e.Target = e.Target, e.Source
			}
			if a.between[[3]string{e.Source, e.Target, e.Type}] {
				continue
			}
			side := "downstream"
			if e.Target == mrn {
				side = "upstream"
			}
			if _, there := a.at[link.Asset.MRN]; !there {
				// Beyond the first step a side is only followed away from the asset, as lineage is
				if away > 0 && side == "upstream" || away < 0 && side == "downstream" || direction != "both" && direction != side {
					continue
				}
				if a.drawn == drawn {
					resp.MoreLinks++
					continue
				}
				a.drawn++
				if err := l.add(ctx, a, link.Asset.ID, side, abs(away)+1); err != nil {
					return nil, err
				}
				if _, there := a.at[link.Asset.MRN]; !there {
					continue
				}
			}
			a.hold([]lineage.LineageEdge{e})
			resp.Edges = append(resp.Edges, e)
		}
	}
	return resp, nil
}

// around is a lineage that is being read.
type around struct {
	*lineage.LineageResponse
	depth, drawn int
	// at is where each node is, had the stored edges that are in it and between them the ends and type of every edge.
	at      map[string]int
	had     map[string]bool
	between map[[3]string]bool
	// linked are the assets that have links, for those that were asked about, and looked those whose links were read.
	linked, looked map[string]bool
}

func (a *around) hold(edges []lineage.LineageEdge) {
	for _, e := range edges {
		a.had[e.ID+" "+e.JobMRN+" "+e.Partition] = true
		a.between[[3]string{e.Source, e.Target, e.Type}] = true
	}
}

// next is the nearest asset within reach that has links and wasn't looked at, or nil.
func (l *Lineage) next(ctx context.Context, a *around) (*lineage.LineageNode, error) {
	var ids []string
	near := func(n lineage.LineageNode) bool { return n.Asset != nil && abs(n.Depth) < max(a.depth, 1) }
	for _, n := range a.Nodes {
		if near(n) {
			if _, asked := a.linked[n.Asset.ID]; !asked {
				ids = append(ids, n.Asset.ID)
			}
		}
	}
	if len(ids) > 0 {
		rows, err := l.links.db.Query(ctx, `
			SELECT id, EXISTS (
				SELECT 1 FROM asset_identifiers i JOIN asset_links k ON k.pointer_id = i.id WHERE i.asset_id = a.id AND i.relation <> ''
				UNION ALL SELECT 1 FROM asset_identifiers i JOIN asset_links k ON k.answer_id = i.id WHERE i.asset_id = a.id AND i.relation = '')
			FROM unnest($1::text[]) a(id)`, ids)
		if err != nil {
			return nil, fmt.Errorf("looking for links in lineage: %w", err)
		}
		var id string
		var linked bool
		if _, err := pgx.ForEachRow(rows, []any{&id, &linked}, func() error { a.linked[id] = linked; return nil }); err != nil {
			return nil, fmt.Errorf("looking for links in lineage: %w", err)
		}
	}
	var nearest *lineage.LineageNode
	for i, n := range a.Nodes {
		if near(n) && a.linked[n.Asset.ID] && !a.looked[n.ID] && (nearest == nil || abs(n.Depth) < abs(nearest.Depth)) {
			nearest = &a.Nodes[i]
		}
	}
	return nearest, nil
}

// add puts a linked asset into the lineage, steps away on a side, with the lineage that it has on that side itself.
func (l *Lineage) add(ctx context.Context, a *around, assetID, side string, steps int) error {
	more, err := l.stored.GetAssetLineage(ctx, assetID, max(a.depth-steps, 0), side)
	if err != nil {
		return err
	}
	sign := 1
	if side == "upstream" {
		sign = -1
	}
	for _, n := range more.Nodes {
		n.Depth = sign * (steps + abs(n.Depth))
		if i, there := a.at[n.ID]; there {
			if was := a.Nodes[i].Depth; was*sign > 0 && abs(n.Depth) < abs(was) {
				a.Nodes[i].Depth = n.Depth
			}
			continue
		}
		a.at[n.ID] = len(a.Nodes)
		a.Nodes = append(a.Nodes, n)
	}
	for _, e := range more.Edges {
		if !a.had[e.ID+" "+e.JobMRN+" "+e.Partition] {
			a.Edges = append(a.Edges, e)
		}
	}
	a.hold(more.Edges)
	return nil
}

func abs(n int) int { return max(n, -n) }
