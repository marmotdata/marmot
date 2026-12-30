package tasks

import (
	"context"
	"errors"
	"testing"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/role"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
	"github.com/marmotdata/marmot/internal/core/user"
)

const systemAccountID = "sa-system"

type fakeUsers struct {
	byID map[string]*user.User
	err  error
}

func (f *fakeUsers) Get(_ context.Context, id string) (*user.User, error) {
	if f.err != nil {
		return nil, f.err
	}
	if u, ok := f.byID[id]; ok {
		return u, nil
	}
	return nil, errors.Join(errors.New("getting user"), user.ErrUserNotFound)
}

type fakeAccounts struct {
	byID map[string]*serviceaccount.ServiceAccount
	err  error
}

func (f *fakeAccounts) Get(_ context.Context, id string) (*serviceaccount.ServiceAccount, error) {
	if f.err != nil {
		return nil, f.err
	}
	if sa, ok := f.byID[id]; ok {
		return sa, nil
	}
	return nil, serviceaccount.ErrNotFound
}

func isSystem(sa *serviceaccount.ServiceAccount) bool { return sa.ID == systemAccountID }

// person is an active user whose one role holds permissions written "resource:action" in pairs.
func person(id string, permissions ...[2]string) *user.User {
	r := user.Role{Name: "user"}
	for _, p := range permissions {
		r.Permissions = append(r.Permissions, user.Permission{ResourceType: p[0], Action: p[1]})
	}
	return &user.User{ID: id, Username: id, Active: true, Roles: []user.Role{r}}
}

func admin(id string) *user.User {
	return &user.User{ID: id, Username: id, Active: true, Roles: []user.Role{{Name: auth.AdminRoleName}}}
}

func account(id, createdBy string, permissions ...[2]string) *serviceaccount.ServiceAccount {
	r := &role.Role{Name: "robots"}
	for _, p := range permissions {
		r.Permissions = append(r.Permissions, role.Permission{ResourceType: p[0], Action: p[1]})
	}
	sa := &serviceaccount.ServiceAccount{ID: id, Name: id, Active: true, Roles: []*role.Role{r}}
	if createdBy != "" {
		sa.CreatedBy = &createdBy
	}
	return sa
}

func userOwner(id string) *TaskOwner { return &TaskOwner{Type: RunAsUser, ID: id} }

func accountOwner(id string) *TaskOwner { return &TaskOwner{Type: RunAsServiceAccount, ID: id} }

func asUser(u *user.User) auth.Principal { return auth.NewUserPrincipal(u) }

func TestResolveIsAfreshOnEveryCall(t *testing.T) {
	users := &fakeUsers{byID: map[string]*user.User{"alice": person("alice", [2]string{"assets", "view"})}}
	a := NewFlatAccess(users, &fakeAccounts{}, isSystem)
	runAs := RunAs{Type: RunAsUser, ID: "alice", Name: "alice"}

	id, err := a.Resolve(t.Context(), runAs)
	if err != nil || !id.Can("assets", "view") || id.Principal().ID() != "alice" {
		t.Fatalf("an active user resolves to themselves with their permissions: %v", err)
	}

	users.byID["alice"] = person("alice")
	if id, err = a.Resolve(t.Context(), runAs); err != nil || id.Can("assets", "view") {
		t.Errorf("a permission taken away still applies on the next call (err %v)", err)
	}

	users.byID["alice"].Active = false
	if id, err = a.Resolve(t.Context(), runAs); !errors.Is(err, ErrRunAsUnavailable) || id != nil {
		t.Errorf("a deactivated user: identity %v, err %v, want ErrRunAsUnavailable", id, err)
	}

	delete(users.byID, "alice")
	if id, err = a.Resolve(t.Context(), runAs); !errors.Is(err, ErrRunAsUnavailable) || id != nil {
		t.Errorf("a removed user: identity %v, err %v, want ErrRunAsUnavailable", id, err)
	}
}

func TestResolveServiceAccount(t *testing.T) {
	inactive := account("sa-off", "alice")
	inactive.Active = false
	accounts := &fakeAccounts{byID: map[string]*serviceaccount.ServiceAccount{
		"sa":            account("sa", "alice", [2]string{"assets", "query"}),
		"sa-off":        inactive,
		systemAccountID: account(systemAccountID, "", [2]string{"assets", "query"}),
	}}
	a := NewFlatAccess(&fakeUsers{}, accounts, isSystem)

	id, err := a.Resolve(t.Context(), RunAs{Type: RunAsServiceAccount, ID: "sa", Name: "sa"})
	if err != nil {
		t.Fatal(err)
	}
	if p := id.Principal(); p.Type() != auth.PrincipalTypeServiceAccount || p.ID() != "sa" || p.IsAdmin() {
		t.Errorf("principal = %s %s, admin %v", p.Type(), p.ID(), p.IsAdmin())
	}
	if !id.Can("assets", "query") || id.Can("assets", "view") {
		t.Error("an account may do what its roles say and no more")
	}
	for _, gone := range []string{"sa-off", "sa-removed", systemAccountID} {
		if id, err := a.Resolve(t.Context(), RunAs{Type: RunAsServiceAccount, ID: gone, Name: gone}); !errors.Is(err, ErrRunAsUnavailable) || id != nil {
			t.Errorf("%s: identity %v, err %v, want ErrRunAsUnavailable", gone, id, err)
		}
	}
}

func TestResolveRefusesWhatCannotAct(t *testing.T) {
	anonymous := admin("00000000-0000-0000-0000-000000000000")
	anonymous.Username = anonymousUsername
	a := NewFlatAccess(&fakeUsers{byID: map[string]*user.User{"anon": anonymous}}, &fakeAccounts{}, isSystem)
	for _, runAs := range []RunAs{{}, {Type: "operator", ID: "x"}, {Type: RunAsUser, ID: "anon"}} {
		if id, err := a.Resolve(t.Context(), runAs); !errors.Is(err, ErrRunAsUnavailable) || id != nil {
			t.Errorf("%+v: identity %v, err %v, want ErrRunAsUnavailable", runAs, id, err)
		}
	}
}

// A run pauses its task on ErrRunAsUnavailable, so a database that is briefly away must not look like a removed user.
func TestResolveTellsAFailedLookupFromAMissingPrincipal(t *testing.T) {
	down := errors.New("connection refused")
	a := NewFlatAccess(&fakeUsers{err: down}, &fakeAccounts{err: down}, isSystem)
	for _, kind := range []string{RunAsUser, RunAsServiceAccount} {
		id, err := a.Resolve(t.Context(), RunAs{Type: kind, ID: "x"})
		if !errors.Is(err, down) || errors.Is(err, ErrRunAsUnavailable) || id != nil {
			t.Errorf("%s: identity %v, err %v, want the lookup's error alone", kind, id, err)
		}
	}
}

func TestMayRunAs(t *testing.T) {
	alices := account("sa", "alice")
	orphan := account("sa-orphan", "")
	system := account(systemAccountID, "alice")
	self := serviceAccountPrincipal
	manager := asUser(person("carol", [2]string{"service_accounts", "manage"}, [2]string{"tasks", "manage"}))

	for name, c := range map[string]struct {
		saver auth.Principal
		sa    *serviceaccount.ServiceAccount
		want  bool
	}{
		"the person who created it":              {asUser(person("alice")), alices, true},
		"an admin":                               {asUser(admin("root")), alices, true},
		"an admin, creator removed":              {asUser(admin("root")), orphan, true},
		"the account itself":                     {self(alices), alices, true},
		"someone else":                           {asUser(person("bob")), alices, false},
		"someone else who manages accounts":      {manager, alices, false},
		"anyone but an admin, creator removed":   {asUser(person("alice")), orphan, false},
		"a person without an id, no creator":     {asUser(person("")), orphan, false},
		"another account":                        {self(orphan), alices, false},
		"an account with the creator's id":       {self(account("alice", "")), alices, false},
		"the operator":                           {auth.NewOperatorPrincipal(), alices, false},
		"nobody":                                 {nil, alices, false},
		"an admin, no account":                   {asUser(admin("root")), nil, false},
		"an admin, a system account":             {asUser(admin("root")), system, false},
		"a system account's creator":             {asUser(person("alice")), system, false},
		"a system account as itself":             {self(system), system, false},
		"nobody, a system account":               {nil, system, false},
		"an admin, an account without an id":     {asUser(admin("root")), &serviceaccount.ServiceAccount{}, false},
		"an empty account as an account with no": {self(account("", "")), account("", ""), false},
	} {
		err := NewFlatAccess(nil, nil, isSystem).MayRunAs(t.Context(), c.saver, c.sa)
		if (err == nil) != c.want {
			t.Errorf("%s: err = %v, want allowed %v", name, err, c.want)
		}
		if err != nil && !errors.Is(err, ErrServiceAccountForbidden) {
			t.Errorf("%s: err = %v, want ErrServiceAccountForbidden", name, err)
		}
	}
}

func TestWithoutASystemCheckNoServiceAccountIsUsed(t *testing.T) {
	sa := account("sa", "alice")
	a := NewFlatAccess(&fakeUsers{}, &fakeAccounts{byID: map[string]*serviceaccount.ServiceAccount{"sa": sa}}, nil)
	if err := a.MayRunAs(t.Context(), asUser(admin("root")), sa); !errors.Is(err, ErrServiceAccountForbidden) {
		t.Errorf("MayRunAs = %v, want ErrServiceAccountForbidden", err)
	}
	if _, err := a.Resolve(t.Context(), RunAs{Type: RunAsServiceAccount, ID: "sa"}); !errors.Is(err, ErrRunAsUnavailable) {
		t.Errorf("Resolve = %v, want ErrRunAsUnavailable", err)
	}
}

func TestMayRead(t *testing.T) {
	task := &Task{Owner: userOwner("alice"), RunAs: RunAs{Type: RunAsUser, ID: "bob"}}
	asAccount := &Task{Owner: userOwner("alice"), RunAs: RunAs{Type: RunAsServiceAccount, ID: "sa"}}
	ownerless := &Task{RunAs: RunAs{Type: RunAsServiceAccount, ID: "sa"}}

	for name, c := range map[string]struct {
		viewer auth.Principal
		task   *Task
		want   bool
	}{
		"the owner":                                    {asUser(person("alice")), task, true},
		"the person it runs as":                        {asUser(person("bob")), task, true},
		"an admin":                                     {asUser(admin("root")), task, true},
		"a holder of tasks:read":                       {asUser(person("carol", [2]string{"tasks", "read"})), task, true},
		"an account holding tasks:read":                {serviceAccountPrincipal(account("other", "", [2]string{"tasks", "read"})), task, true},
		"someone who may see and change tasks":         {asUser(person("carol", [2]string{"tasks", "view"}, [2]string{"tasks", "manage"})), task, false},
		"someone else":                                 {asUser(person("carol")), task, false},
		"an account with the owner's id":               {serviceAccountPrincipal(account("alice", "")), task, false},
		"a person with the id of the account it is":    {asUser(person("sa")), asAccount, false},
		"the operator":                                 {auth.NewOperatorPrincipal(), task, false},
		"nobody":                                       {nil, task, false},
		"a person without an id, a task with no owner": {asUser(person("")), ownerless, false},
		"nobody, a task with no owner":                 {nil, ownerless, false},
		"an admin, no task":                            {asUser(admin("root")), nil, false},
	} {
		if got := NewFlatAccess(nil, nil, isSystem).MayRead(t.Context(), c.viewer, c.task); got != c.want {
			t.Errorf("%s: MayRead = %v, want %v", name, got, c.want)
		}
	}
}

func TestFlatIdentity(t *testing.T) {
	const mrn = "mrn://asset/table/postgres/orders"
	type answers struct{ can, sees, every, search, source, query bool }
	for name, c := range map[string]struct {
		principal auth.Principal
		want      answers
	}{
		"an admin":         {asUser(admin("root")), answers{true, true, true, true, true, true}},
		"assets:view":      {asUser(person("v", [2]string{"assets", "view"})), answers{sees: true, every: true, search: true}},
		"assets:query":     {asUser(person("q", [2]string{"assets", "query"})), answers{query: true}},
		"tool:use":         {asUser(person("t", [2]string{"tool", "use"})), answers{}},
		"an ordinary user": {asUser(person("u", [2]string{"tool", "use"}, [2]string{"assets", "view"})), answers{sees: true, every: true, search: true, source: true}},
		"ingestion:view":   {asUser(person("i", [2]string{"ingestion", "view"})), answers{can: true}},
		"no permission":    {asUser(person("n")), answers{}},
		"nobody":           {nil, answers{}},
	} {
		id := flatIdentity{principal: c.principal}
		sees, err := id.SeesAsset(t.Context(), "view", mrn)
		if err != nil {
			t.Errorf("%s: SeesAsset: %v", name, err)
		}
		got := answers{id.Can("ingestion", "view"), sees, id.SeesEveryAsset("view"), id.NarrowSearch(&asset.SearchFilter{}), id.MayUseSource(t.Context(), "warehouse"), id.MayQuery(t.Context(), "warehouse")}
		if got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
		if sees, _ := id.SeesAsset(t.Context(), "view", ""); sees {
			t.Errorf("%s: sees an asset with no MRN", name)
		}
		if id.MayUseSource(t.Context(), "") {
			t.Errorf("%s: may use a source with no name", name)
		}
	}
}

func TestValidationErrorTellsASecretApart(t *testing.T) {
	err := error(&ValidationError{Field: "prompt", Message: "looks like it holds a password", Err: ErrSecretRefused})
	if !errors.Is(err, ErrSecretRefused) || err.Error() != "prompt: looks like it holds a password" {
		t.Errorf("err = %v", err)
	}
	if errors.Is(&ValidationError{Field: "prompt", Message: "is required"}, ErrSecretRefused) {
		t.Error("an ordinary problem reads as a refused secret")
	}
}
