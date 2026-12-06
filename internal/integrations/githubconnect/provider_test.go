package githubconnect

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type prefixProvider struct {
	prefix     string
	configured bool
	minted     []string
}

func (p *prefixProvider) Session(context.Context, string, string, bool) (string, error) {
	return "", nil
}
func (p *prefixProvider) Redeem(context.Context, string) (*Redemption, error) { return nil, nil }
func (p *prefixProvider) Token(_ context.Context, grant string, _ bool) (*Token, error) {
	p.minted = append(p.minted, grant)
	return &Token{Value: p.prefix + "token"}, nil
}
func (p *prefixProvider) GrantPrefix() string                      { return p.prefix }
func (p *prefixProvider) Configured(context.Context) (bool, error) { return p.configured, nil }

// A pipeline keeps working whichever provider is the default now: each grant goes back to the provider that issued it.
func TestProvidersRouteGrantsByPrefix(t *testing.T) {
	app := &prefixProvider{prefix: "mga1."}
	broker := &prefixProvider{prefix: "mgg1."}
	p := &Providers{App: app, Fallback: broker}

	tok, err := p.Token(context.Background(), "mgg1.x.y", false)
	require.NoError(t, err)
	assert.Equal(t, "mgg1.token", tok.Value)
	tok, err = p.Token(context.Background(), "mga1.x.y", false)
	require.NoError(t, err)
	assert.Equal(t, "mga1.token", tok.Value)
	_, err = p.Token(context.Background(), "ghp_notagrant", false)
	assert.ErrorIs(t, err, ErrNotConfigured)

	// New connects go through the instance's App once it is set up, Marmot's otherwise.
	_, kind, err := p.Active(context.Background())
	require.NoError(t, err)
	assert.Equal(t, KindMarmot, kind)
	app.configured = true
	_, kind, _ = p.Active(context.Background())
	assert.Equal(t, KindApp, kind)

	_, kind, _ = (&Providers{App: &prefixProvider{prefix: "mga1."}}).Active(context.Background())
	assert.Equal(t, KindNone, kind)
}
