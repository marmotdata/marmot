//go:build (linux && (amd64 || arm64)) || darwin

package approvals_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/community/approvals"
	"github.com/marmotdata/marmot/internal/plugin/sandbox"
	"github.com/marmotdata/marmot/internal/plugin/sigstore/sigstoretest"
)

const identity = "github.com/" + sourceRepo

func approve(t *testing.T, m *approvals.Manager, ref string) *approvals.Record {
	t.Helper()
	review, err := m.Resolve(context.Background(), ref, identity)
	require.NoError(t, err)
	rec, err := m.Approve(context.Background(), approvals.ApproveRequest{Ref: ref, Identity: identity, Digest: review.Digest, Permissions: review.Permissions}, "admin")
	require.NoError(t, err)
	return rec
}

func TestResolveShowsTheReviewWithoutRunningAnything(t *testing.T) {
	e := newEnv(t)
	img := e.push("0.1.0", manifestYAML(t), goodSigner())
	m := e.manager()

	review, err := m.Resolve(context.Background(), img.ref, identity)
	require.NoError(t, err)
	assert.Equal(t, pluginID, review.ID)
	assert.Equal(t, "0.1.0", review.Version)
	assert.Equal(t, img.digest, review.Digest)
	assert.Equal(t, approvals.TierUnlisted, review.Tier)
	assert.True(t, review.SignatureVerified)
	assert.Equal(t, ownerID, review.Repository.OwnerID)
	assert.Equal(t, repositoryID, review.Repository.ID)
	assert.Equal(t, "https://github.com/"+sourceRepo, review.Repository.URL)
	assert.Equal(t, ".github/workflows/release.yml", review.Workflow)
	assert.Equal(t, fixturePermissions(t), review.Permissions)
	assert.Contains(t, review.Lines, "Connects to the host you set in its host setting (on the port the setting names or the usual port of an http, https, ws or wss address, otherwise 5432)")
	assert.Contains(t, review.Lines, "Reads files at the path you set in its path setting")
	assert.Len(t, review.Warnings, 1, "an image named directly is not in the registry")
	assert.Equal(t, []approvals.Notice{{Kind: approvals.NoticeUnlisted, Value: sourceRepo}}, review.Notices, "each warning has its notice by kind")
	_, err = e.registry.Get(pluginID)
	assert.Error(t, err, "resolving registers nothing")

	t.Run("an image is resolved only with the repository that signs it", func(t *testing.T) {
		_, err := m.Resolve(context.Background(), img.ref, "")
		require.ErrorContains(t, err, "--identity github.com/<owner>/<repo>")
	})
	t.Run("another repository's identity is refused", func(t *testing.T) {
		_, err := m.Resolve(context.Background(), img.ref, "github.com/mallory/marmot-plugin-warehouse")
		require.ErrorContains(t, err, "does not verify")
	})
	t.Run("an unsigned image is refused", func(t *testing.T) {
		unsigned := e.push("0.1.1", manifestYAML(t), nil)
		_, err := m.Resolve(context.Background(), unsigned.ref, identity)
		require.ErrorContains(t, err, "no Sigstore signature")
	})
	t.Run("an image signed from a branch is refused", func(t *testing.T) {
		s := goodSigner()
		s.Ref = "refs/heads/main"
		branch := e.push("0.1.2", manifestYAML(t), s)
		_, err := m.Resolve(context.Background(), branch.ref, identity)
		require.ErrorContains(t, err, "does not verify")
	})
}

type runsFixture struct {
	svc    runs.Service
	assets asset.Service
}

func newRunsFixture(t *testing.T, e *env, m *approvals.Manager) runsFixture {
	t.Helper()
	rec := recorderStub{}
	assets := asset.NewService(asset.NewPostgresRepository(e.cfg.DB, rec))
	lineageService := lineage.NewService(lineage.NewPostgresRepository(e.cfg.DB), assets)
	glossaryService := glossary.NewService(glossary.NewPostgresRepository(e.cfg.DB, rec))
	svc := runs.NewService(runs.NewPostgresRepository(e.cfg.DB), assets, lineageService, glossaryService, nil, rec)
	svc.SetCommunityApprovals(m)
	return runsFixture{svc: svc, assets: assets}
}

// communityRun runs the approved plugin as a pipeline the way the scheduler does and writes what it found through the run service.
func communityRun(t *testing.T, m *approvals.Manager, reg *plugin.Registry, db runsFixture, pipeline string, config map[string]any) error {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, m.EnsureCurrent(ctx, pluginID))
	source, err := reg.GetSource(pluginID)
	require.NoError(t, err)
	run, err := m.RunFor(ctx, pipeline, pluginID, config)
	if err != nil {
		return err
	}
	ctx = sandbox.WithRun(ctx, run)
	validated, err := plugin.ValidateConfig(ctx, source, config)
	if err != nil {
		return err
	}
	result, err := source.Discover(ctx, validated)
	if err != nil {
		return err
	}
	pluginRun, err := db.svc.StartRunAs(ctx, pipeline, pluginID, "admin", "schedule:"+pipeline, validated)
	require.NoError(t, err)
	var inputs []runs.CreateAssetInput
	for _, a := range result.Assets {
		inputs = append(inputs, runs.CreateAssetInput{Name: *a.Name, MRN: a.MRN, Type: a.Type, Providers: a.Providers, Description: a.Description})
	}
	_, err = db.svc.ProcessEntities(ctx, pluginRun.RunID, inputs, nil, nil, nil, nil, pipeline, pluginID)
	require.NoError(t, db.svc.CompleteRun(ctx, pluginRun.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
	return err
}

func TestApproveRunUpdateAndRemove(t *testing.T) {
	e := newEnv(t)
	img := e.push("0.1.0", manifestYAML(t), goodSigner())
	m := e.manager()
	ctx := context.Background()

	rec := approve(t, m, img.ref)
	assert.Equal(t, pluginID, rec.ID)
	assert.Equal(t, img.digest, rec.Digest)
	assert.Equal(t, "admin", rec.ApprovedBy)
	assert.True(t, rec.Enabled)
	entry, err := e.registry.Get(pluginID)
	require.NoError(t, err)
	assert.Equal(t, pluginID, entry.Meta.ID)
	_, isCommunity := entry.Source.(*plugin.CommunitySource)
	assert.True(t, isCommunity, "an approved plugin runs sandboxed")

	t.Run("approving it again is refused", func(t *testing.T) {
		_, err := m.Approve(ctx, approvals.ApproveRequest{Ref: img.ref, Identity: identity, Digest: img.digest, Permissions: fixturePermissions(t)}, "admin")
		require.ErrorIs(t, err, approvals.ErrExists)
	})

	db := newRunsFixture(t, e, m)

	t.Run("a run lands its assets as the plugin's community contribution", func(t *testing.T) {
		require.NoError(t, communityRun(t, m, e.registry, db, "orders", map[string]any{}))
		stored, err := db.assets.GetByMRN(ctx, "mrn://table/warehouse/orders")
		require.NoError(t, err)
		contributions, err := db.assets.Contributions(ctx, stored.ID)
		require.NoError(t, err)
		require.Len(t, contributions, 1)
		assert.Equal(t, asset.RoleCommunity, contributions[0].Role)
	})

	t.Run("a local path needs the owner's allowance before the plugin starts", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "orders.txt")
		require.NoError(t, os.WriteFile(path, []byte("Orders from the file"), 0o600))
		err := communityRun(t, m, e.registry, db, "orders-file", map[string]any{"path": path})
		var approval *sandbox.ApprovalError
		require.ErrorAs(t, err, &approval)
		assert.Equal(t, path, approval.Approve)
		assert.Contains(t, err.Error(), "Pipeline orders-file needs approval to read "+path)
		needs, err := m.Needs(ctx, "orders-file", pluginID, map[string]any{"path": path})
		require.NoError(t, err)
		assert.Equal(t, []sandbox.Need{{Kind: sandbox.NeedPath, Value: path}}, needs.Needs, "a form can ask for the path before the run")

		_, err = m.Confirm(ctx, "orders-file", pluginID, approvals.AllowanceChange{Paths: []string{path}}, "owner")
		require.NoError(t, err)
		needs, err = m.Needs(ctx, "orders-file", pluginID, map[string]any{"path": path})
		require.NoError(t, err)
		assert.Empty(t, needs.Needs)
		require.NoError(t, communityRun(t, m, e.registry, db, "orders-file", map[string]any{"path": path}))
		allowed, err := m.Allowances(ctx, "orders-file", pluginID)
		require.NoError(t, err)
		require.Len(t, allowed.Paths, 1)
		assert.Equal(t, "owner", allowed.Paths[0].ConfirmedBy)
	})

	t.Run("a private endpoint needs the owner's allowance before the plugin starts", func(t *testing.T) {
		err := communityRun(t, m, e.registry, db, "orders-local", map[string]any{"host": "localhost"})
		require.ErrorContains(t, err, "Pipeline orders-local needs approval to connect to localhost:5432")
		needs, err := m.Needs(ctx, "orders-local", pluginID, map[string]any{"host": "localhost"})
		require.NoError(t, err)
		assert.Equal(t, []sandbox.Need{{Kind: sandbox.NeedHost, Value: "localhost:5432"}}, needs.Needs)
		assert.True(t, needs.PrivateHostsAllowed)
		_, err = m.Confirm(ctx, "orders-local", pluginID, approvals.AllowanceChange{Hosts: []string{"localhost:5432"}}, "owner")
		require.NoError(t, err)
		needs, err = m.Needs(ctx, "orders-local", pluginID, map[string]any{"host": "localhost"})
		require.NoError(t, err)
		assert.Empty(t, needs.Needs)
		needs, err = m.Needs(ctx, "orders-other", pluginID, map[string]any{"host": "localhost"})
		require.NoError(t, err)
		assert.Len(t, needs.Needs, 1, "an allowance belongs to its own pipeline")
		require.NoError(t, communityRun(t, m, e.registry, db, "orders-local", map[string]any{"host": "localhost"}))

		t.Run("changing the host drops the confirmation", func(t *testing.T) {
			err := communityRun(t, m, e.registry, db, "orders-local", map[string]any{"host": "127.0.0.1"})
			require.ErrorContains(t, err, "needs approval to connect to 127.0.0.1:5432")
			allowed, err := m.Allowances(ctx, "orders-local", pluginID)
			require.NoError(t, err)
			assert.Empty(t, allowed.Hosts, "the old host's confirmation is gone")
			err = communityRun(t, m, e.registry, db, "orders-local", map[string]any{"host": "localhost"})
			require.ErrorContains(t, err, "needs approval to connect to localhost:5432", "changing it back asks again")
		})
	})

	t.Run("an update shows what grew and needs its own approval", func(t *testing.T) {
		grown := strings.Replace(manifestYAML(t), "  files:", "  capabilities: [documentation]\n  files:", 1)
		next := e.push("0.2.0", grown, goodSigner())
		review, err := m.ResolveUpdate(ctx, pluginID, next.ref)
		require.NoError(t, err)
		require.NotNil(t, review.Growth)
		assert.Equal(t, []pluginsdk.Capability{pluginsdk.CapabilityDocumentation}, review.Growth.Capabilities)
		assert.Equal(t, img.digest, review.Installed.Digest)

		// The binary still declares the old permissions, so the update is refused once Marmot asks the binary itself.
		_, err = m.ApproveUpdate(ctx, pluginID, approvals.UpdateRequest{Ref: next.ref, Digest: review.Digest, Permissions: review.Permissions}, "admin")
		require.ErrorIs(t, err, approvals.ErrChanged)
		current, err := m.Get(ctx, pluginID)
		require.NoError(t, err)
		assert.Equal(t, img.digest, current.Digest, "a refused update leaves the approved version")

		same := e.push("0.3.0", manifestYAML(t), goodSigner())
		review, err = m.ResolveUpdate(ctx, pluginID, same.ref)
		require.NoError(t, err)
		assert.Nil(t, review.Growth)
		updated, err := m.ApproveUpdate(ctx, pluginID, approvals.UpdateRequest{Ref: same.ref, Digest: review.Digest, Permissions: review.Permissions}, "admin")
		require.NoError(t, err)
		assert.Equal(t, "0.3.0", updated.Version)
		assert.Equal(t, same.digest, updated.Digest)
	})

	t.Run("an update signed by a recreated repository is refused", func(t *testing.T) {
		s := goodSigner()
		s.RepositoryID = "999999"
		other := e.push("0.4.0", manifestYAML(t), s)
		_, err := m.ResolveUpdate(ctx, pluginID, other.ref)
		require.Error(t, err)
	})

	// GitHub frees an account's name when it is renamed, so someone else can register the old name, recreate the repository under it and sign releases from the same owner/name; the update is held to the owner and repository IDs pinned at approval.
	t.Run("an update from a renamed and re-registered account is refused and the pinned IDs stay", func(t *testing.T) {
		before, err := m.Get(ctx, pluginID)
		require.NoError(t, err)
		require.Equal(t, ownerID, before.OwnerID)
		require.Equal(t, repositoryID, before.RepositoryID)

		// The signature is checked against the pinned IDs, so the pinned ID the new signer lacks is the one named.
		for name, c := range map[string]struct {
			signer *sigstoretest.Signer
			pinned string
		}{
			"new owner and repository": {&sigstoretest.Signer{Repository: sourceRepo, OwnerID: "990001", RepositoryID: "990002"}, repositoryID},
			"new owner only":           {&sigstoretest.Signer{Repository: sourceRepo, OwnerID: "990001", RepositoryID: repositoryID}, ownerID},
		} {
			t.Run(name, func(t *testing.T) {
				taken := e.push("0.5.0", manifestYAML(t), c.signer)
				_, err := m.ResolveUpdate(ctx, pluginID, taken.ref)
				require.ErrorContains(t, err, "does not verify")
				assert.Contains(t, err.Error(), `"`+c.pinned+`"`)

				_, err = m.ApproveUpdate(ctx, pluginID, approvals.UpdateRequest{Ref: taken.ref, Digest: taken.digest, Permissions: fixturePermissions(t)}, "admin")
				require.Error(t, err, "approving without a review is refused too")

				after, err := m.Get(ctx, pluginID)
				require.NoError(t, err)
				assert.Equal(t, before.Digest, after.Digest)
				assert.Equal(t, ownerID, after.OwnerID)
				assert.Equal(t, repositoryID, after.RepositoryID)
			})
		}
	})

	t.Run("remove takes it out of the registry and refuses its runs", func(t *testing.T) {
		require.NoError(t, m.Remove(ctx, pluginID, "admin"))
		_, err := e.registry.Get(pluginID)
		assert.Error(t, err)
		_, err = m.ApprovedPermissions(ctx, pluginID)
		require.ErrorIs(t, err, approvals.ErrNotApproved)
		require.ErrorIs(t, m.EnsureCurrent(ctx, pluginID), approvals.ErrNotApproved)
		allowed, err := m.Allowances(ctx, "orders-file", pluginID)
		require.NoError(t, err)
		assert.Empty(t, allowed.Paths, "its allowances go with it")
		events, err := m.Events(ctx, pluginID, 20)
		require.NoError(t, err)
		var actions []string
		for _, ev := range events {
			actions = append(actions, ev.Action)
		}
		assert.Equal(t, []string{approvals.ActionRemoved, approvals.ActionUpdated, approvals.ActionRefused, approvals.ActionApproved}, actions)
	})
}

func TestApprovalRefusesAnythingOtherThanWhatWasReviewed(t *testing.T) {
	e := newEnv(t)
	img := e.push("0.1.0", manifestYAML(t), goodSigner())
	m := e.manager()
	ctx := context.Background()

	t.Run("another digest", func(t *testing.T) {
		_, err := m.Approve(ctx, approvals.ApproveRequest{Ref: img.ref, Identity: identity, Digest: "sha256:" + strings.Repeat("0", 64), Permissions: fixturePermissions(t)}, "admin")
		require.ErrorIs(t, err, approvals.ErrChanged)
	})
	t.Run("other permissions", func(t *testing.T) {
		fewer := fixturePermissions(t)
		fewer.Files = nil
		_, err := m.Approve(ctx, approvals.ApproveRequest{Ref: img.ref, Identity: identity, Digest: img.digest, Permissions: fewer}, "admin")
		require.ErrorIs(t, err, approvals.ErrChanged)
	})
	t.Run("a binary that declares other permissions than its image", func(t *testing.T) {
		lying := e.push("0.2.0", strings.Replace(manifestYAML(t), "  files:\n    - from_config: path\n", "", 1), goodSigner())
		review, err := m.Resolve(ctx, lying.ref, identity)
		require.NoError(t, err)
		_, err = m.Approve(ctx, approvals.ApproveRequest{Ref: lying.ref, Identity: identity, Digest: review.Digest, Permissions: review.Permissions}, "admin")
		require.ErrorIs(t, err, approvals.ErrChanged)
		_, err = e.registry.Get(pluginID)
		assert.Error(t, err)
	})
	got, err := m.Get(ctx, pluginID)
	require.NoError(t, err)
	assert.Nil(t, got, "nothing was approved")
}

func TestAllowlist(t *testing.T) {
	e := newEnv(t)
	img := e.push("0.1.0", manifestYAML(t), goodSigner())
	list := filepath.Join(t.TempDir(), "allowlist")
	require.NoError(t, os.WriteFile(list, []byte("# approved by security\n"+pluginID+"@sha256:"+strings.Repeat("a", 64)+"\n"), 0o600))
	e.settings.Allowlist = list
	m := e.manager()
	ctx := context.Background()

	_, err := m.Approve(ctx, approvals.ApproveRequest{Ref: img.ref, Identity: identity, Digest: img.digest, Permissions: fixturePermissions(t)}, "admin")
	require.ErrorIs(t, err, approvals.ErrNotAllowed)
	assert.Contains(t, err.Error(), "plugins.community.allowlist")
	assert.False(t, m.AllowedByOperator(ctx, pluginID, img.digest))
	review, err := m.Resolve(ctx, img.ref, identity)
	require.NoError(t, err, "a plugin the allowlist leaves out can still be reviewed")
	assert.Contains(t, review.Notices, approvals.Notice{Kind: approvals.NoticeNotAllowed})

	require.NoError(t, os.WriteFile(list, []byte(pluginID+"@"+img.digest+"\n"), 0o600))
	approve(t, m, img.ref)
	assert.True(t, m.AllowedByOperator(ctx, pluginID, img.digest))

	t.Run("a malformed line is an error, never a wider list", func(t *testing.T) {
		require.NoError(t, os.WriteFile(list, []byte(pluginID+"\n"), 0o600))
		_, err := approvals.LoadAllowlist(ctx, list, nil)
		require.ErrorContains(t, err, "line 1")
	})
}

func TestDisabledAndUnsandboxed(t *testing.T) {
	e := newEnv(t)
	img := e.push("0.1.0", manifestYAML(t), goodSigner())
	ctx := context.Background()
	request := approvals.ApproveRequest{Ref: img.ref, Identity: identity, Digest: img.digest, Permissions: fixturePermissions(t)}

	t.Run("off by default", func(t *testing.T) {
		e.settings.Enabled = false
		m := e.manager()
		_, err := m.Approve(ctx, request, "admin")
		require.ErrorIs(t, err, approvals.ErrDisabled)
		assert.Contains(t, err.Error(), "plugins.community.enabled")
		_, err = m.ApprovedPermissions(ctx, pluginID)
		require.ErrorIs(t, err, approvals.ErrDisabled)
		assert.False(t, m.Status().Ready)
	})

	t.Run("refused when the sandbox self-test fails", func(t *testing.T) {
		e.settings.Enabled = true
		cfg := e.cfg
		cfg.Settings = e.settings
		cfg.Probe = func() sandbox.Status {
			return sandbox.Status{Level: sandbox.LevelUnavailable, Reason: "Landlock is not available"}
		}
		m := approvals.New(cfg)
		_, err := m.Approve(ctx, request, "admin")
		require.ErrorIs(t, err, approvals.ErrSandbox)
		assert.Contains(t, err.Error(), "Landlock is not available")
		status := m.Status()
		assert.True(t, status.Enabled)
		assert.False(t, status.Ready)
		assert.Contains(t, status.Reason, "Landlock")
		_, err = m.RunFor(ctx, "orders", pluginID, nil)
		require.ErrorIs(t, err, approvals.ErrSandbox)
	})

	t.Run("says when plugin limits are best-effort", func(t *testing.T) {
		e.settings.Enabled = true
		cfg := e.cfg
		cfg.Settings = e.settings
		cfg.Probe = func() sandbox.Status {
			return sandbox.Status{Level: sandbox.LevelRestricted, Resources: sandbox.ResourcesWatchdog, ResourcesReason: "the cgroup filesystem is read-only here"}
		}
		status := approvals.New(cfg).Status()
		assert.True(t, status.Ready, "best-effort limits do not stop community plugins: %s", status.Reason)
		assert.Equal(t, "watchdog", status.ResourceLimits)
		assert.Equal(t, "the cgroup filesystem is read-only here", status.ResourceLimitsReason)

		cfg.Probe = func() sandbox.Status {
			return sandbox.Status{Level: sandbox.LevelNamespaces, Resources: sandbox.ResourcesCgroup}
		}
		status = approvals.New(cfg).Status()
		assert.Equal(t, "cgroup", status.ResourceLimits)
		assert.Empty(t, status.ResourceLimitsReason)
	})

	t.Run("refused below the operator's minimum level", func(t *testing.T) {
		e.settings.Sandbox.Minimum = "namespaces"
		cfg := e.cfg
		cfg.Settings = e.settings
		cfg.Probe = func() sandbox.Status {
			return sandbox.Status{Level: sandbox.LevelRestricted, Reason: "no user namespaces"}
		}
		_, err := approvals.New(cfg).Approve(ctx, request, "admin")
		require.ErrorIs(t, err, approvals.ErrSandbox)
		assert.Contains(t, err.Error(), "plugins.community.sandbox.minimum")
	})
}
