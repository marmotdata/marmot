// Package sight says which assets somebody may view. Whoever tells of one asset beside another asks here first, so that a catalog that closes single assets has one place to say so.
package sight

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
)

// Sight says what a viewer sees.
type Sight interface {
	// Sees says which of some assets, by id, a viewer may view. One that isn't in the catalog may be among them.
	Sees(ctx context.Context, viewer auth.Principal, assetIDs []string) (map[string]bool, error)
	// SeesEverything reports whether no asset is closed to a viewer. It is a matter of who they are and never worked out from what there is.
	SeesEverything(ctx context.Context, viewer auth.Principal) (bool, error)
}

// Roles tells what the role of visitors may do, which their principal has only by name.
type Roles interface {
	GetPermissionsByRoleName(ctx context.Context, roleName string) ([]user.Permission, error)
}

type byPermission struct{ roles Roles }

// ByPermission is the sight of a catalog in which whoever may view assets may view them all. Without roles visitors see nothing.
func ByPermission(roles Roles) Sight { return byPermission{roles} }

func (b byPermission) SeesEverything(ctx context.Context, viewer auth.Principal) (bool, error) {
	return May(ctx, b.roles, viewer, "assets", "view")
}

func (b byPermission) Sees(ctx context.Context, viewer auth.Principal, assetIDs []string) (map[string]bool, error) {
	all, err := b.SeesEverything(ctx, viewer)
	seen := make(map[string]bool, len(assetIDs))
	if err != nil || !all {
		return seen, err
	}
	for _, id := range assetIDs {
		seen[id] = true
	}
	return seen, nil
}

// May reports whether a viewer holds a permission, for visitors by what their role holds, as the check of a route does.
func May(ctx context.Context, roles Roles, viewer auth.Principal, resource, action string) (bool, error) {
	if viewer == nil {
		return false, nil
	}
	if !IsVisitor(viewer) {
		return viewer.HasPermission(resource, action), nil
	}
	if roles == nil {
		return false, nil
	}
	for _, role := range viewer.Roles() {
		held, err := roles.GetPermissionsByRoleName(ctx, role)
		if err != nil {
			return false, fmt.Errorf("reading what visitors may do: %w", err)
		}
		for _, p := range held {
			if p.ResourceType == resource && p.Action == action {
				return true, nil
			}
		}
	}
	return false, nil
}

// IsVisitor reports whether nobody has signed in.
func IsVisitor(p auth.Principal) bool {
	return p == nil || p.AsUser() != nil && p.AsUser().Username == "anonymous"
}

// Querier is a pool or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ByMRN asks a sight for assets by their MRN. One that isn't in the catalog is not seen.
func ByMRN(db Querier, s Sight, viewer auth.Principal) func(ctx context.Context, mrns []string) (map[string]bool, error) {
	return func(ctx context.Context, mrns []string) (map[string]bool, error) {
		rows, err := db.Query(ctx, `SELECT id, mrn FROM assets WHERE mrn = ANY($1)`, mrns)
		if err != nil {
			return nil, fmt.Errorf("reading assets by MRN: %w", err)
		}
		mrnOf, ids := map[string]string{}, []string{}
		var id, mrn string
		if _, err := pgx.ForEachRow(rows, []any{&id, &mrn}, func() error {
			mrnOf[id], ids = mrn, append(ids, id)
			return nil
		}); err != nil {
			return nil, fmt.Errorf("reading assets by MRN: %w", err)
		}
		byID, err := s.Sees(ctx, viewer, ids)
		if err != nil {
			return nil, err
		}
		seen := make(map[string]bool, len(mrns))
		for id, ok := range byID {
			if ok {
				seen[mrnOf[id]] = true
			}
		}
		return seen, nil
	}
}
