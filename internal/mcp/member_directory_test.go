package mcp

import (
	"context"
	"testing"

	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// directoryUsers holds one person and counts how often the tools ask for people by name.
type directoryUsers struct {
	user.Service
	lookups int
}

var alice = &user.User{ID: "6a1f0c2e-1d1b-4f7a-9c55-000000000001", Username: "alice", Name: "Alice Example"}

func (d *directoryUsers) GetUserByUsername(_ context.Context, name string) (*user.User, error) {
	d.lookups++
	if name == alice.Username {
		return alice, nil
	}
	return nil, user.ErrUserNotFound
}

func (d *directoryUsers) Get(_ context.Context, id string) (*user.User, error) {
	d.lookups++
	if id == alice.ID {
		return alice, nil
	}
	return nil, user.ErrUserNotFound
}

func (d *directoryUsers) FindSimilarUsernames(context.Context, string, int) ([]string, error) {
	d.lookups++
	return []string{alice.Username}, nil
}

func (d *directoryUsers) List(context.Context, user.Filter) ([]*user.User, int, error) {
	d.lookups++
	return []*user.User{alice}, 1, nil
}

func directoryContext(perms map[string]bool) (*ToolContext, *directoryUsers) {
	users := &directoryUsers{}
	tc := readContext(&readAssets{})
	tc.principal = stubPrincipal{permissions: perms}
	tc.userService = users
	tc.teamService = memberTeams{}
	return tc, users
}

// readerPerms is what the MCP route itself asks for, which doesn't open the member directory.
var readerPerms = map[string]bool{"assets:view": true, "glossary:view": true, "teams:view": true}

func TestPeopleAreFoundByNameOnlyWithDirectoryAccess(t *testing.T) {
	tc, users := directoryContext(readerPerms)
	for name, res := range map[string]func() string{
		"explore_teams by username": func() string {
			r, _, err := tc.exploreTeams(context.Background(), nil, ExploreTeamsInput{Username: "alic"})
			require.NoError(t, err)
			return resultText(t, r)
		},
		"find_ownership by username": func() string {
			r, _, err := tc.findOwnership(context.Background(), nil, FindOwnershipInput{Username: "alice"})
			require.NoError(t, err)
			return resultText(t, r)
		},
		"find_ownership by user id": func() string {
			r, _, err := tc.findOwnership(context.Background(), nil, FindOwnershipInput{UserID: alice.ID})
			require.NoError(t, err)
			return resultText(t, r)
		},
		"search by owner": func() string {
			r, _, err := tc.search(context.Background(), nil, SearchInput{Owner: "alice"})
			require.NoError(t, err)
			return resultText(t, r)
		},
	} {
		out := res()
		assert.NotContains(t, out, "Alice Example", name)
		assert.NotContains(t, out, `user "alice"`, "%s suggests no usernames", name)
	}
	assert.Zero(t, users.lookups, "people are never looked up by name for a caller without directory access")

	for _, perm := range []string{"users:view", "assets:manage", "glossary:manage", "teams:manage", "ingestion:manage"} {
		tc, _ := directoryContext(map[string]bool{"assets:view": true, "glossary:view": true, "teams:view": true, perm: true})
		r, _, err := tc.exploreTeams(context.Background(), nil, ExploreTeamsInput{Username: "alice"})
		require.NoError(t, err)
		assert.Contains(t, resultText(t, r), "Alice Example", "%s opens the member directory", perm)
	}
}

func TestDirectoryRefusalNamesEveryPermissionThatOpensIt(t *testing.T) {
	tc, _ := directoryContext(readerPerms)
	r, _, err := tc.exploreTeams(context.Background(), nil, ExploreTeamsInput{Username: "alice"})
	require.NoError(t, err)
	out := resultText(t, r)
	require.Contains(t, out, "Error ("+codePermission+")", "the refusal is the permission error")
	for _, p := range directoryPermissions {
		assert.Contains(t, out, p[0]+":"+p[1], "the refusal names %s:%s, which would open the member directory", p[0], p[1])
	}
}
