package assetlinks

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/lineage"
)

const (
	// drawn is how many assets one lineage has through links, each with a lineage of its own.
	drawn = 200
	// lookedAt is how many assets of one lineage have links that are told, the nearest first.
	lookedAt = 50
	// readFor is how long links are followed for one lineage, as each may lead to a long one.
	readFor = 5 * time.Second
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

// Edge is the link as an edge of lineage: its type, and whether the asset asked about is its source.
func (l Link) Edge() (kind string, isSource, ok bool) {
	as, ok := edges[pluginsdk.Relation(l.Relation)]
	return as.kind, l.Outgoing == as.forward, ok
}

// Around reads the links of an asset that viewer may see, without the identifiers behind them, and whether there are more.
func (s *Service) Around(ctx context.Context, viewer auth.Principal, assetID string) (links []Link, more bool, err error) {
	if links, err = s.of(ctx, viewer, assetID); err != nil {
		return nil, false, err
	}
	for i := range links {
		links[i].Identifier = ""
	}
	return links[:min(len(links), counted)], len(links) > counted, nil
}

// HaveLinks says which of the assets have links, whether anybody may see them or not.
func (s *Service) HaveLinks(ctx context.Context, ids []string) (map[string]bool, error) {
	linked := make(map[string]bool, len(ids))
	if len(ids) == 0 {
		return linked, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT id, EXISTS (
			SELECT 1 FROM asset_identifiers i JOIN asset_links k ON k.pointer_id = i.id WHERE i.asset_id = a.id AND i.relation <> ''
			UNION ALL SELECT 1 FROM asset_identifiers i JOIN asset_links k ON k.answer_id = i.id WHERE i.asset_id = a.id AND i.relation = '')
		FROM unnest($1::text[]) a(id)`, ids)
	if err != nil {
		return nil, fmt.Errorf("looking for links: %w", err)
	}
	var id string
	var is bool
	if _, err := pgx.ForEachRow(rows, []any{&id, &is}, func() error { linked[id] = is; return nil }); err != nil {
		return nil, fmt.Errorf("looking for links: %w", err)
	}
	return linked, nil
}

// Lineage reads the lineage around an asset together with the links between sources. Whoever tells what depends on something reads it here, so that all of them tell the same.
type Lineage struct {
	stored  lineage.Service
	links   *Service
	readFor time.Duration
}

// NewLineage returns a reader of lineage. Without links it reads the lineage alone.
func NewLineage(stored lineage.Service, links *Service) *Lineage {
	return &Lineage{stored, links, readFor}
}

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
	told, until := 0, time.Now().Add(l.readFor)
	for {
		node, err := l.next(ctx, a)
		if err != nil {
			return nil, err
		}
		if node == nil {
			break
		}
		if time.Now().After(until) {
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
		if len(links) == 0 {
			// Those it has are not for the viewer or hold no longer, which is told to nobody
			continue
		}
		if told == lookedAt {
			resp.MoreLinks++
			break
		}
		told++
		// The node may move when others are added
		mrn, away := node.ID, node.Depth
		for _, link := range links {
			kind, isSource, ok := link.Edge()
			if !ok {
				continue
			}
			seen := link.SeenAt
			e := lineage.LineageEdge{ID: "link:" + link.Relation + ":" + mrn + ":" + link.Asset.MRN, Source: link.Asset.MRN, Target: mrn, Type: kind, Origin: Origin, LastSeenAt: &seen}
			if isSource {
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
				if a.drawn == drawn || time.Now().After(until) {
					resp.MoreLinks++
					continue
				}
				a.drawn++
				if err := l.add(ctx, viewer, a, link.Asset.ID, side, abs(away)+1); err != nil {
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
	found, err := l.links.HaveLinks(ctx, ids)
	if err != nil {
		return nil, err
	}
	maps.Copy(a.linked, found)
	var nearest *lineage.LineageNode
	for i, n := range a.Nodes {
		if near(n) && a.linked[n.Asset.ID] && !a.looked[n.ID] && (nearest == nil || abs(n.Depth) < abs(nearest.Depth)) {
			nearest = &a.Nodes[i]
		}
	}
	return nearest, nil
}

// add puts a linked asset into the lineage, steps away on a side, with the lineage that it has on that side itself.
func (l *Lineage) add(ctx context.Context, viewer auth.Principal, a *around, assetID, side string, steps int) error {
	sign := 1
	if side == "upstream" {
		sign = -1
	}
	left := max(a.depth-steps, 0)
	more, err := l.brings(ctx, viewer, assetID, min(left, 1), side)
	if err != nil {
		return err
	}
	// Many that are linked often lead to the same, which is followed once
	if left > 1 && slices.ContainsFunc(more.Nodes, func(n lineage.LineageNode) bool {
		i, there := a.at[n.ID]
		return n.Depth != 0 && (!there || a.Nodes[i].Depth*sign <= 0 || abs(a.Nodes[i].Depth) > steps+abs(n.Depth))
	}) {
		if more, err = l.brings(ctx, viewer, assetID, left, side); err != nil {
			return err
		}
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

// brings reads the lineage that a linked asset brings along, without what viewer may not see and what is only there by way of it.
func (l *Lineage) brings(ctx context.Context, viewer auth.Principal, assetID string, depth int, side string) (*lineage.LineageResponse, error) {
	of, err := l.stored.GetAssetLineage(ctx, assetID, depth, side)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(of.Nodes))
	for i, n := range of.Nodes {
		ids[i] = n.Asset.ID
	}
	seen, err := l.links.sees.Sees(ctx, viewer, ids)
	if err != nil {
		return nil, fmt.Errorf("reading who may view linked assets: %w", err)
	}
	if !slices.ContainsFunc(ids, func(id string) bool { return !seen[id] }) {
		return of, nil
	}
	hidden, beside, todo := map[string]bool{}, map[string][]string{}, []string{}
	for _, n := range of.Nodes {
		hidden[n.ID] = !seen[n.Asset.ID]
		if n.Asset.ID == assetID {
			todo = append(todo, n.ID)
		}
	}
	for _, e := range of.Edges {
		beside[e.Source], beside[e.Target] = append(beside[e.Source], e.Target), append(beside[e.Target], e.Source)
	}
	reached := map[string]bool{}
	for len(todo) > 0 {
		id := todo[0]
		todo = todo[1:]
		if !hidden[id] && !reached[id] {
			reached[id] = true
			todo = append(todo, beside[id]...)
		}
	}
	of.Nodes = slices.DeleteFunc(of.Nodes, func(n lineage.LineageNode) bool { return !reached[n.ID] })
	of.Edges = slices.DeleteFunc(of.Edges, func(e lineage.LineageEdge) bool { return !reached[e.Source] || !reached[e.Target] })
	return of, nil
}

func abs(n int) int { return max(n, -n) }

// Watched returns what each of some assets watches by a link that holds now and that a run of this server read, whether anybody may see it or not.
func (s *Service) Watched(ctx context.Context, ids []string) (map[string][]string, error) {
	watched := map[string][]string{}
	if len(ids) == 0 {
		return watched, nil
	}
	rows, err := s.db.Query(ctx, `
		WITH stored AS MATERIALIZED (
			SELECT p.id, p.kind, p.value, p.asset_id AS pointing, i.asset_id AS answering
			FROM asset_identifiers p JOIN asset_links l ON l.pointer_id = p.id JOIN asset_identifiers i ON i.id = l.answer_id
			WHERE p.asset_id = ANY($1) AND p.relation = $2 AND p.standing = 1),
		changed AS (SELECT DISTINCT kind, value FROM stored),`+headsOfChanged+`,
		these AS MATERIALIZED (SELECT * FROM asset_identifiers WHERE id IN (SELECT id FROM stored)),
		`+pointersIn("these")+`,
		`+singleAnswer+`
		SELECT DISTINCT l.pointing, l.answering FROM stored l JOIN single ON single.id = l.id AND single.answering = l.answering ORDER BY 1, 2`, ids, string(pluginsdk.RelationWatches))
	if err != nil {
		return nil, fmt.Errorf("reading what is watched: %w", err)
	}
	var from, to string
	if _, err := pgx.ForEachRow(rows, []any{&from, &to}, func() error { watched[from] = append(watched[from], to); return nil }); err != nil {
		return nil, fmt.Errorf("reading what is watched: %w", err)
	}
	return watched, nil
}
