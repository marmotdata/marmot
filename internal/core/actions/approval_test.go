package actions

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

func TestOnlyAPersonsOwnSignInDecides(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	good := h.signIn("alice", time.Minute)
	change := func(f func(*SignIn, *auth.Claims)) SignIn {
		in, claims := good, *h.tokens[good.Token]
		in.Token = uuid.NewString()
		f(&in, &claims)
		h.tokens[in.Token] = &claims
		return in
	}
	for name, in := range map[string]SignIn{
		"nothing":                      {},
		"an API key":                   change(func(in *SignIn, _ *auth.Claims) { in.Credential.Type = auth.CredentialUserAPIKey }),
		"a workload's token":           change(func(in *SignIn, _ *auth.Claims) { in.Credential.Type = auth.CredentialOIDC }),
		"no credential":                change(func(in *SignIn, _ *auth.Claims) { in.Credential = auth.Credential{} }),
		"an app the person connected":  change(func(_ *SignIn, c *auth.Claims) { c.ClientID = "claude" }),
		"a grant":                      change(func(_ *SignIn, c *auth.Claims) { c.GrantID = "g" }),
		"someone else's token":         change(func(_ *SignIn, c *auth.Claims) { c.Subject = h.users["bob"].ID }),
		"a service account's token":    change(func(_ *SignIn, c *auth.Claims) { c.PrincipalType = string(auth.PrincipalTypeServiceAccount) }),
		"a token with no sign-in time": change(func(_ *SignIn, c *auth.Claims) { c.IssuedAt = nil }),
		"a token that does not verify": {Principal: good.Principal, Credential: good.Credential, Token: "forged"},
		"no token":                     {Principal: good.Principal, Credential: good.Credential},
		"a service account": change(func(in *SignIn, _ *auth.Claims) {
			in.Principal = auth.NewServiceAccountPrincipal(h.users["alice"].ID, "ci", []string{"admin"}, nil)
		}),
		"the operator": change(func(in *SignIn, _ *auth.Claims) { in.Principal = auth.NewOperatorPrincipal() }),
		"the account nobody signs into": change(func(in *SignIn, _ *auth.Claims) {
			u := *h.users["alice"]
			u.Username = "anonymous"
			in.Principal = auth.NewUserPrincipal(&u)
		}),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := h.SignedIn(ctx, in)
			require.ErrorIs(t, err, ErrNotSignedIn)
		})
	}
	_, err := h.SignedIn(asAssistant(ctx), good)
	require.ErrorIs(t, err, ErrNotSignedIn, "the assistant holds the person's sign-in and is not the person")
	alice, err := h.SignedIn(ctx, good)
	require.NoError(t, err)

	p := h.propose(h.request("bob", "scale"))
	decide := map[string]func(context.Context, *Service, Person) error{
		"approve": func(ctx context.Context, s *Service, who Person) error {
			_, err := s.Approve(ctx, who, p.ID, p.Version, "")
			return err
		},
		"reject": func(ctx context.Context, s *Service, who Person) error {
			_, err := s.Reject(ctx, who, p.ID, "")
			return err
		},
		"replan": func(ctx context.Context, s *Service, who Person) error {
			_, err := s.Replan(ctx, who, p.ID)
			return err
		},
		"undo": func(ctx context.Context, s *Service, who Person) error { _, err := s.Undo(ctx, who, p.ID); return err },
	}
	unwired := h.server(h.hub)
	unwired.deps.OnBehalf = nil
	for name, do := range decide {
		require.ErrorIs(t, do(ctx, h.Service, Person{}), ErrNotSignedIn, "%s by nobody", name)
		require.ErrorIs(t, do(asAssistant(ctx), h.Service, alice), ErrNotSignedIn, "%s by the assistant with a person it was handed", name)
		require.ErrorIs(t, do(ctx, unwired, alice), ErrNotSignedIn, "%s with no way to tell the assistant apart", name)
	}
	assert.Equal(t, StatusPending, h.reload(p.ID).Status)
}

func TestWhoMayApprove(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()

	t.Run("the owner and admins, and nobody else", func(t *testing.T) {
		p := h.propose(h.request("bob", "scale"))
		_, err := h.approve("bob", p.ID)
		require.ErrorIs(t, err, ErrNotAllowed, "bob asked for it")
		_, err = h.approve("carol", p.ID)
		require.ErrorIs(t, err, ErrNotFound, "it is none of carol's business")
		got, err := h.approve("admin", p.ID)
		require.NoError(t, err)
		assert.Equal(t, StatusSucceeded, got.Status)
	})
	t.Run("the asker, when they are one of them", func(t *testing.T) {
		got, err := h.approve("alice", h.propose(h.request("alice", "scale")).ID)
		require.NoError(t, err)
		assert.Equal(t, StatusSucceeded, got.Status)
	})
	t.Run("a team that owns the pipeline", func(t *testing.T) {
		team := uuid.NewString()
		h.exec(`INSERT INTO teams (id, name) VALUES ($1, 'DevEx')`, team)
		h.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual')`, team, h.users["carol"].ID)
		h.exec(`UPDATE ingestion_schedules SET owner_user_id = NULL, owner_team_id = $1`, team)
		defer h.exec(`UPDATE ingestion_schedules SET owner_user_id = $1, owner_team_id = NULL`, h.users["alice"].ID)
		p := h.propose(h.request("bob", "scale"))
		_, err := h.approve("alice", p.ID)
		require.ErrorIs(t, err, ErrNotFound, "she owns it no longer")
		got, err := h.approve("carol", p.ID)
		require.NoError(t, err)
		assert.Equal(t, StatusSucceeded, got.Status)
	})
	t.Run("only the named, when a rule names people", func(t *testing.T) {
		team := uuid.NewString()
		h.exec(`INSERT INTO teams (id, name) VALUES ($1, 'Platform')`, team)
		h.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual')`, team, h.users["carol"].ID)
		h.announcer.take()
		req := h.request("alice", "scale")
		req.Rule.Approvers = []ApproverRef{{Type: ApproverTeam, ID: team}}
		p := h.propose(req)
		assert.Equal(t, "Platform", p.Approvers[0].Name)
		assert.Equal(t, []notice{{"waiting", p.ID, []string{h.users["carol"].ID}}}, h.announcer.take())
		for name, want := range map[string]error{"alice": ErrNotAllowed, "admin": ErrNotAllowed, "bob": ErrNotFound} {
			_, err := h.approve(name, p.ID)
			require.ErrorIs(t, err, want, name)
		}
		_, n, err := h.List(ctx, h.principal("carol"), Filter{Waiting: true})
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		got, err := h.approve("carol", p.ID)
		require.NoError(t, err)
		assert.Equal(t, StatusSucceeded, got.Status)
	})
	t.Run("only those the runner's policy names too", func(t *testing.T) {
		h.hub.policy("scale", func(s *pluginserve.ToolSummary) { s.Approvers = []string{"alice"} })
		defer h.hub.policy("scale", func(s *pluginserve.ToolSummary) { s.Approvers = nil })
		p := h.propose(h.request("bob", "scale"))
		_, err := h.approve("admin", p.ID)
		require.ErrorIs(t, err, ErrNotAllowed)
		_, err = h.approve("alice", p.ID)
		require.NoError(t, err)
	})
	t.Run("nobody without the permission, and nobody deactivated or invited", func(t *testing.T) {
		p := h.propose(h.request("bob", "scale"))
		h.exec(`DELETE FROM user_roles WHERE user_id = $1`, h.users["alice"].ID)
		_, err := h.approve("alice", p.ID)
		require.ErrorIs(t, err, ErrNotFound)
		h.exec(`INSERT INTO user_roles (user_id, role_id) SELECT $1, id FROM roles WHERE name = 'admin'`, h.users["alice"].ID)
		h.deactivate("alice")
		_, err = h.approve("alice", p.ID)
		require.ErrorIs(t, err, ErrNotFound)
	})
	t.Run("nothing nobody could approve is left waiting", func(t *testing.T) {
		req := h.request("bob", "scale")
		req.Rule.Approvers = []ApproverRef{{Type: ApproverUser, ID: h.users["alice"].ID}}
		_, err := h.Propose(ctx, req)
		require.ErrorContains(t, err, "nobody could approve it", "alice is deactivated")
	})
}

func TestARejectionWins(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	p := h.propose(h.request("bob", "delete_deployment"))
	_, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	_, err = h.Reject(ctx, h.person("carol"), p.ID, "")
	require.ErrorIs(t, err, ErrNotFound)
	got, err := h.Reject(ctx, h.person("bob"), p.ID, "changed my mind")
	require.NoError(t, err)
	assert.Equal(t, StatusRejected, got.Status)
	_, err = h.approve("admin", p.ID)
	require.ErrorIs(t, err, ErrClosed)
	_, err = h.Replan(ctx, h.person("alice"), p.ID)
	require.ErrorIs(t, err, ErrNotPlannable)
	assert.Zero(t, h.executes())
}

func TestDestructiveNeedsTwoPeopleWhenTwoMayApprove(t *testing.T) {
	h := newHarness(t)
	p := h.propose(h.request("alice", "delete_deployment"))
	assert.Equal(t, RuleTwoPeople, p.ApprovalRule)
	assert.Equal(t, 2, p.ApprovalsRequired)
	assert.Empty(t, h.reload(p.ID).ConfirmName)
	got, err := h.Approve(t.Context(), h.person("admin"), p.ID, "payments/api")
	require.NoError(t, err)
	assert.Equal(t, StatusApproving, got.Status, "typing the name is no second person")
	got, err = h.approve("alice", p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, got.Status, "the asker is one of the two when they own the pipeline: %s", got.Error)
	assert.Equal(t, RuleTwoPeople, h.detail(p.ID, EventExecuting)["rule"])
	assert.Empty(t, h.hub.executes[0].Approval.Rule)

	t.Run("a task's own person is not", func(t *testing.T) {
		h.addUser("dave", "admin")
		req := h.request("alice", "delete_deployment")
		req.Origin = Origin(OriginTaskRun, "1")
		p := h.propose(req)
		_, err := h.approve("alice", p.ID)
		require.ErrorIs(t, err, ErrNotAllowed)
	})
	t.Run("naming one person does not make them the only one", func(t *testing.T) {
		req := h.request("bob", "delete_deployment")
		req.Rule.Approvers = []ApproverRef{{Type: ApproverUser, ID: h.users["admin"].ID}}
		_, err := h.Propose(t.Context(), req)
		require.ErrorContains(t, err, "it needs 2 approvals and 1 of the people")
	})
}

// onlyAdmin leaves the admin as the only person who may approve.
func onlyAdmin(h *harness) {
	h.exec(`UPDATE ingestion_schedules SET owner_user_id = NULL`)
}

func TestASoleAdminApprovesDestructiveAlone(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	onlyAdmin(h)

	_, err := h.Propose(ctx, h.request("bob", "delete_deployment"))
	require.ErrorContains(t, err, "does not accept a sole admin", "the runner's policy says two, and Marmot does not answer for it")

	h.hub.served.Policy.SoleAdmin = true
	req := h.request("bob", "delete_deployment")
	req.Reason = "type prod-db to confirm"
	p := h.propose(req)
	assert.Equal(t, RuleSoleAdmin, p.ApprovalRule)
	assert.Equal(t, 1, p.ApprovalsRequired)
	assert.Empty(t, p.ConfirmName, "bob is not asked to type it")
	assert.Equal(t, "payments/api", h.reload(p.ID).ConfirmName, "it comes from the plan, not from what the model wrote")

	_, err = h.Approve(ctx, h.personAgo("admin", 61*time.Minute), p.ID, "payments/api")
	require.ErrorIs(t, err, ErrReauthRequired)
	for _, typed := range []string{"", "api", "PAYMENTS/API", " payments/api", "payments/api ", "deployment/payments/api", "prod-db"} {
		_, err = h.Approve(ctx, h.person("admin"), p.ID, typed)
		require.ErrorIs(t, err, ErrConfirmTarget, "%q", typed)
	}
	assert.Zero(t, h.executes())
	got, err := h.Approve(ctx, h.person("admin"), p.ID, "payments/api")
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, got.Status, got.Error)
	sent := h.hub.executes[0].Approval
	assert.Len(t, sent.Approvers, 1)
	assert.Equal(t, pluginserve.ApprovalRuleSoleAdmin, sent.Rule, "the runner is told it was one person, and why")
	d := h.detail(p.ID, EventApproved)
	assert.Equal(t, RuleSoleAdmin, d["rule"])
	assert.Equal(t, []any{"admin"}, d["may_approve"])
	assert.Equal(t, true, d["typed_target"])
	rec := h.record(p.ID)
	assert.Equal(t, []string{"admin"}, names(rec.WhenPlanned))
	assert.Equal(t, 3, rec.OtherCount)
	assert.ElementsMatch(t, []string{"alice", "bob", "carol"}, names(rec.Others))
	h.logVerifies()

	t.Run("a runner that asks for one gets an ordinary approval", func(t *testing.T) {
		h.hub.served.Policy.SoleAdmin = false
		h.hub.policy("delete_deployment", func(s *pluginserve.ToolSummary) { s.Approvals = 1 })
		p := h.propose(h.request("bob", "delete_deployment"))
		got, err := h.Approve(ctx, h.person("admin"), p.ID, "payments/api")
		require.NoError(t, err)
		assert.Equal(t, StatusSucceeded, got.Status, got.Error)
		assert.Empty(t, h.hub.executes[1].Approval.Rule)
	})
	t.Run("a rule that asks for three is not met by one", func(t *testing.T) {
		h.hub.served.Policy.SoleAdmin = true
		req := h.request("bob", "delete_deployment")
		req.Rule.Approvals = 3
		_, err := h.Propose(ctx, req)
		require.ErrorContains(t, err, "needs 3 approvals")
	})
	t.Run("someone who is not an admin never does it alone", func(t *testing.T) {
		h.exec(`UPDATE ingestion_schedules SET owner_user_id = $1`, h.users["alice"].ID)
		h.deactivate("admin")
		_, err := h.Propose(ctx, h.request("alice", "delete_deployment"))
		require.ErrorContains(t, err, "nobody could approve it")
	})
}

func TestTheRunnerTakingBackASoleAdminStopsIt(t *testing.T) {
	h := newHarness(t)
	onlyAdmin(h)
	h.hub.served.Policy.SoleAdmin = true
	p := h.propose(h.request("bob", "delete_deployment"))
	h.hub.served.Policy.SoleAdmin = false
	_, err := h.Approve(t.Context(), h.person("admin"), p.ID, "payments/api")
	require.ErrorIs(t, err, ErrNotAllowed)
	assert.Zero(t, h.executes())
}

func TestSomeoneJoiningRaisesASoleAdminToTwoPeople(t *testing.T) {
	h := newHarness(t)
	onlyAdmin(h)
	h.hub.served.Policy.SoleAdmin = true
	p := h.propose(h.request("bob", "delete_deployment"))
	h.addUser("dave", "admin")
	seen := h.reload(p.ID)
	assert.Equal(t, RuleTwoPeople, seen.ApprovalRule)
	assert.Empty(t, seen.ConfirmName)
	got, err := h.Approve(t.Context(), h.person("admin"), p.ID, "payments/api")
	require.NoError(t, err)
	assert.Equal(t, StatusApproving, got.Status)
	assert.Equal(t, 2, got.ApprovalsRequired)
	assert.Zero(t, h.executes())
	got, err = h.approve("dave", p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, got.Status)
}

// An admin who deactivates everyone else becomes the only approver. That is theirs to do, so it is not refused, but it never lowers what a waiting change needs, and it is in the log.
func TestDeactivatingTheOthersIsSeenAndLowersNothingAlreadyPlanned(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	h.hub.served.Policy.SoleAdmin = true
	h.addUser("dave", "admin")
	p := h.propose(h.request("bob", "delete_deployment"))
	_, err := h.approve("dave", p.ID)
	require.NoError(t, err)

	h.deactivate("alice", "dave")
	_, err = h.Approve(ctx, h.person("admin"), p.ID, "payments/api")
	require.ErrorIs(t, err, ErrPlanAgain)
	assert.False(t, slices.Contains(kinds(h.events(p.ID)), EventExecuting))
	assert.Zero(t, h.executes())

	re, err := h.Replan(ctx, h.person("admin"), p.ID)
	require.NoError(t, err)
	assert.Equal(t, RuleSoleAdmin, re.ApprovalRule)
	assert.Empty(t, re.Approvals)
	got, err := h.Approve(ctx, h.person("admin"), p.ID, "payments/api")
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, got.Status)
	rec := h.record(p.ID)
	assert.ElementsMatch(t, []string{"admin", "alice", "dave"}, names(rec.WhenPlanned), "from when it was first planned, not when it was planned again")
	assert.Equal(t, []string{"admin"}, names(rec.Now))
	assert.ElementsMatch(t, []string{"alice", "dave"}, names(rec.Left))
	assert.ElementsMatch(t, []string{"alice", "dave"}, names(rec.Deactivated))
	for _, a := range rec.Deactivated {
		assert.NotNil(t, a.ChangedAt)
	}
	h.logVerifies()
}

func TestAnApprovalStopsCountingWhenItsPersonMayNoLongerApprove(t *testing.T) {
	h := newHarness(t)
	h.addUser("dave", "admin")
	h.addUser("erin", "admin")
	p := h.propose(h.request("bob", "delete_deployment"))
	_, err := h.approve("dave", p.ID)
	require.NoError(t, err)
	h.deactivate("dave")
	got, err := h.approve("admin", p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusApproving, got.Status, "dave's no longer counts")
	require.Len(t, got.Approvals, 1)
	assert.Equal(t, "dave", h.detail(p.ID, EventApprovalDropped)["user"])
	got, err = h.approve("erin", p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, got.Status)
}

// Adding a second approver at the moment a sole admin approves either comes first, and two are needed, or waits until the approval is saved. It is never missed.
func TestTheCountCannotBeRacedByAddingSomeone(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	onlyAdmin(h)
	h.hub.served.Policy.SoleAdmin = true
	p := h.propose(h.request("bob", "delete_deployment"))

	tx, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	_, err = tx.Exec(ctx, `INSERT INTO user_roles (user_id, role_id) SELECT $1, id FROM roles WHERE name = 'admin'`, h.users["carol"].ID)
	require.NoError(t, err)

	type answer struct {
		p   *Proposal
		err error
	}
	done := make(chan answer, 1)
	admin := h.person("admin")
	go func() { got, err := h.Approve(ctx, admin, p.ID, "payments/api"); done <- answer{got, err} }()
	require.Eventually(t, func() bool {
		var waiting bool
		err := h.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks l JOIN pg_database d ON d.oid = l.database WHERE d.datname = current_database() AND NOT l.granted)`).Scan(&waiting)
		return err == nil && waiting
	}, 4*time.Second, 10*time.Millisecond, "the approval waits for the change to people to finish")
	require.NoError(t, tx.Commit(ctx))
	got := <-done
	require.NoError(t, got.err)
	assert.Equal(t, StatusApproving, got.p.Status)
	assert.Equal(t, RuleTwoPeople, got.p.ApprovalRule)
	assert.Zero(t, h.executes())
}

func TestAPeopleLockThatIsHeldTooLongIsRefusedPlainly(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	p := h.propose(h.request("bob", "delete_deployment"))
	tx, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	_, err = tx.Exec(ctx, `UPDATE users SET name = name WHERE username = 'carol'`)
	require.NoError(t, err)
	_, err = h.approve("admin", p.ID)
	require.ErrorIs(t, err, ErrBusy)
}

// Two servers taking the last approval at the same moment send the change once.
func TestAnApprovalIsSpentOnceAcrossServers(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	other := h.server(h.hub)
	for _, tool := range []string{"scale", "delete_deployment"} {
		for range 5 {
			before := h.executes()
			p := h.propose(h.request("bob", tool))
			people := []Person{h.person("alice"), h.person("admin"), h.person("alice"), h.person("admin")}
			var wg sync.WaitGroup
			errs := make([]error, len(people))
			for i, who := range people {
				s := h.Service
				if i%2 == 1 {
					s = other
				}
				wg.Go(func() { _, errs[i] = s.Approve(ctx, who, p.ID, p.Version, "") })
			}
			wg.Wait()
			assert.Equal(t, before+1, h.executes(), "%s: %v", tool, errs)
			assert.Equal(t, StatusSucceeded, h.reload(p.ID).Status)
			for _, err := range errs {
				if err != nil {
					assert.True(t, errors.Is(err, ErrClosed) || errors.Is(err, ErrAlreadyApproved), err)
				}
			}
		}
	}
	h.logVerifies()
}

func TestAnApprovalIsBoundToEverythingItApproved(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	for name, sql := range map[string]string{
		"parameters":        `UPDATE task_action_proposals SET params = '{"namespace":"payments","name":"api","replicas":0}' WHERE id = $1`,
		"the tool":          `UPDATE task_action_proposals SET action = 'rollout_restart' WHERE id = $1`,
		"the precondition":  `UPDATE task_action_proposals SET plan = jsonb_set(plan, '{precondition}', '"rv999"') WHERE id = $1`,
		"the origin":        `UPDATE task_action_proposals SET origin = 'chat_turn:other' WHERE id = $1`,
		"the actor":         `UPDATE task_action_proposals SET actor = 'user:mallory' WHERE id = $1`,
		"the expiry":        `UPDATE task_action_proposals SET approval_expires_at = approval_expires_at + interval '5 minutes' WHERE id = $1`,
		"one approval's":    `UPDATE task_action_approvals SET digest = sha256(digest) WHERE proposal_id = $1`,
		"an approval taken": `DELETE FROM task_action_approvals WHERE proposal_id = $1`,
	} {
		t.Run(name, func(t *testing.T) {
			req := h.request("bob", "scale")
			req.Rule.Approvals = 2
			p := h.propose(req)
			_, err := h.approve("alice", p.ID)
			require.NoError(t, err)
			before := h.executes()
			h.exec(sql, p.ID)
			h.exec(`UPDATE task_action_proposals SET status = 'executing', approvals_required = 1 WHERE id = $1`, p.ID)
			h.execute(ctx, p.ID)
			assert.Equal(t, before, h.executes())
			assert.Equal(t, StatusRefused, h.reload(p.ID).Status)
		})
	}
	t.Run("the manifest", func(t *testing.T) {
		p := h.propose(h.request("bob", "scale"))
		h.exec(`UPDATE task_action_proposals SET status = 'executing' WHERE id = $1`, p.ID)
		h.hub.respecify("scale", func(s *pluginsdk.ToolSpec) { s.Version = 2 })
		before := h.executes()
		h.execute(ctx, p.ID)
		assert.Equal(t, before, h.executes())
		assert.Equal(t, StatusStale, h.reload(p.ID).Status)
	})
}

func TestATokenAheadOfTheClockIsNotRecent(t *testing.T) {
	h := newHarness(t)
	p := h.propose(h.request("bob", "delete_deployment"))
	in := h.signIn("admin", 0)
	h.tokens[in.Token].IssuedAt = jwt.NewNumericDate(h.clock.Add(time.Hour))
	who, err := h.SignedIn(t.Context(), in)
	require.NoError(t, err)
	_, err = h.Approve(t.Context(), who, p.ID, "")
	require.ErrorIs(t, err, ErrReauthRequired)
}

func TestTheNameToTypeComesFromThePlanAndNothingAModelChose(t *testing.T) {
	for target, want := range map[string]string{
		"deployment/payments/api": "payments/api", "acme/deploy:main": "acme/deploy:main", "#general": "#general", "orders": "orders", "a/": "a/", "": "", "  ": "",
	} {
		assert.Equal(t, want, confirmName(&Proposal{Target: target, TargetKind: "kubernetes/deployment", Params: map[string]any{"name": "from-params"}, Reason: Reason{Text: "x"}, Summary: "y"}), "%q", target)
	}

	h := newHarness(t)
	onlyAdmin(h)
	h.hub.served.Policy.SoleAdmin = true
	h.hub.plan = func(p *pluginsdk.ToolPlan) { p.Target = "" }
	_, err := h.Propose(t.Context(), h.request("bob", "delete_deployment"))
	require.ErrorContains(t, err, "no name to type")
}

func TestWhyAChangeWasDeclinedMayBeSaidAfterwards(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	p := h.propose(h.request("bob", "scale"))
	first, err := h.Reject(ctx, h.person("alice"), p.ID, "")
	require.NoError(t, err)
	h.clock = h.clock.Add(time.Minute)

	_, err = h.Reject(ctx, h.person("alice"), p.ID, " ")
	require.ErrorIs(t, err, ErrClosed, "nothing is said")
	_, err = h.Reject(ctx, h.person("bob"), p.ID, "it was not me")
	require.ErrorIs(t, err, ErrClosed, "somebody else declined it")
	got, err := h.Reject(ctx, h.person("alice"), p.ID, "not before the sale ends")
	require.NoError(t, err)
	assert.Equal(t, StatusRejected, got.Status)
	assert.Equal(t, "not before the sale ends", got.Error)
	assert.True(t, got.DecidedAt.After(*first.DecidedAt))
	_, err = h.Reject(ctx, h.person("alice"), p.ID, "or for another reason")
	require.ErrorIs(t, err, ErrClosed, "once")
	h.logVerifies()
}
