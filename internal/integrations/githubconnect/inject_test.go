package githubconnect

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeMinter struct {
	calls  []bool
	grants []string
	err    error
}

func (f *fakeMinter) Token(_ context.Context, grant string, write bool) (*Token, error) {
	f.calls = append(f.calls, write)
	f.grants = append(f.grants, grant)
	if f.err != nil {
		return nil, f.err
	}
	return &Token{Value: testToken}, nil
}

func TestInjectSetsTokenInMemoryOnly(t *testing.T) {
	m := &fakeMinter{}
	i := &Injector{minter: m}
	stored := map[string]any{"owner": "acme", "connection": testGrant}
	config := map[string]any{}
	for k, v := range stored {
		config[k] = v
	}

	keys, err := i.Inject(context.Background(), "github", config, false)
	require.NoError(t, err)
	assert.Equal(t, []string{"token"}, keys)
	assert.Equal(t, map[string]any{"owner": "acme", "token": testToken}, config)
	assert.Equal(t, []bool{false}, m.calls)
	assert.Equal(t, []string{testGrant}, m.grants)
	// The caller's stored copy is untouched.
	assert.Equal(t, map[string]any{"owner": "acme", "connection": testGrant}, stored)
}

func TestInjectWriteIsPassedThrough(t *testing.T) {
	m := &fakeMinter{}
	i := &Injector{minter: m}
	_, err := i.Inject(context.Background(), "github", map[string]any{"connection": testGrant}, true)
	require.NoError(t, err)
	assert.Equal(t, []bool{true}, m.calls)
}

func TestInjectWriteRefusedByBroker(t *testing.T) {
	m := &fakeMinter{err: &Error{Op: "mint token", Status: http.StatusForbidden, Message: "grant has no write set"}}
	i := &Injector{minter: m}
	_, err := i.Inject(context.Background(), "github", map[string]any{"connection": testGrant}, true)
	assert.ErrorContains(t, err, "does not allow changes")
	assert.NotContains(t, err.Error(), testGrant)
}

func TestInjectExplainsAMissingPermission(t *testing.T) {
	m := &fakeMinter{err: &Error{Op: "mint token", Status: http.StatusForbidden, Missing: []string{"contents"}, Message: "The GitHub App has read-only access. Grant it under Permissions & events."}}
	i := &Injector{minter: m}
	_, err := i.Inject(context.Background(), "github", map[string]any{"connection": testGrant}, true)
	require.Error(t, err)
	assert.Equal(t, "The GitHub App has read-only access. Grant it under Permissions & events.", err.Error())
	assert.NotContains(t, err.Error(), testGrant)
}

func TestInjectLeavesOthersAlone(t *testing.T) {
	m := &fakeMinter{}
	i := &Injector{minter: m}
	for name, tc := range map[string]struct {
		plugin string
		config map[string]any
		want   map[string]any
	}{
		"other plugin":  {"gitlab", map[string]any{"connection": testGrant}, map[string]any{"connection": testGrant}},
		"no connection": {"github", map[string]any{"token": "ghp_own"}, map[string]any{"token": "ghp_own"}},
		"own token":     {"github", map[string]any{"token": "ghp_own", "connection": testGrant}, map[string]any{"token": "ghp_own"}},
		"empty":         {"github", map[string]any{"connection": ""}, map[string]any{}},
	} {
		t.Run(name, func(t *testing.T) {
			keys, err := i.Inject(context.Background(), tc.plugin, tc.config, false)
			require.NoError(t, err)
			assert.Empty(t, keys)
			assert.Equal(t, tc.want, tc.config)
		})
	}
	assert.Empty(t, m.calls)
}

func TestInjectWithoutProviderFails(t *testing.T) {
	i := NewInjector(nil)
	config := map[string]any{"connection": testGrant}
	_, err := i.Inject(context.Background(), "github", config, false)
	assert.ErrorIs(t, err, ErrNotConfigured)
	_, hasToken := config["token"]
	assert.False(t, hasToken)

	// Without a connection nothing is needed from the broker.
	_, err = i.Inject(context.Background(), "github", map[string]any{"token": "ghp_own"}, false)
	assert.NoError(t, err)
}

func TestInjectRefusesMask(t *testing.T) {
	i := &Injector{minter: &fakeMinter{}}
	_, err := i.Inject(context.Background(), "github", map[string]any{"connection": "********"}, false)
	assert.ErrorContains(t, err, "not restored")
}

func TestInjectBrokerErrorCarriesNoCredential(t *testing.T) {
	i := &Injector{minter: &fakeMinter{err: errors.New("github broker: mint token: broker unreachable")}}
	config := map[string]any{"connection": testGrant}
	_, err := i.Inject(context.Background(), "github", config, false)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), testGrant)
	// A failed exchange leaves no token behind.
	b, _ := json.Marshal(config)
	assert.NotContains(t, string(b), "token")
}

// A connection's token is only ever sent to GitHub: someone who can edit or
// test a pipeline must not be able to point base_url at their own server
// and receive the token minted from another person's connection.
func TestInjectRefusesConnectionWithForeignBaseURL(t *testing.T) {
	for _, base := range []string{
		"https://attacker.example/api/v3",
		"https://api.github.com.attacker.example",
		"https://api.github.com@attacker.example",
		"http://api.github.com",
		"https://github.example.com/api/v3",
		"https://API.GITHUB.COM/../x",
		"  https://attacker.example  ",
		"https://api.github.com/x",
		"https://api.github.com:8443",
	} {
		m := &fakeMinter{}
		i := &Injector{minter: m}
		config := map[string]any{"owner": "acme", "connection": testGrant, "base_url": base}
		_, err := i.Inject(context.Background(), "github", config, false)
		require.Error(t, err, base)
		assert.Empty(t, m.calls, "no token is minted for %q", base)
		assert.NotContains(t, config, "token", base)
		assert.NotContains(t, err.Error(), testGrant)
	}
}

func TestInjectAllowsGitHubBaseURL(t *testing.T) {
	for _, base := range []any{nil, "", "https://api.github.com", "https://api.github.com/"} {
		m := &fakeMinter{}
		i := &Injector{minter: m}
		config := map[string]any{"owner": "acme", "connection": testGrant}
		if base != nil {
			config["base_url"] = base
		}
		_, err := i.Inject(context.Background(), "github", config, false)
		require.NoError(t, err, base)
		assert.Equal(t, testToken, config["token"], base)
	}
}

func TestInjectRefusesNonStringBaseURL(t *testing.T) {
	m := &fakeMinter{}
	i := &Injector{minter: m}
	config := map[string]any{"owner": "acme", "connection": testGrant, "base_url": 42}
	_, err := i.Inject(context.Background(), "github", config, false)
	require.Error(t, err)
	assert.Empty(t, m.calls)
}

type slugMinter struct{ slug string }

func (s slugMinter) Token(context.Context, string, bool) (*Token, error) {
	return &Token{Value: testToken, AppSlug: s.slug}, nil
}

// The plugin deletes only comments written by the App it names, so the name comes from Marmot with the token, never from the pipeline.
func TestInjectSetsTheAppSlugAndNothingElseCan(t *testing.T) {
	config := map[string]any{"connection": testGrant, "APP_SLUG": "someone-else"}
	_, err := (&Injector{minter: slugMinter{"marmot-acme"}}).Inject(context.Background(), "github", config, false)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"token": testToken, "app_slug": "marmot-acme"}, config)

	config = map[string]any{"connection": testGrant, "app_slug": "someone-else"}
	_, err = (&Injector{minter: slugMinter{}}).Inject(context.Background(), "github", config, false)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"token": testToken}, config)
}
