package dataquery

import (
	"context"
	"errors"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

type ctxKey struct{}

// identityRunner records the context each call reached the plugin with.
type identityRunner struct{ seen []any }

func (r *identityRunner) PlanQuery(ctx context.Context, _ string, _ map[string]any, _ pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	r.seen = append(r.seen, ctx.Value(ctxKey{}))
	return &pluginsdk.QueryPlan{}, nil
}

func (r *identityRunner) ExecuteQuery(ctx context.Context, _ string, _ map[string]any, _ pluginsdk.QueryRequest) (pluginsdk.QueryStream, error) {
	r.seen = append(r.seen, ctx.Value(ctxKey{}))
	return nil, errors.New("not run")
}

func (r *identityRunner) Status() []plugin.InstanceStatus { return nil }

// Each plan and execute of a query on a local source carries the
// pipeline's identity, minted for whoever the query is for; a source that
// cannot sign in fails before the plugin is called.
func TestLocalQueriesCarryThePipelinesIdentity(t *testing.T) {
	runner := &identityRunner{}
	var actors []string
	l := localRunner{runner: runner, pluginID: "athena", config: map[string]any{}, identity: func(ctx context.Context, actor string) (context.Context, error) {
		actors = append(actors, actor)
		return context.WithValue(ctx, ctxKey{}, "minter"), nil
	}}
	req := pluginsdk.QueryRequest{Statement: "SELECT 1", Identity: "user:jane"}
	_, err := l.plan(context.Background(), "", req)
	require.NoError(t, err)
	_, _ = l.execute(context.Background(), "q1", "", req)
	assert.Equal(t, []any{"minter", "minter"}, runner.seen)
	assert.Equal(t, []string{"user:jane", "user:jane"}, actors)

	l.identity = func(context.Context, string) (context.Context, error) { return nil, errors.New("no issuer") }
	_, err = l.plan(context.Background(), "", req)
	require.ErrorContains(t, err, "no issuer")
	assert.Len(t, runner.seen, 2, "the plugin is not called")
}
