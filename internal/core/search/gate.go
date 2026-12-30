package search

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/marmotdata/marmot/internal/core/auth"
)

// openTypes are the types everyone who may search sees. Any other type in the index is returned only through a gate.
var openTypes = []ResultType{ResultTypeAsset, ResultTypeGlossary, ResultTypeTeam, ResultTypeDataProduct}

// typeAliases are the other names a type is asked for by.
var typeAliases = map[ResultType]ResultType{"agent": ResultTypeTask}

type gate struct{ resource, action string }

var gates = struct {
	sync.RWMutex
	byType map[ResultType]gate
}{byType: map[ResultType]gate{}}

// RegisterGate has searches return a type only to someone holding a permission. A type outside the catalog's own four that has no gate is returned to nobody.
func RegisterGate(t ResultType, resource, action string) {
	gates.Lock()
	defer gates.Unlock()
	gates.byType[t] = gate{resource: resource, action: action}
}

// VisibleTypes returns the types a person's searches may return. With no person it leaves out every gated type.
func VisibleTypes(viewer auth.Principal) []ResultType {
	gates.RLock()
	defer gates.RUnlock()
	var visible []ResultType
	for _, t := range openTypes {
		if _, gated := gates.byType[t]; !gated {
			visible = append(visible, t)
		}
	}
	if viewer == nil {
		return visible
	}
	for t, g := range gates.byType {
		if viewer.HasPermission(g.resource, g.action) {
			visible = append(visible, t)
		}
	}
	slices.Sort(visible)
	return visible
}

// withVisibleTypes returns the filter with Types set to what the search may return: the types asked for that its viewer may see, or all of those when it asks for none. Both search paths build every result, count and facet from it.
func (f Filter) withVisibleTypes() Filter {
	visible := VisibleTypes(f.Viewer)
	if len(f.Types) == 0 {
		f.Types = visible
		return f
	}
	asked := []ResultType{}
	for _, t := range f.Types {
		if name, ok := typeAliases[t]; ok {
			t = name
		}
		if slices.Contains(visible, t) && !slices.Contains(asked, t) {
			asked = append(asked, t)
		}
	}
	f.Types = asked
	return f
}

// mirrorLister lists the assets that stand for an agent. Search leaves them out, since the agent is a result of its own.
type mirrorLister interface {
	MirrorAssets(ctx context.Context) ([]string, error)
}

// MirrorAssets returns the ids of the assets that stand for an agent.
func (r *PostgresRepository) MirrorAssets(ctx context.Context) ([]string, error) {
	rows, err := r.db.Query(ctx, `SELECT asset_id FROM tasks WHERE asset_id IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("listing the assets that stand for agents: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("reading an asset that stands for an agent: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// MirrorAssets asks the repository, when it knows of any.
func (s *service) MirrorAssets(ctx context.Context) ([]string, error) {
	if m, ok := s.repo.(mirrorLister); ok {
		return m.MirrorAssets(ctx)
	}
	return nil, nil
}

// visibleClauses limits a search_index query to the filter's types and leaves out the assets that stand for agents, when there are any.
func visibleClauses(filter Filter, params []interface{}, paramCount int) ([]string, []interface{}, int) {
	paramCount++
	clauses := []string{fmt.Sprintf("type = ANY($%d)", paramCount)}
	params = append(params, resultTypesToStrings(filter.Types))
	if len(filter.HiddenAssets) > 0 {
		// A subquery rather than the ids: Postgres hashes it, where a list in a parameter is walked for every row once the plan is cached.
		clauses = append(clauses, "NOT (type = 'asset' AND entity_id IN (SELECT asset_id FROM tasks WHERE asset_id IS NOT NULL))")
	}
	return clauses, params, paramCount
}
