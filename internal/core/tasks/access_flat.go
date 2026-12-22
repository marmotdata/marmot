package tasks

import (
	"context"
	"errors"
	"fmt"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
	"github.com/marmotdata/marmot/internal/core/user"
)

// anonymousUsername is the user every visitor who has not signed in shares. No task runs as it.
const anonymousUsername = "anonymous"

// FlatAccess is Access over Marmot's roles: a permission covers the whole instance, so a principal either sees every asset or none.
type FlatAccess struct {
	users    Users
	accounts ServiceAccounts
	isSystem func(*serviceaccount.ServiceAccount) bool
}

var _ Access = (*FlatAccess)(nil)

// NewFlatAccess returns the Access for an instance that uses Marmot's roles. isSystem reports whether an account is one of Marmot's own, such as the one its local runner signs in with; nil treats every account as one, so no task runs as a service account until it is given.
func NewFlatAccess(users Users, accounts ServiceAccounts, isSystem func(*serviceaccount.ServiceAccount) bool) *FlatAccess {
	if isSystem == nil {
		isSystem = func(*serviceaccount.ServiceAccount) bool { return true }
	}
	return &FlatAccess{users: users, accounts: accounts, isSystem: isSystem}
}

// Resolve implements Access.
func (a *FlatAccess) Resolve(ctx context.Context, runAs RunAs) (Identity, error) {
	switch runAs.Type {
	case RunAsUser:
		u, err := a.users.Get(ctx, runAs.ID)
		if errors.Is(err, user.ErrUserNotFound) {
			return nil, fmt.Errorf("%w: user %s no longer exists", ErrRunAsUnavailable, runAs.Name)
		}
		if err != nil {
			return nil, fmt.Errorf("reading user: %w", err)
		}
		if u == nil {
			return nil, errors.New("reading user: no user and no error")
		}
		if !u.Active || u.Username == anonymousUsername {
			return nil, fmt.Errorf("%w: user %s is not active", ErrRunAsUnavailable, u.Username)
		}
		return flatIdentity{principal: auth.NewUserPrincipal(u)}, nil

	case RunAsServiceAccount:
		sa, err := a.accounts.Get(ctx, runAs.ID)
		if errors.Is(err, serviceaccount.ErrNotFound) {
			return nil, fmt.Errorf("%w: service account %s no longer exists", ErrRunAsUnavailable, runAs.Name)
		}
		if err != nil {
			return nil, fmt.Errorf("reading service account: %w", err)
		}
		if sa == nil {
			return nil, errors.New("reading service account: no account and no error")
		}
		if !sa.Active {
			return nil, fmt.Errorf("%w: service account %s is not active", ErrRunAsUnavailable, sa.Name)
		}
		if a.isSystem(sa) {
			return nil, fmt.Errorf("%w: service account %s is one of Marmot's own", ErrRunAsUnavailable, sa.Name)
		}
		return flatIdentity{principal: serviceAccountPrincipal(sa)}, nil
	}
	return nil, fmt.Errorf("%w: unknown principal type %q", ErrRunAsUnavailable, runAs.Type)
}

// serviceAccountPrincipal is the principal a request made with one of sa's keys carries.
func serviceAccountPrincipal(sa *serviceaccount.ServiceAccount) auth.Principal {
	roles := make([]string, 0, len(sa.Roles))
	var permissions []string
	for _, r := range sa.Roles {
		roles = append(roles, r.Name)
		for _, p := range r.Permissions {
			permissions = append(permissions, p.ResourceType+":"+p.Action)
		}
	}
	return auth.NewServiceAccountPrincipal(sa.ID, sa.Name, roles, permissions)
}

// MayRunAs implements Access. An admin may choose any account and a person one they created. A service account may be itself, which gives it nothing it does not have.
func (a *FlatAccess) MayRunAs(_ context.Context, saver auth.Principal, sa *serviceaccount.ServiceAccount) error {
	if saver == nil || sa == nil || sa.ID == "" {
		return ErrServiceAccountForbidden
	}
	if a.isSystem(sa) {
		return fmt.Errorf("%w: it is one of Marmot's own", ErrServiceAccountForbidden)
	}
	if saver.IsAdmin() {
		return nil
	}
	switch saver.Type() {
	case auth.PrincipalTypeUser:
		if saver.ID() != "" && sa.CreatedBy != nil && *sa.CreatedBy == saver.ID() {
			return nil
		}
	case auth.PrincipalTypeServiceAccount:
		if saver.ID() == sa.ID {
			return nil
		}
	}
	return fmt.Errorf("%w: only an administrator or the person who created it may", ErrServiceAccountForbidden)
}

// ownerType is how a task names an owner of p's type, or empty for a principal that owns nothing.
func ownerType(p auth.Principal) string {
	switch p.Type() {
	case auth.PrincipalTypeUser:
		return RunAsUser
	case auth.PrincipalTypeServiceAccount:
		return RunAsServiceAccount
	}
	return ""
}

// MayRead implements Access. Results are for the task's owner, the person it runs as, admins and holders of tasks:read. A service account reads what its own tasks found, and not what others found with its access. The owner of a task that runs as a service account reads what it found only while they may have it run so.
func (a *FlatAccess) MayRead(ctx context.Context, viewer auth.Principal, t *Task) bool {
	if viewer == nil || t == nil {
		return false
	}
	if viewer.IsAdmin() || viewer.HasPermission("tasks", "read") {
		return true
	}
	if t.Owner.is(ownerType(viewer), viewer.ID()) {
		if t.RunAs.Type != RunAsServiceAccount || t.Owner.is(RunAsServiceAccount, t.RunAs.ID) {
			return true
		}
		sa, err := a.accounts.Get(ctx, t.RunAs.ID)
		return err == nil && a.MayRunAs(ctx, viewer, sa) == nil
	}
	return viewer.Type() == auth.PrincipalTypeUser && viewer.ID() != "" && t.RunAs.Type == RunAsUser && viewer.ID() == t.RunAs.ID
}

// MayChange implements Access. A task is changed by its owner and admins, and by admins alone once its owner is gone. A service account that owns it must also hold tasks:manage, asked here as well as by the API.
func (a *FlatAccess) MayChange(_ context.Context, p auth.Principal, t *Task) bool {
	if p == nil || t == nil {
		return false
	}
	if p.IsAdmin() {
		return true
	}
	if p.Type() == auth.PrincipalTypeServiceAccount && !p.HasPermission("tasks", "manage") {
		return false
	}
	return t.Owner.is(ownerType(p), p.ID())
}

// flatIdentity is a principal whose roles, loaded with it, are all it may do.
type flatIdentity struct{ principal auth.Principal }

func (i flatIdentity) Principal() auth.Principal { return i.principal }

// Context returns ctx as it is: no service here reads access from the context.
func (i flatIdentity) Context(ctx context.Context) context.Context { return ctx }

func (i flatIdentity) Can(resource, action string) bool {
	return i.principal != nil && (i.principal.IsAdmin() || i.principal.HasPermission(resource, action))
}

func (i flatIdentity) SeesAsset(_ context.Context, action, mrn string) (bool, error) {
	return mrn != "" && i.SeesEveryAsset(action), nil
}

func (i flatIdentity) SeesEveryAsset(action string) bool { return i.Can("assets", action) }

func (i flatIdentity) NarrowSearch(*asset.SearchFilter) bool { return i.SeesEveryAsset("view") }

func (i flatIdentity) MayUseSource(_ context.Context, source string) bool {
	return source != "" && i.Can("tool", "use") && i.SeesEveryAsset("view")
}

func (i flatIdentity) MayQuery(context.Context, string) bool { return i.SeesEveryAsset("query") }
