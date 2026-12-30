package auth

import (
	"context"
	"errors"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	jwt "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

type fixedAudience struct {
	p     Principal
	err   error
	asked []string
}

func (f *fixedAudience) Audience(_ context.Context, teamID string) (Principal, error) {
	f.asked = append(f.asked, teamID)
	return f.p, f.err
}

func inProcess() context.Context { return origin.WithAssistant(context.Background()) }

func chatClaims(t *testing.T, svc Service, u *user.User, team string) *Claims {
	t.Helper()
	token, err := svc.GenerateChatToken(context.Background(), u, team, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	c, err := svc.ValidateToken(inProcess(), token)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Whatever carries a chat token in from outside gets nothing with it, and nothing that measures a sign-in finds one in it.
func TestAChatTokenOnlyWorksInsideTheProcess(t *testing.T) {
	svc := NewService(&mockRepo{}, nil)
	alice := &user.User{ID: "u1", Username: "alice", Active: true}
	token, err := svc.GenerateChatToken(context.Background(), alice, "", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ValidateToken(context.Background(), token); !errors.Is(err, ErrChatToken) {
		t.Errorf("over the network: %v", err)
	}
	c, err := svc.ValidateToken(inProcess(), token)
	if err != nil {
		t.Fatal(err)
	}
	if c.ClientID != ChatClientID || c.AuthMethod != AuthMethodChat || c.ChatAudience == nil || *c.ChatAudience != "" || c.Subject != "u1" {
		t.Errorf("claims = %+v", c)
	}
	if SignedInRecently(c.SignInTime(), time.Now()) || SignedInRecently(c.SignInTime(), c.IssuedTime()) {
		t.Error("a chat token counts as a recent sign-in")
	}
	if life := c.ExpiresAt.Sub(c.IssuedAt.Time); life != time.Minute {
		t.Errorf("it lasts %s", life)
	}
	if err := svc.RevokeToken(context.Background(), token); err != nil {
		t.Errorf("signing it out: %v", err)
	}
}

func TestAChatTokenIsNotIssued(t *testing.T) {
	svc := NewService(&mockRepo{}, nil)
	alice := &user.User{ID: "u1", Username: "alice", Active: true}
	for name, c := range map[string]struct {
		u    *user.User
		team string
		ttl  time.Duration
	}{
		"to nobody":                  {nil, "", time.Minute},
		"to someone with no id":      {&user.User{Active: true}, "", time.Minute},
		"to someone deactivated":     {&user.User{ID: "u1"}, "", time.Minute},
		"for longer than a turn":     {alice, "", ChatTokenTTL + time.Second},
		"for no time":                {alice, "", 0},
		"for a team that is no team": {alice, "everyone", time.Minute},
		"for a blank team":           {alice, " ", time.Minute},
	} {
		if token, err := svc.GenerateChatToken(context.Background(), c.u, c.team, c.ttl); err == nil || token != "" {
			t.Errorf("%s: issued, err %v", name, err)
		}
	}
}

// A chat token with any claim missing or wrong is refused, never read as something that may do more.
func TestAChatTokenWithAWrongClaimIsRefused(t *testing.T) {
	svc := NewService(&mockRepo{}, nil).(*service)
	alice := &user.User{ID: "u1", Username: "alice", Active: true, Roles: []user.Role{{Name: AdminRoleName}}}
	users := &mockUserService{getFn: func(context.Context, string) (*user.User, error) { return alice, nil }}
	everything := &fixedAudience{p: NewUserPrincipal(alice)}
	resolver := NewResolver(users, WithAudience(everything))
	team, blank, bad := uuid.NewString(), " ", "not-a-team"
	good := *chatClaims(t, svc, alice, team)
	for name, change := range map[string]func(*Claims){
		"no audience":        func(c *Claims) { c.ChatAudience = nil },
		"a blank audience":   func(c *Claims) { c.ChatAudience = &blank },
		"a bad audience":     func(c *Claims) { c.ChatAudience = &bad },
		"no client":          func(c *Claims) { c.ClientID = "" },
		"another client":     func(c *Claims) { c.ClientID = "claude" },
		"no method":          func(c *Claims) { c.AuthMethod = "" },
		"a session's method": func(c *Claims) { c.AuthMethod = AuthMethodLocal },
		"only an audience":   func(c *Claims) { c.ClientID, c.AuthMethod = "", "" },
		"only the client":    func(c *Claims) { c.AuthMethod, c.ChatAudience = "", nil },
		"only the method":    func(c *Claims) { c.ClientID, c.ChatAudience = "", nil },
		"a grant":            func(c *Claims) { c.GrantID = "g" },
		"the operator":       func(c *Claims) { c.PrincipalType = string(PrincipalTypeOperator) },
		"a service account":  func(c *Claims) { c.PrincipalType = string(PrincipalTypeServiceAccount) },
		"no session epoch":   func(c *Claims) { c.SessionEpoch = "" },
		"no sign-in time":    func(c *Claims) { c.AuthTime = nil },
		"a sign-in time":     func(c *Claims) { c.AuthTime = jwt.NewNumericDate(time.Now()) },
		"no issue time":      func(c *Claims) { c.IssuedAt = nil },
		"no expiry":          func(c *Claims) { c.ExpiresAt = nil },
		"a day to live":      func(c *Claims) { c.ExpiresAt = jwt.NewNumericDate(time.Now().Add(TokenTTL)) },
	} {
		t.Run(name, func(t *testing.T) {
			c := good
			change(&c)
			key, err := svc.GetSigningKey(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, &c).SignedString(key)
			if err != nil {
				t.Fatal(err)
			}
			for where, ctx := range map[string]context.Context{"in the process": inProcess(), "over the network": context.Background()} {
				if _, err := svc.ValidateToken(ctx, token); !errors.Is(err, ErrChatToken) {
					t.Errorf("%s: %v", where, err)
				}
			}
			if p, err := resolver.Resolve(inProcess(), &c); !errors.Is(err, ErrChatToken) || p != nil {
				t.Errorf("resolved to %v, %v", p, err)
			}
		})
	}
	if len(everything.asked) != 0 {
		t.Errorf("an audience was asked for: %v", everything.asked)
	}
}

func TestAChatTokenFollowsThePersonAndTheAudience(t *testing.T) {
	svc := NewService(&mockRepo{}, nil)
	alice := &user.User{ID: "u1", Username: "alice", Active: true, Roles: []user.Role{{Name: AdminRoleName}}}
	users := &mockUserService{getFn: func(context.Context, string) (*user.User, error) { u := *alice; return &u, nil }}
	team := uuid.NewString()
	direct, channel := chatClaims(t, svc, alice, ""), chatClaims(t, svc, alice, team)

	reader := audience{teamID: team, permissions: []string{"assets:view"}}
	aud := &fixedAudience{p: reader}
	p, err := NewResolver(users, WithAudience(aud)).Resolve(inProcess(), channel)
	if err != nil || !IsNarrowed(p) || p.IsAdmin() || !p.HasPermission("assets", "view") || p.HasPermission("assets", "manage") {
		t.Fatalf("in a channel: %v, %v", p, err)
	}
	if !slices.Equal(aud.asked, []string{team}) {
		t.Errorf("asked for %v", aud.asked)
	}
	p, err = NewResolver(users).Resolve(inProcess(), direct)
	if err != nil || IsNarrowed(p) || !p.IsAdmin() {
		t.Fatalf("in a direct message: %v, %v", p, err)
	}

	for name, r := range map[string]Resolver{
		"nothing to ask":                  NewResolver(users),
		"an audience that cannot be read": NewResolver(users, WithAudience(&fixedAudience{p: NewUserPrincipal(alice), err: errors.New("database down")})),
		"an audience that is not there":   NewResolver(users, WithAudience(&fixedAudience{})),
	} {
		if p, err := r.Resolve(inProcess(), channel); err == nil || p != nil {
			t.Errorf("%s: %v, %v", name, p, err)
		}
	}

	r := NewResolver(users, WithAudience(aud))
	now := time.Now()
	alice.SessionsInvalidatedAt = &now
	for _, c := range []*Claims{direct, channel} {
		if _, err := r.Resolve(inProcess(), c); !errors.Is(err, ErrSessionRevoked) {
			t.Errorf("after signing out everywhere: %v", err)
		}
	}
	alice.SessionsInvalidatedAt, alice.Active = nil, false
	for _, c := range []*Claims{direct, channel} {
		if _, err := r.Resolve(inProcess(), c); !errors.Is(err, ErrUserInactive) {
			t.Errorf("after being deactivated: %v", err)
		}
	}
}

// everyPermission is each permission there is, and one there is not.
func everyPermission(t *testing.T, db *pgxpool.Pool) []string {
	t.Helper()
	rows, err := db.Query(t.Context(), `SELECT resource_type || ':' || action FROM permissions ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(all) < 20 {
		t.Fatalf("permissions = %v, %v", all, err)
	}
	return append(all, "no_such:thing")
}

func userWith(role string, permissions []string) *user.User {
	r := user.Role{Name: role}
	for _, key := range permissions {
		resource, action, _ := strings.Cut(key, ":")
		r.Permissions = append(r.Permissions, user.Permission{ResourceType: resource, Action: action})
	}
	return &user.User{ID: "u1", Username: "alice", Active: true, Roles: []user.Role{r}}
}

// For every permission there is, a narrowed person holds it only when they and their audience both do, however it is read.
func TestNarrowNeverExceedsEitherSide(t *testing.T) {
	all := everyPermission(t, pgtest.TempDB(t))
	some := func() []string {
		return slices.DeleteFunc(slices.Clone(all[:len(all)-1]), func(string) bool { return rand.IntN(2) == 0 }) //nolint:gosec // not a secret
	}
	for range 200 {
		asker, team := some(), some()
		for _, sides := range []struct{ asker, audience Principal }{
			{NewUserPrincipal(userWith("user", asker)), audience{permissions: team, roles: []string{"user"}}},
			{NewUserPrincipal(userWith(AdminRoleName, asker)), audience{permissions: team}},
			{NewUserPrincipal(userWith("user", asker)), audience{permissions: team, admin: true, roles: []string{AdminRoleName}}},
			{NewUserPrincipal(userWith(AdminRoleName, asker)), audience{permissions: team, admin: true, roles: []string{AdminRoleName}}},
			{NewUserPrincipal(userWith("user", asker)), NewUserPrincipal(userWith("user", team))},
			{NewUserPrincipal(userWith(AdminRoleName, asker)), nil},
			{NewUserPrincipal(userWith("user", asker)), audience{}},
		} {
			p := Narrow(sides.asker, sides.audience)
			admin := sides.asker.IsAdmin() && sides.audience != nil && sides.audience.IsAdmin()
			again := NewUserPrincipal(p.AsUser())
			if p.IsAdmin() != admin || again.IsAdmin() != admin || slices.Contains(p.Roles(), AdminRoleName) != admin {
				t.Fatalf("admin = %v, from the user %v, roles %v, want %v", p.IsAdmin(), again.IsAdmin(), p.Roles(), admin)
			}
			listed := p.Permissions()
			for _, key := range all {
				resource, action, _ := strings.Cut(key, ":")
				want := sides.audience != nil && sides.asker.HasPermission(resource, action) && sides.audience.HasPermission(resource, action)
				if got := p.HasPermission(resource, action); got != want {
					t.Fatalf("%s = %v, want %v", key, got, want)
				}
				if again.HasPermission(resource, action) != want {
					t.Fatalf("%s read from the user is not %v", key, want)
				}
				if slices.Contains(listed, key) && !want || !slices.Contains(listed, key) && want && !admin {
					t.Fatalf("%s listed is %v, want %v", key, slices.Contains(listed, key), want)
				}
			}
		}
	}
	if Narrow(nil, audience{admin: true}) != nil {
		t.Error("nobody became somebody")
	}
}

func TestNarrowLeavesThePersonAsTheyWere(t *testing.T) {
	u := userWith(AdminRoleName, []string{"assets:view", "assets:manage"})
	p := Narrow(NewUserPrincipal(u), audience{permissions: []string{"assets:view"}})
	if p.ID() != "u1" || p.Type() != PrincipalTypeUser || p.AuditSubject() != "user:alice" || p.AsUser().ID != "u1" {
		t.Errorf("they are recorded as %s %s", p.Type(), p.AuditSubject())
	}
	if len(u.Roles) != 1 || u.Roles[0].Name != AdminRoleName || len(u.Roles[0].Permissions) != 2 {
		t.Errorf("their own roles changed: %+v", u.Roles)
	}
}

func TestATeamsAudienceIsWhatEveryMemberMayDo(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	role := func(name string, permissions ...string) {
		exec(`INSERT INTO roles (name, description) VALUES ($1, '')`, name)
		exec(`INSERT INTO role_permissions (role_id, permission_id) SELECT r.id, p.id FROM roles r, permissions p WHERE r.name = $1 AND p.resource_type || ':' || p.action = ANY($2)`, name, permissions)
	}
	role("reader", "assets:view", "glossary:view", "teams:view")
	role("writer", "assets:view", "assets:manage")
	person := func(name string, roles ...string) string {
		id := uuid.NewString()
		exec(`INSERT INTO users (id, username, name) VALUES ($1, $2, $2)`, id, name)
		exec(`INSERT INTO user_roles (user_id, role_id) SELECT $1, id FROM roles WHERE name = ANY($2)`, id, roles)
		return id
	}
	ann, ben, ada, ada2, none := person("ann", "reader"), person("ben", "writer", "reader"), person("ada", "admin"), person("ada2", "admin"), person("none")
	team := func(members ...string) string {
		id := uuid.NewString()
		exec(`INSERT INTO teams (id, name) VALUES ($1::uuid, $1::text)`, id)
		for _, m := range members {
			exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual')`, id, m)
		}
		return id
	}
	f := NewFlatAudience(db)
	check := func(name, id string, admin bool, want ...string) {
		t.Helper()
		p, err := f.Audience(ctx, id)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if p.IsAdmin() != admin || !admin && !slices.Equal(p.Permissions(), want) {
			t.Errorf("%s: admin %v, %v", name, p.IsAdmin(), p.Permissions())
		}
		for _, key := range everyPermission(t, db) {
			resource, action, _ := strings.Cut(key, ":")
			if p.HasPermission(resource, action) != (admin || slices.Contains(want, key)) {
				t.Errorf("%s: %s is %v", name, key, p.HasPermission(resource, action))
			}
		}
	}
	mixed := team(ann, ben)
	check("a reader and a writer", mixed, false, "assets:view", "glossary:view", "teams:view")
	check("someone who may do nothing", team(ben, none), false)
	check("an admin and a reader", team(ada, ann), false, "assets:view", "glossary:view", "teams:view")
	check("admins alone", team(ada, ada2), true)

	exec(`UPDATE users SET active = false WHERE id = $1`, ann)
	check("only active members count", mixed, false, "assets:manage", "assets:view", "glossary:view", "teams:view")
	exec(`UPDATE roles SET deleted_at = NOW() WHERE name = 'writer'`)
	check("a deleted role gives nothing", mixed, false, "assets:view", "glossary:view", "teams:view")

	closed, err := pgxpool.New(ctx, db.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	for name, c := range map[string]struct {
		f    *FlatAudience
		team string
	}{
		"an empty team":              {f, team()},
		"a team nobody active is in": {f, team(ann)},
		"a team that is gone":        {f, uuid.NewString()},
		"no team":                    {f, ""},
		"not a team":                 {f, "everyone"},
		"no database":                {NewFlatAudience(nil), mixed},
		"a database that is down":    {NewFlatAudience(closed), mixed},
	} {
		if p, err := c.f.Audience(ctx, c.team); !errors.Is(err, ErrAudience) || p != nil {
			t.Errorf("%s: %v, %v", name, p, err)
		}
	}
}
