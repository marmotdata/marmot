package actions

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/pluginserve"
)

// catalog adds an asset to the catalog, from the harness's own pipeline when ours is set, and returns its MRN.
func (h *harness) catalog(kind, name string, metadata map[string]any, ours bool) string {
	h.t.Helper()
	id, mrn := uuid.NewString(), "mrn://asset/"+strings.ToLower(kind)+"/kubernetes/"+name
	data, err := json.Marshal(metadata)
	require.NoError(h.t, err)
	if metadata == nil {
		data = []byte(`{}`)
	}
	h.exec(`INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by) VALUES ($1, $2, $3, $4, '{Kubernetes}', $5, 'test')`, id, name, mrn, kind, data)
	if ours {
		h.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT $1, id FROM ingestion_schedules WHERE name = $2`, id, pipeline)
	}
	return mrn
}

func (h *harness) link(from, to, kind string) {
	h.t.Helper()
	event := uuid.NewString()
	h.exec(`INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES ($1, NOW(), 'COMPLETE', '{}')`, event)
	h.exec(`INSERT INTO lineage_edges (id, source_mrn, target_mrn, event_id, type) VALUES ($1, $2, $3, $4, $5)`, uuid.NewString(), from, to, event, kind)
}

// unapproved has the runner's policy let the label tool, risk 1 and reversible, run without approval.
func (h *harness) unapproved() {
	h.hub.policy("label", func(t *pluginserve.ToolSummary) { t.Approvals = 0 })
}

// overMCP is a request that nothing but the change itself holds back.
func (h *harness) overMCP(tool string) Request {
	req := h.request("bob", tool)
	req.Origin = Origin(OriginMCPCall, uuid.NewString())
	return req
}

func says(p *Proposal) []string {
	out := []string{}
	for _, e := range p.PathEvidence {
		out = append(out, e.Says)
	}
	return out
}

func TestWhatTheCatalogSaysManagesATarget(t *testing.T) {
	for name, tc := range map[string]struct {
		metadata map[string]any
		want     []string
	}{
		"nothing is known":                {nil, []string{}},
		"its plugin says nobody":          {map[string]any{"managed_by": []any{}, "labels": map[string]any{"argocd.argoproj.io/instance": "copied"}}, []string{}},
		"Argo CD, by its label":           {map[string]any{"labels": map[string]any{"argocd.argoproj.io/instance": "payments"}}, []string{"Argo CD (payments) manages it, by argocd.argoproj.io/instance"}},
		"Argo CD, by its annotation":      {map[string]any{"annotations": map[string]any{"argocd.argoproj.io/tracking-id": "payments:apps/Deployment:payments/api"}}, []string{"Argo CD (payments) manages it, by argocd.argoproj.io/tracking-id"}},
		"Flux":                            {map[string]any{"labels": map[string]any{"kustomize.toolkit.fluxcd.io/name": "apps"}}, []string{"Flux (apps) manages it, by kustomize.toolkit.fluxcd.io/name"}},
		"Helm":                            {map[string]any{"labels": map[string]any{"app.kubernetes.io/managed-by": "Helm"}}, []string{"Helm manages it, by app.kubernetes.io/managed-by"}},
		"compose, as its plugin lists it": {map[string]any{"managed_by": []any{map[string]any{"manager": "compose", "name": "media", "evidence": "label com.docker.compose.project", "source": "/srv/stacks/media/compose.yaml"}}}, []string{"Docker Compose (media) manages it, by label com.docker.compose.project"}},
		"a manager that cannot be read":   {map[string]any{"managed_by": []any{"?"}}, []string{"Something manages it"}},
		"a text of another plugin's":      {map[string]any{"managed_by": "Grace Hopper"}, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.unapproved()
			mrn := h.catalog("Deployment", "payments/api", tc.metadata, true)
			p := h.propose(h.overMCP("label"))
			assert.Equal(t, PathDirect, p.Path)
			assert.Equal(t, mrn, p.TargetMRN)
			assert.Equal(t, tc.want, says(p))
			if len(tc.want) == 0 {
				assert.Equal(t, StatusSucceeded, p.Status, "with nothing against it the runner's policy decides, as before")
				return
			}
			assert.Equal(t, StatusPending, p.Status, "a person looks at a change something else may undo")
			assert.Equal(t, 1, p.ApprovalsRequired)
			assert.Zero(t, h.executes())
			assert.Equal(t, "Something else manages its target", p.ApprovalReason)
			assert.Len(t, h.detail(p.ID, EventProposed)["path_evidence"], len(tc.want), "the log says why")
			h.logVerifies()
		})
	}
}

func TestWhatDeploysATargetIsEvidenceToo(t *testing.T) {
	h := newHarness(t)
	h.unapproved()
	api := h.catalog("Deployment", "payments/api", nil, true)
	app := h.catalog("Application", "argocd/payments", map[string]any{"repo_url": "https://bot:hunter2@github.com/acme/deploy.git", "path": "apps/payments"}, false)
	h.link(app, api, "DEPLOYS")
	p := h.propose(h.overMCP("label"))
	assert.Equal(t, []Evidence{{From: FromCatalog, Says: "Application argocd/payments deploys it from https://github.com/acme/deploy.git, folder apps/payments", Manager: "Application argocd/payments", About: api, Ref: app}}, p.PathEvidence)
	assert.Equal(t, StatusPending, p.Status)
}

func TestARestartOfAManagedTargetIsNotHeldBackByIt(t *testing.T) {
	h := newHarness(t)
	h.catalog("Deployment", "payments/api", map[string]any{"managed_by": []any{map[string]any{"manager": "compose", "name": "media"}}}, true)
	p := h.propose(h.overMCP("rollout_restart"))
	assert.NotEmpty(t, p.PathEvidence, "it is still said")
	assert.False(t, p.ManagedByOther())
	assert.Empty(t, p.ApprovalReason)
}

func TestTheTargetIsOneAssetOfItsOwnPipelineOrNotKnown(t *testing.T) {
	for name, tc := range map[string]struct {
		add  func(h *harness)
		want string
	}{
		"none":                          {func(*harness) {}, ""},
		"another pipeline's":            {func(h *harness) { h.catalog("Deployment", "payments/api", nil, false) }, ""},
		"another type":                  {func(h *harness) { h.catalog("StatefulSet", "payments/api", nil, true) }, ""},
		"another namespace":             {func(h *harness) { h.catalog("Deployment", "old-payments/api", nil, true) }, ""},
		"with the cluster's name first": {func(h *harness) { h.catalog("Deployment", "prod/payments/api", nil, true) }, "mrn://asset/deployment/kubernetes/prod/payments/api"},
		"two that fit": {func(h *harness) {
			h.catalog("Deployment", "prod/payments/api", nil, true)
			h.catalog("Deployment", "test/payments/api", nil, true)
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			tc.add(h)
			p := h.propose(h.request("bob", "scale"))
			assert.Equal(t, tc.want, p.TargetMRN)
			assert.Equal(t, StatusPending, p.Status)
		})
	}
}

// pullRequests has the plugin plan every change as one to a repository.
func (h *harness) pullRequests(repository string) {
	h.hub.plan = func(p *pluginsdk.ToolPlan) {
		p.Target, p.TargetKind = repository+":marmot/set-image", "github/pullrequest"
	}
}

func TestAChangeForAnotherAssetGoesToTheRepositoryThatDefinesIt(t *testing.T) {
	h := newHarness(t)
	api := h.catalog("Deployment", "payments/api", nil, false)
	app := h.catalog("Application", "argocd/payments", map[string]any{"repo_url": "git@github.com:acme/deploy.git"}, false)
	h.link(app, api, "DEPLOYS")
	req := h.request("bob", "scale")
	req.ForTarget = api

	h.pullRequests("acme/website")
	_, err := h.Propose(t.Context(), req)
	var r *Refusal
	require.ErrorAs(t, err, &r)
	assert.Contains(t, r.Message, "payments/api is defined in acme/deploy")
	var kind string
	require.NoError(t, h.pool.QueryRow(t.Context(), `SELECT kind FROM task_action_events ORDER BY seq DESC LIMIT 1`).Scan(&kind))
	assert.Equal(t, EventPathRefused, kind)

	h.pullRequests("Acme/Deploy")
	assert.Equal(t, PathDirect, h.propose(req).Path, "without knowing which host it is on, it is not said to be the one")
	h.catalog("Repository", "acme/deploy", map[string]any{"url": "https://github.com/acme/deploy"}, true)
	p := h.propose(req)
	assert.Equal(t, PathSource, p.Path)
	assert.Equal(t, api, p.ForTarget)
	assert.Len(t, p.PathEvidence, 1)

	req.ForTarget = "mrn://asset/deployment/kubernetes/nowhere"
	_, err = h.Propose(t.Context(), req)
	require.ErrorAs(t, err, &r)
}

func TestAClaimAboutAnotherAssetHidesNothingOfTheTarget(t *testing.T) {
	h := newHarness(t)
	h.unapproved()
	h.catalog("Deployment", "payments/api", map[string]any{"managed_by": []any{map[string]any{"manager": "helm", "name": "api"}}}, true)
	req := h.overMCP("label")
	req.ForTarget = h.catalog("Deployment", "payments/other", nil, false)
	p := h.propose(req)
	assert.Equal(t, PathDirect, p.Path)
	assert.True(t, p.ManagedByOther())
	assert.Equal(t, StatusPending, p.Status)
}

func TestAnApprovalIsForThePathThatWasShown(t *testing.T) {
	h := newHarness(t)
	mrn := h.catalog("Deployment", "payments/api", nil, true)
	p := h.propose(h.request("bob", "scale"))
	h.exec(`UPDATE assets SET metadata = '{"managed_by": [{"manager": "flux", "name": "apps"}]}' WHERE mrn = $1`, mrn)
	again, err := h.Replan(t.Context(), h.person("alice"), p.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"Flux (apps) manages it"}, says(again))
	assert.NotEqual(t, p.Version, again.Version)

	a, b := *again, *again
	b.PathEvidence = nil
	va, err := versionOf(&a)
	require.NoError(t, err)
	vb, err := versionOf(&b)
	require.NoError(t, err)
	assert.NotEqual(t, va, vb, "the evidence is part of what is approved")
}

func TestRepositoriesAreReadFromURLsAndNames(t *testing.T) {
	for in, want := range map[string]repository{
		"https://github.com/acme/deploy.git": {"github.com", "acme/deploy"}, "git@github.com:acme/deploy.git": {"github.com", "acme/deploy"}, "ssh://git@host:22/team/sub/repo": {"host", "team/sub/repo"},
		"acme/deploy": {"", "acme/deploy"}, "github.com/acme/deploy": {"github.com", "acme/deploy"}, "deploy": {}, "https://github.com/": {}, "": {},
	} {
		assert.Equal(t, want, repositoryOf(in), in)
	}
}

// Kubernetes workloads pay/ments-api and pay-ments/api have the same MRN, so the catalog holds one asset for both, named after one of them.
func TestTwoWorkloadsWithOneMRNAreNotTakenForEachOther(t *testing.T) {
	h := newHarness(t)
	mrn := h.catalog("Deployment", "prod/pay/ments-api", map[string]any{"managed_by": []any{map[string]any{"manager": "argocd", "name": "payments"}}}, true)
	planned := func(namespace, name string) *Proposal {
		req := h.request("bob", "scale")
		req.Params["namespace"], req.Params["name"] = namespace, name
		return h.propose(req)
	}
	p := planned("pay", "ments-api")
	assert.Equal(t, mrn, p.TargetMRN)
	assert.NotEmpty(t, p.PathEvidence)

	other := planned("pay-ments", "api")
	assert.Empty(t, other.TargetMRN)
	assert.Empty(t, other.PathEvidence)
	card, err := h.Card(t.Context(), h.principal("admin"), other)
	require.NoError(t, err)
	assert.Contains(t, card.How, "cannot tell which asset")
}

func TestAnAssetSaysWhatManagesIt(t *testing.T) {
	h := newHarness(t)
	mrn := h.catalog("Deployment", "payments/api", map[string]any{"managed_by": []any{map[string]any{"manager": "helm", "name": "api"}}}, true)
	bare := h.catalog("Deployment", "payments/web", nil, true)
	idOf := func(mrn string) (id string) {
		require.NoError(t, h.db.QueryRow(t.Context(), `SELECT id FROM assets WHERE mrn = $1`, mrn).Scan(&id))
		return id
	}
	got, err := h.ManagedBy(t.Context(), h.principal("bob"), idOf(mrn))
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "Helm (api)", got[0].Manager)
	got, err = h.ManagedBy(t.Context(), h.principal("bob"), idOf(bare))
	require.NoError(t, err)
	assert.Equal(t, []Evidence{}, got)
	_, err = h.ManagedBy(t.Context(), h.principal("bob"), uuid.NewString())
	require.ErrorIs(t, err, ErrMissingAsset)
}
