package actions

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
)

// The second round, by the same person who did not build this: what was tried on the answers to the first.

// blind is name, who may use tools and approve but not view assets.
func (h *harness) blind(name string) auth.Principal {
	return auth.NewUserPrincipal(&user.User{ID: h.users[name].ID, Username: name, Active: true, Roles: []user.Role{{Name: "x", Permissions: []user.Permission{{ResourceType: "tool", Action: "use"}, {ResourceType: "tool", Action: "approve"}}}}})
}

func (h *harness) blindPerson(name string) Person {
	h.t.Helper()
	in := h.signIn(name, time.Minute)
	in.Principal = h.blind(name)
	who, err := h.SignedIn(h.t.Context(), in)
	require.NoError(h.t, err)
	return who
}

func (h *harness) secretlyDeployed() string {
	api := h.catalog("Deployment", "payments/api", nil, true)
	h.link(h.catalog("Application", "argocd/secret-project", map[string]any{"repo_url": "https://github.com/acme/secret-repo"}, false), api, "DEPLOYS")
	return api
}

func asText(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	require.NoError(t, err)
	return string(data)
}

func TestTesterNoWayOutTellsWhoMayNotViewAssets(t *testing.T) {
	h := newHarness(t)
	h.secretlyDeployed()
	ctx := t.Context()
	p := h.propose(h.request("bob", "scale"))

	list, _, err := h.List(ctx, h.blind("alice"), Filter{})
	require.NoError(t, err)
	require.NotEmpty(t, list)
	assert.NotContains(t, asText(t, list), "secret-", "the list")
	done, err := h.Service.Approve(ctx, h.blindPerson("alice"), p.ID, p.Version, "")
	require.NoError(t, err)
	assert.NotContains(t, asText(t, done), "secret-", "the answer to approving")

	p = h.propose(h.request("bob", "scale"))
	no, err := h.Reject(ctx, h.blindPerson("alice"), p.ID, "no")
	require.NoError(t, err)
	assert.NotContains(t, asText(t, no), "secret-", "the answer to rejecting")
	es, err := h.Events(ctx, h.blind("alice"), p.ID)
	require.NoError(t, err)
	assert.NotContains(t, asText(t, es), "secret-", "the log")
	seen, err := h.Get(ctx, h.principal("alice"), p.ID)
	require.NoError(t, err)
	assert.Contains(t, asText(t, seen), "secret-", "who may view assets still sees it")
}

func TestTesterATasksLogDoesNotTellWhoMayNotViewAssetsWhereOneIsDefined(t *testing.T) {
	h := newHarness(t)
	task := h.withTasks()
	req := h.taskRequest(task, "scale")
	req.ForTarget = h.secretlyDeployed()
	h.pullRequests("acme/website")
	_, err := h.Propose(t.Context(), req)
	require.Error(t, err)
	h.guard.readers = []string{h.users["alice"].ID}
	es, _, err := h.EventsForTask(t.Context(), h.blind("alice"), task, 100, 0)
	require.NoError(t, err)
	require.NotEmpty(t, es, "they may read the task")
	assert.NotContains(t, asText(t, es), "secret-repo")
}

// Marmot does know which asset it is. Saying it does not hides that something manages it.
func TestTesterACardDoesNotSayMarmotCannotTellWhenThePersonMayNotSee(t *testing.T) {
	h := newHarness(t)
	h.secretlyDeployed()
	p := h.propose(h.request("bob", "scale"))
	seen, err := h.Get(t.Context(), h.blind("alice"), p.ID)
	require.NoError(t, err)
	card, err := h.Card(t.Context(), h.blind("alice"), seen)
	require.NoError(t, err)
	assert.NotContains(t, card.How, "cannot tell")
}

func TestTesterMoreShapesOfAnAddressWithASecret(t *testing.T) {
	for name, url := range map[string]string{
		"an at sign after the secret in the query":  "https://git.example.com/acme/deploy.git?private_token=hunter2&user=me@example.com",
		"an at sign before the secret in the query": "https://git.example.com/acme/deploy.git?user=me@example.com&private_token=hunter2",
		"a secret that starts with an at sign":      "https://git.example.com/acme/deploy.git?private_token=@hunter2",
		"an at sign in the fragment":                "https://git.example.com/acme/deploy.git#me@example.com:hunter2",
		"a password with a question mark":           "https://bot:x?hunter2@git.example.com/acme/deploy.git",
		"a password with an at sign":                "https://bot:x@hunter2@git.example.com/acme/deploy.git",
		"a password with a scheme's marks":          "https://bot:x://hunter2@git.example.com/acme/deploy.git",
		"spaces around it":                          "  https://bot:hunter2@git.example.com/acme/deploy.git  ",
		"ssh with a port":                           "ssh://bot:hunter2@git.example.com:2222/acme/deploy.git",
		"longer than is kept":                       "https://bot:" + strings.Repeat("x", 400) + "hunter2@git.example.com/acme/deploy.git",
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			api := h.catalog("Deployment", "payments/api", nil, true)
			h.link(h.catalog("Application", "argocd/payments", map[string]any{"repo_urls": []any{url}}, false), api, "DEPLOYS")
			p := h.propose(h.request("bob", "scale"))
			assert.NotContains(t, strings.Join(h.card(p).Lines(p), "\n"), "hunter2", "the card")
			h.pullRequests("acme/website")
			req := h.request("bob", "scale")
			req.ForTarget = api
			if _, err := h.Propose(t.Context(), req); err != nil {
				assert.NotContains(t, err.Error(), "hunter2", "the refusal")
			}
			assert.NotContains(t, h.logText(), "hunter2", "the log, which nothing can be taken out of")
		})
	}
}

// The kind before the name is not a parameter, so a value equal to it does not say which target it is.
func TestTesterTheSentenceNamesAValueThatOnlyEqualsTheTargetsKind(t *testing.T) {
	h := newStanding(t)
	req := h.request("bob", "label")
	req.Params["value"] = "deployment"
	p := h.propose(req)
	can, err := h.Can(t.Context(), h.signIn("alice", time.Minute), p.ID)
	require.NoError(t, err)
	_, err = h.ApproveWith(t.Context(), h.person("alice"), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
	require.NoError(t, err)
	req = h.request("bob", "label")
	req.Params["value"] = "something else entirely"
	require.Equal(t, StatusSucceeded, h.propose(req).Status)
	assert.Contains(t, can[p.ID].Says, "value", "another value ran without asking, so the person had to be told it may differ")
}

// The GitHub plugin's targets look like this. A change to another repository is another target and is asked about.
func TestTesterTheSentenceDoesNotCallTheTargetItselfFree(t *testing.T) {
	h := newStanding(t)
	h.hub.plan = func(p *pluginsdk.ToolPlan) { p.Target = "payments/api#12" }
	p := h.propose(h.request("bob", "scale"))
	can, err := h.Can(t.Context(), h.signIn("alice", time.Minute), p.ID)
	require.NoError(t, err)
	require.True(t, can[p.ID].DontAskAgain.Allowed)
	_, free, _ := strings.Cut(can[p.ID].Says, "whatever it is given for ")
	assert.NotContains(t, free, "name", "it reads as if the rule held for every repository")
}

func TestTesterARuleFollowsAPersonWhoWasRenamed(t *testing.T) {
	h := newStanding(t)
	rule := h.dontAsk("alice", "scale")
	h.exec(`UPDATE users SET username = 'alicia', name = 'Alicia' WHERE username = 'alice'`)
	alice := h.users["alice"]
	h.addUser("alice", "user")
	h.users["alicia"] = alice

	p := h.propose(h.request("bob", "scale"))
	require.Equal(t, StatusSucceeded, p.Status, "it is the same person")
	require.Len(t, p.Approvals, 1)
	assert.Equal(t, alice.ID, p.Approvals[0].UserID)
	_, text := WhatBecame(p)
	assert.NotContains(t, text, "by alice.", "that is somebody else now")
	require.ErrorIs(t, h.Withdraw(t.Context(), h.person("alice"), rule.ID), ErrNoRule, "somebody new with the old name")
	h.logVerifies()
}

func TestTesterARuleDoesNotHoldForAPersonWhoIsInvited(t *testing.T) {
	invite := func(h *harness) {
		h.exec(`INSERT INTO user_invites (user_id, token_hash, email, expires_at) VALUES ($1, 'x', 'alice@example.com', NOW() + INTERVAL '7 days')`, h.users["alice"].ID)
	}
	t.Run("the account waits on an invitation", func(t *testing.T) {
		h := newStanding(t)
		h.dontAsk("alice", "scale")
		invite(h)
		assert.Equal(t, StatusPending, h.propose(h.request("bob", "scale")).Status)
	})
	t.Run("between its start and its sending", func(t *testing.T) {
		h := newStanding(t)
		h.dontAsk("alice", "scale")
		before, seen := h.executes(), 0
		s := h.server(h.hub)
		s.deps.Switches = switchFunc(func() {
			if seen++; seen == 2 {
				invite(h)
			}
		})
		out, err := s.Propose(t.Context(), h.request("bob", "scale"))
		require.NoError(t, err)
		assert.NotEqual(t, StatusSucceeded, out.Proposal.Status)
		assert.Equal(t, before, h.executes())
	})
	// An invitation makes a new account, and only one that was never accepted can be sent again
	t.Run("removed and invited again", func(t *testing.T) {
		h := newStanding(t)
		h.dontAsk("alice", "scale")
		h.exec(`DELETE FROM users WHERE username = 'alice'`)
		h.addUser("alice", "admin")
		assert.Equal(t, StatusPending, h.propose(h.request("bob", "scale")).Status)
	})
}

// What a runner reports is saved as JSON each time it connects.
func TestTesterARunnerOutsideThatConnectsAgainKeepsItsRules(t *testing.T) {
	h := newStanding(t)
	h.exec(`UPDATE ingestion_schedules SET served_by_type = 'user', served_by_id = $1, config = '{"context": "staging", "token": "********", "tools": {"namespaces": ["a", "b"], "max_replicas": 5}}'`, h.users["bob"].ID)
	h.dontAsk("alice", "scale")
	h.exec(`UPDATE ingestion_schedules SET config = '{"tools":{"max_replicas":5,"namespaces":["a","b"]},"token":"********","context":"staging"}', queryable = NOT queryable, updated_at = NOW() + INTERVAL '1 hour'`)
	assert.Equal(t, StatusSucceeded, h.propose(h.request("bob", "scale")).Status)
}

func TestTesterASecondAssetThatFitsEndsARule(t *testing.T) {
	h := newStanding(t)
	h.catalog("Deployment", "prod/payments/api", nil, true)
	h.dontAsk("alice", "scale")
	h.catalog("Deployment", "test/payments/api", nil, true)
	assert.Equal(t, StatusPending, h.propose(h.request("bob", "scale")).Status)
}

func TestTesterACleanedKindMakesNoRule(t *testing.T) {
	h := newStanding(t)
	h.hub.plan = func(p *pluginsdk.ToolPlan) { p.TargetKind += "\u200b" }
	p := h.propose(h.request("bob", "scale"))
	_, err := h.ApproveWith(t.Context(), h.person("alice"), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
	assert.ErrorIs(t, err, ErrNotInAdvance)
}

func TestTesterLinksACardCannotReadAreCounted(t *testing.T) {
	h := newHarness(t)
	api := h.catalog("Deployment", "payments/api", nil, true)
	both := h.catalog("Service", "payments/both", nil, true)
	h.link(both, api, "EXPOSES")
	h.link(api, both, "USES")
	h.link(api, h.catalog("Queue", "payments/uses", nil, true), "USES")
	h.link(h.catalog("Queue", "payments/used", nil, true), api, " uses ")
	h.link(h.catalog("Database", "payments/upstream", nil, true), api, "feeds")
	h.link(h.catalog("Namespace", "payments", nil, true), api, "CONTAINS")
	h.link(api, api, "USES")
	p := h.propose(h.request("bob", "scale"))
	lines := h.card(p).Lines(p)
	assert.Contains(t, lines, `Depends on it: "payments/both"`)
	assert.Contains(t, lines, "May depend on it: 2 more linked to it in the catalog")
}

// People press, a task asks and somebody withdraws, all at once and on two servers.
func TestTesterManyAtOnceLeaveOneRuleAndNoDeadlock(t *testing.T) {
	h := newStanding(t)
	h.exec(`UPDATE ingestion_schedules SET owner_user_id = $1`, h.users["alice"].ID)
	ctx := context.Background()
	const n = 6
	ps := make([]*Proposal, n)
	for i := range ps {
		ps[i] = h.propose(h.request("bob", "scale"))
	}
	who, reqs, other := h.person("alice"), make([]Request, n), h.server(h.hub)
	for i := range reqs {
		reqs[i] = h.request("bob", "scale")
		reqs[i].Origin = Origin(OriginMCPCall, uuid.NewString())
	}
	var wg sync.WaitGroup
	errs := make(chan error, 4*n)
	for i := range n {
		s := []*Service{h.Service, other}[i%2]
		wg.Go(func() {
			_, err := s.ApproveWith(ctx, who, ps[i].ID, ps[i].Version, ApproveOptions{DontAskAgain: true})
			errs <- err
		})
		wg.Go(func() { _, err := other.Propose(ctx, reqs[i]); errs <- err })
		wg.Go(func() {
			rules, err := s.StandingRules(ctx, h.principal("alice"))
			errs <- err
			for _, r := range rules {
				if err := s.Withdraw(ctx, who, r.ID); !errors.Is(err, ErrNoRule) {
					errs <- err
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		var pg *pgconn.PgError
		assert.False(t, errors.As(err, &pg), "%v", err)
		assert.NoError(t, err)
	}
	assert.LessOrEqual(t, len(h.rulesOf("alice")), 1)
	h.logVerifies()
}
