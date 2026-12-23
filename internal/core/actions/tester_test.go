package actions

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
)

// Written by somebody who did not build this, from the plan. Each of these fails when what it is named for does not hold.

func (h *harness) rulesOf(name string) []*StandingRule {
	h.t.Helper()
	rules, err := h.StandingRules(h.t.Context(), h.principal(name))
	require.NoError(h.t, err)
	return rules
}

func (h *harness) logText() string {
	h.t.Helper()
	var all string
	require.NoError(h.t, h.pool.QueryRow(h.t.Context(), `SELECT COALESCE(string_agg(body, E'\n' ORDER BY seq), '') FROM task_action_events`).Scan(&all))
	return all
}

// The target approved here is not deployment/payments/api: it only looks like it.
func TestTesterARuleFromALookalikeTargetDoesNotCoverTheRealOne(t *testing.T) {
	h := newStanding(t)
	h.hub.plan = func(p *pluginsdk.ToolPlan) { p.Target += "\u200b" }
	p := h.propose(h.request("bob", "scale"))
	_, err := h.ApproveWith(t.Context(), h.person("alice"), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
	assert.ErrorIs(t, err, ErrNotInAdvance)
	h.hub.plan = nil
	assert.Equal(t, StatusPending, h.propose(h.request("bob", "scale")).Status, "nobody ever approved a change to this target")
}

func TestTesterTheSentenceNamesEveryParameterThatIsFree(t *testing.T) {
	h := newStanding(t)
	req := h.request("bob", "label")
	req.Params["value"] = "api"
	p := h.propose(req)
	can, err := h.Can(t.Context(), h.signIn("alice", time.Minute), p.ID)
	require.NoError(t, err)
	said := can[p.ID].Says
	_, err = h.ApproveWith(t.Context(), h.person("alice"), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
	require.NoError(t, err)

	req = h.request("bob", "label")
	req.Params["value"] = "something else entirely"
	if next := h.propose(req); next.Status == StatusSucceeded {
		assert.Contains(t, said, "value", "another value ran without asking, so the person had to be told it may differ")
	}
}

// Both assets that fit are managed, so whichever it is, something else manages it.
func TestTesterATargetThatCouldBeEitherOfTwoManagedAssetsIsAskedAbout(t *testing.T) {
	managed := map[string]any{"managed_by": []any{map[string]any{"manager": "argocd", "name": "payments"}}}
	setUp := func(t *testing.T) *harness {
		h := newStanding(t)
		h.catalog("Deployment", "prod/payments/api", managed, true)
		h.catalog("Deployment", "test/payments/api", managed, true)
		return h
	}
	t.Run("a rule", func(t *testing.T) {
		h := setUp(t)
		p := h.propose(h.request("bob", "scale"))
		_, err := h.ApproveWith(t.Context(), h.person("alice"), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
		require.ErrorIs(t, err, ErrNotInAdvance)
	})
	t.Run("a policy that asks for no approval", func(t *testing.T) {
		h := setUp(t)
		h.unapproved()
		assert.Equal(t, StatusPending, h.propose(h.overMCP("label")).Status)
	})
}

// A day is not always 24 hours where the database's time zone has summer time.
func TestTesterDontAskAgainWorksWhereClocksGoForward(t *testing.T) {
	h := newStanding(t)
	cfg := h.pool.Config()
	cfg.ConnConfig.RuntimeParams["timezone"] = "Europe/London"
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	defer pool.Close()
	h.pool = pool
	h.Service = h.server(h.hub)
	h.clock = time.Date(2027, 3, 10, 12, 0, 0, 0, time.UTC)

	p := h.propose(h.request("bob", "scale"))
	can, err := h.Can(t.Context(), h.signIn("alice", time.Minute), p.ID)
	require.NoError(t, err)
	require.True(t, can[p.ID].DontAskAgain.Allowed)
	_, err = h.ApproveWith(t.Context(), h.person("alice"), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
	require.NoError(t, err, "Can said it could be done")
}

func TestTesterWithdrawingARuleBringsTheQuestionBackAfterTwoPressesAtOnce(t *testing.T) {
	h := newStanding(t)
	ctx := context.Background()
	a, b := h.propose(h.request("bob", "scale")), h.propose(h.request("bob", "scale"))
	// The log's lock holds both back after each has saved its rule
	tx, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	_, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, actionLogLockID)
	require.NoError(t, err)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, p := range []*Proposal{a, b} {
		who := h.person("alice")
		wg.Go(func() { _, errs[i] = h.ApproveWith(ctx, who, p.ID, p.Version, ApproveOptions{DontAskAgain: true}) })
	}
	require.Eventually(t, func() bool {
		var n int
		err := h.pool.QueryRow(ctx, `SELECT COUNT(*) FROM pg_locks l JOIN pg_database d ON d.oid = l.database WHERE d.datname = current_database() AND l.locktype IN ('advisory', 'transactionid', 'tuple') AND NOT l.granted`).Scan(&n)
		return err == nil && n >= 2
	}, 10*time.Second, 20*time.Millisecond)
	require.NoError(t, tx.Commit(ctx))
	wg.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])

	assert.Len(t, h.rulesOf("alice"), 1, "one person said one thing about one tool on one target")
	require.NoError(t, h.Withdraw(ctx, h.person("alice"), h.rulesOf("alice")[0].ID))
	assert.Equal(t, StatusPending, h.propose(h.request("bob", "scale")).Status)
}

func TestTesterTheLogSaysWhenARuleWasReplaced(t *testing.T) {
	h := newStanding(t)
	first := h.dontAsk("alice", "scale")
	// Something asks for a look, so the same person says it again
	h.exec(`UPDATE ingestion_schedules SET config = '{"context": "production"}'`)
	second := h.dontAsk("alice", "scale")
	require.NotEqual(t, first.ID, second.ID)
	var revoked bool
	require.NoError(t, h.pool.QueryRow(t.Context(), `SELECT revoked_at IS NOT NULL FROM action_rules WHERE id::text = $1`, first.ID).Scan(&revoked))
	require.True(t, revoked)
	ended := false
	for _, line := range strings.Split(h.logText(), "\n") {
		ended = ended || strings.Contains(line, `"kind":"`+EventRuleRevoked+`"`) && strings.Contains(line, first.ID)
	}
	assert.True(t, ended, "the first rule ended and the log never says so")
}

func TestTesterWhoMayNotViewAssetsIsNotToldOfThem(t *testing.T) {
	h := newStanding(t)
	api := h.catalog("Deployment", "payments/api", nil, true)
	h.link(h.catalog("Application", "argocd/secret-project", map[string]any{"repo_url": "https://github.com/acme/secret-repo"}, false), api, "DEPLOYS")
	p := h.propose(h.request("bob", "scale"))
	blind := auth.NewUserPrincipal(&user.User{ID: h.users["bob"].ID, Username: "bob", Active: true, Roles: []user.Role{{Name: "x", Permissions: []user.Permission{{ResourceType: "tool", Action: "use"}}}}})

	seen, err := h.Get(t.Context(), blind, p.ID)
	require.NoError(t, err)
	data, err := json.Marshal(seen)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "secret-", "the change")
	card, err := h.Card(t.Context(), blind, seen)
	require.NoError(t, err)
	assert.NotContains(t, strings.Join(card.Lines(seen), "\n"), "secret-", "its card")
	es, err := h.Events(t.Context(), blind, p.ID)
	require.NoError(t, err)
	data, err = json.Marshal(es)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "secret-", "its log")
}

// The Kubernetes plugin links a service to each workload behind it, service first: stopping the workload stops the service.
func TestTesterACardDoesNotOverlookTheServiceInFrontOfADeployment(t *testing.T) {
	h := newHarness(t)
	api := h.catalog("Deployment", "payments/api", nil, true)
	h.link(h.catalog("Service", "payments/checkout", nil, true), api, "EXPOSES")
	p := h.propose(h.request("bob", "scale"))
	lines := strings.Join(h.card(p).Lines(p), "\n")
	assert.NotContains(t, lines, "Depends on it: nothing")
	assert.Contains(t, lines, "payments/checkout")
}

// The database plugins link the table that holds a foreign key to the one it points at.
func TestTesterACardGetsAForeignKeyTheRightWayRound(t *testing.T) {
	h := newHarness(t)
	h.hub.plan = func(p *pluginsdk.ToolPlan) { p.Target, p.TargetKind = "shop.orders", "postgresql/table" }
	orders := h.catalog("Table", "shop.orders", nil, true)
	h.link(orders, h.catalog("Table", "shop.customers", nil, true), "FOREIGN_KEY")
	p := h.propose(h.request("bob", "scale"))
	require.Equal(t, orders, p.TargetMRN)
	assert.NotContains(t, strings.Join(h.card(p).Lines(p), "\n"), "Depends on it: shop.customers", "orders depends on customers, not the other way round")
}

func TestTesterNoSecretOfARepositorysAddressIsShownOrLogged(t *testing.T) {
	for name, url := range map[string]string{
		"a user and a password":   "https://bot:hunter2@git.example.com/acme/deploy.git",
		"a password with a slash": "https://bot:x/hunter2@git.example.com/acme/deploy.git",
		"no scheme":               "bot:hunter2@git.example.com/acme/deploy.git",
		"a token in the query":    "https://git.example.com/acme/deploy.git?private_token=hunter2",
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			api := h.catalog("Deployment", "payments/api", nil, true)
			h.link(h.catalog("Application", "argocd/payments", map[string]any{"repo_url": url}, false), api, "DEPLOYS")
			p := h.propose(h.request("bob", "scale"))
			assert.NotContains(t, strings.Join(h.card(p).Lines(p), "\n"), "hunter2", "the card")

			h.pullRequests("acme/website")
			req := h.request("bob", "scale")
			req.Params["name"], req.ForTarget = "web", api
			_, err := h.Propose(t.Context(), req)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "hunter2", "the refusal")
			assert.NotContains(t, h.logText(), "hunter2", "the log, which nothing can be taken out of")
		})
	}
}

func TestTesterTheSameNameOnAnotherGitHostIsAnotherRepository(t *testing.T) {
	h := newHarness(t)
	h.exec(`UPDATE ingestion_schedules SET plugin_id = 'github'`)
	api := h.catalog("Deployment", "payments/api", map[string]any{"managed_by": []any{map[string]any{"manager": "flux", "source": "https://gitlab.example.com/acme/deploy.git"}}}, false)
	h.pullRequests("acme/deploy")
	req := h.request("bob", "scale")
	req.ForTarget = api
	out, err := h.Propose(t.Context(), req)
	if err != nil {
		return
	}
	assert.NotEqual(t, PathSource, out.Proposal.Path, "nothing in that repository defines the asset")
	assert.NotContains(t, h.card(out.Proposal).How, "which defines")
}

// for_target is what a model says, so what is known of that asset is never told as if it were the target's.
func TestTesterAClaimAboutAnotherAssetPutsNoWordsAboutTheTarget(t *testing.T) {
	h := newHarness(t)
	h.catalog("Deployment", "payments/api", nil, true)
	req := h.request("bob", "scale")
	req.ForTarget = h.catalog("Deployment", "payments/unrelated", map[string]any{"managed_by": []any{map[string]any{"manager": "helm", "name": "elsewhere"}}}, true)
	p := h.propose(req)
	for _, line := range h.card(p).Lines(p) {
		if strings.Contains(line, "Helm") {
			assert.Contains(t, line, "unrelated", "it reads as if Helm managed payments/api")
		}
	}
}

func TestTesterACardDoesNotPromiseToUndoWhatNeverHappenedOrNobodyKnows(t *testing.T) {
	h := newHarness(t)
	p := h.propose(h.request("bob", "scale"))
	_, err := h.Reject(t.Context(), h.person("alice"), p.ID, "no")
	require.NoError(t, err)
	assert.NotEqual(t, "Can be undone afterwards.", h.card(h.reload(p.ID)).Undo, "declined")

	p = h.propose(h.request("bob", "scale"))
	h.exec(`UPDATE task_action_proposals SET status = 'failed', error_code = 'outcome_unknown', finished_at = NOW() WHERE id = $1`, p.ID)
	assert.NotEqual(t, "Can be undone afterwards.", h.card(h.reload(p.ID)).Undo, "it may have run, and Undo is refused")
}

func TestTesterADenyOfAToolThatReadsIsKeptOrNotTaken(t *testing.T) {
	h := newStanding(t)
	var id string
	require.NoError(t, h.pool.QueryRow(t.Context(), `SELECT id::text FROM ingestion_schedules`).Scan(&id))
	rule, err := h.Deny(t.Context(), h.person("alice"), id, "workload_status", "")
	if err != nil {
		return
	}
	require.Equal(t, "Marmot never uses workload status through k8s.", rule.Says)
	_, err = h.Propose(t.Context(), h.request("bob", "workload_status"))
	assert.Error(t, err, "Marmot said it never uses it")
}

// A change from before paths were kept says nothing of what manages its target, which is not the same as nothing.
func TestTesterAChangeFromBeforePathsWereKeptMakesNoRule(t *testing.T) {
	h := newStanding(t)
	h.catalog("Deployment", "payments/api", map[string]any{"managed_by": []any{map[string]any{"manager": "flux"}}}, true)
	p := h.propose(h.request("bob", "scale"))
	h.exec(`UPDATE task_action_proposals SET path = DEFAULT, path_evidence = DEFAULT, target_mrn = DEFAULT, for_target = DEFAULT WHERE id = $1`, p.ID)
	can, err := h.Can(t.Context(), h.signIn("alice", time.Minute), p.ID)
	require.NoError(t, err)
	assert.False(t, can[p.ID].DontAskAgain.Allowed, "Flux manages it, so Marmot would go on asking after it said it would not")
}

// A runner outside Marmot says what it is set up as each time it enrols, with its secrets masked, and Marmot saves it on the pipeline.
func TestTesterARunnerOutsideThatNowReachesSomewhereElseIsAskedAbout(t *testing.T) {
	h := newStanding(t)
	h.exec(`UPDATE ingestion_schedules SET served_by_type = 'user', served_by_id = $1, config = '{"context": "staging"}'`, h.users["bob"].ID)
	h.dontAsk("alice", "scale")
	h.exec(`UPDATE ingestion_schedules SET config = '{"context": "production"}'`)
	assert.Equal(t, StatusPending, h.propose(h.request("bob", "scale")).Status, "nobody agreed to this for production")
}
