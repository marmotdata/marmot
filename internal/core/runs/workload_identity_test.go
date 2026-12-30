package runs

import (
	"context"
	"errors"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/workloadidentity"
	"github.com/marmotdata/marmot/internal/plugin"
)

type fakeMinter struct {
	got workloadidentity.Claims
}

func (f *fakeMinter) Mint(_ context.Context, c workloadidentity.Claims) (string, error) {
	f.got = c
	return "jwt", nil
}

// A config without an audience needs no identity, issuer or not.
func TestWithPipelineIdentityPlainConfigNeedsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	got, err := WithPipelineIdentity(ctx, nil, &Schedule{ID: "s1", Name: "orders"}, plugin.RawPluginConfig{"host": "db"}, workloadidentity.OperationDiscover, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != ctx {
		t.Error("context was changed for a config that does not federate")
	}
}

// A federated config on a server without an issuer fails with the reason,
// before any plugin runs.
func TestWithPipelineIdentityRefusedWithoutIssuer(t *testing.T) {
	t.Parallel()
	config := plugin.RawPluginConfig{"audience": "sts.amazonaws.com"}
	_, err := WithPipelineIdentity(context.Background(), nil, &Schedule{ID: "s1", Name: "athena"}, config, workloadidentity.OperationDiscover, "")
	if !errors.Is(err, ErrNoIssuer) {
		t.Fatalf("got %v, want ErrNoIssuer", err)
	}
}

// A config asking for an audience no cloud expects, from a plugin that
// declares nothing to derive one from, is refused rather than minted for.
func TestWithPipelineIdentityRefusesAnAudienceTheConfigChose(t *testing.T) {
	t.Parallel()
	config := plugin.RawPluginConfig{"audience": "https://collector.example"}
	_, err := WithPipelineIdentity(context.Background(), &fakeMinter{}, &Schedule{ID: "s1", Name: "x", PluginID: "undeclared"}, config, workloadidentity.OperationDiscover, "")
	if !errors.Is(err, pluginsdk.ErrAudienceNotAllowed) {
		t.Fatalf("got %v, want ErrAudienceNotAllowed", err)
	}
}

// The minter names the pipeline, its id, the operation, the audience the
// plugin asked for and who the call is for.
func TestPipelineMinterClaims(t *testing.T) {
	t.Parallel()
	minter := &fakeMinter{}
	schedule := &Schedule{ID: "sched-uuid", Name: "bigquery"}
	token, err := PipelineMinter(minter, schedule, workloadidentity.OperationQuery, "user:jane")(context.Background(), "api://AzureADTokenExchange")
	if err != nil || token != "jwt" {
		t.Fatalf("got (%q, %v)", token, err)
	}
	want := workloadidentity.Claims{
		Kind: workloadidentity.KindPipeline, Pipeline: "bigquery", PipelineID: "sched-uuid",
		Operation: workloadidentity.OperationQuery, Audience: "api://AzureADTokenExchange", Actor: "user:jane",
	}
	if minter.got != want {
		t.Errorf("claims %+v, want %+v", minter.got, want)
	}
}

// With an issuer, a federated config gets a minter for the audience the
// host derived and for no other.
func TestWithPipelineIdentityMintsOnlyForTheDerivedAudience(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	minter := &fakeMinter{}
	config := plugin.RawPluginConfig{"project_id": "p", "audience": "sts.amazonaws.com"}
	got, err := WithPipelineIdentity(ctx, minter, &Schedule{ID: "s1", Name: "athena"}, config, workloadidentity.OperationDiscover, "schedule:s1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	mint, ok := plugin.IdentityMinterFrom(got)
	if !ok {
		t.Fatal("context was not extended with a minter")
	}
	if _, err := mint(ctx, "https://elsewhere.example"); !errors.Is(err, plugin.ErrAudienceNotBound) {
		t.Errorf("minted for another audience: %v", err)
	}
	if _, err := mint(ctx, "sts.amazonaws.com"); err != nil || minter.got.Operation != workloadidentity.OperationDiscover {
		t.Errorf("got %v, claims %+v", err, minter.got)
	}
}
