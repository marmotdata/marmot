package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// What someone may do with a change is decided here, once for the action itself and for whoever shows it beforehand, so the two cannot disagree. An action asks again when it is done, since everything it depends on can have moved.

// What an allowed Option can still ask for.
const (
	// NeedsRecentSignInAgain is confirming it is them, since they signed in too long ago.
	NeedsRecentSignInAgain = "recent_sign_in"
	// NeedsConfirmName is typing Proposal.ConfirmName.
	NeedsConfirmName = "confirm_name"
	// NeedsReason is saying why, since it goes round what manages its target and nobody who approved it has said so yet.
	NeedsReason = "reason"
)

// Option is one thing someone could do with a change.
type Option struct {
	Allowed bool
	// Err is what doing it would be refused with, Code the code for that and Reason its words, which may be shown.
	Err    error
	Code   string
	Reason string
	// Needs is what an allowed one still asks for.
	Needs []string
}

// Options is what someone may do with a change now.
type Options struct {
	Approve Option
	Reject  Option
	Replan  Option
	Undo    Option
	// FollowUp is saying that what was left to do after it is done.
	FollowUp Option
	// DontAskAgain is approving it and not being asked again, in one press. Says is what the person would agree to.
	DontAskAgain Option
	Says         string
}

// refusalCodes name the refusals a client acts on. The first that matches counts, so one that wraps another comes before it.
var refusalCodes = []struct {
	err  error
	code string
}{
	{ErrNotFound, "not_found"},
	{ErrMissingAsset, "asset_not_found"},
	{ErrPlanChanged, "plan_changed"},
	{ErrPlanAgain, "plan_again"},
	{ErrNotUndoable, "not_undoable"},
	{ErrPipelineDeleted, CodePipelineDeleted},
	{ErrNotPlannable, "not_plannable"},
	{ErrClosed, "closed"},
	{ErrAlreadyApproved, "already_approved"},
	{ErrNotSignedIn, "not_signed_in"},
	{ErrNoRule, "not_found"},
	{ErrNoPipeline, "not_found"},
	{ErrNotInAdvance, "not_in_advance"},
	{ErrDecideInMarmot, "decide_in_marmot"},
	{ErrReauthRequired, "reauth_required"},
	{ErrConfirmTarget, NeedsConfirmName},
	{ErrReasonRequired, "reason_required"},
	{ErrNoFollowUp, "no_follow_up"},
	{ErrNotAllowed, "not_allowed"},
	{ErrPaused, "paused"},
	{ErrToolOff, "tool_off"},
	{ErrRunnerOffline, "runner_offline"},
	{ErrUnavailable, "unavailable"},
	{ErrBusy, "busy"},
	{pipelinetools.ErrNotEligible, "not_eligible"},
}

// whyCodes are the codes of what stands in the way of a pipeline's tools.
var whyCodes = map[pipelinetools.Cause]string{
	pipelinetools.CauseMissing: "not_found", pipelinetools.CauseOff: "tool_off", pipelinetools.CauseToolOff: "tool_off", pipelinetools.CauseNoTool: "denied",
	pipelinetools.CauseNotEligible: "not_eligible", pipelinetools.CauseStarting: CodeStarting, pipelinetools.CauseNotRunning: "refused", pipelinetools.CauseAway: "refused", pipelinetools.CauseNoneServed: "refused", pipelinetools.CauseEmptyList: "refused", pipelinetools.CauseConnection: "refused",
}

// CodeOf returns the code of an error from the service and its words. known is false for one whose words may not be shown, and then both are empty.
func CodeOf(err error) (code, message string, known bool) {
	var r *Refusal
	if errors.As(err, &r) {
		if r.Denied {
			return "denied", r.Message, true
		}
		if r.Starting {
			return CodeStarting, r.Message, true
		}
		return "refused", r.Message, true
	}
	var w *pipelinetools.Why
	if errors.As(err, &w) {
		if code := whyCodes[w.Cause]; code != "" {
			return code, w.Error(), true
		}
	}
	for _, c := range refusalCodes {
		if errors.Is(err, c.err) {
			// A refusal that could not be logged has the database's error joined on a line of its own.
			text, _, _ := strings.Cut(err.Error(), "\n")
			return c.code, text, true
		}
	}
	return "", "", false
}

func optionOf(needs []string, err error) Option {
	if err == nil {
		return Option{Allowed: true, Needs: needs}
	}
	if errors.Is(err, ErrNotFound) {
		// Whoever asks was shown the change some other way, such as through its task.
		err = fmt.Errorf("%w: it is for whoever asked for it and those who may approve it", ErrNotAllowed)
	}
	code, message, known := CodeOf(err)
	if !known {
		log.Warn().Err(err).Msg("Working out what someone may do with a change failed")
		code, message = CodeFailed, "Marmot could not check whether this can be done. Try again"
	}
	return Option{Err: err, Code: code, Reason: message}
}

// Can says what whoever signed in with in may do with each of ids now, by id. It answers for any change there is, so ask only about ones they were shown. One that does not exist is left out.
func (s *Service) Can(ctx context.Context, in SignIn, ids ...string) (map[string]Options, error) {
	who, notSignedIn := s.SignedIn(ctx, in)
	return s.can(ctx, who, notSignedIn, ids)
}

// CanAs is Can for someone in chat, to tell what to offer them there.
func (s *Service) CanAs(ctx context.Context, who Person, ids ...string) (map[string]Options, error) {
	return s.can(ctx, who, s.stopping(ctx, who), ids)
}

func (s *Service) can(ctx context.Context, who Person, notSignedIn error, ids []string) (map[string]Options, error) {
	out := map[string]Options{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `SELECT `+proposalColumns+` FROM task_action_proposals p WHERE p.id::text = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("reading changes: %w", err)
	}
	ps, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (*Proposal, error) { return scanProposal(r) })
	if err != nil {
		return nil, fmt.Errorf("reading changes: %w", err)
	}
	if err := loadApprovals(ctx, s.db, ps); err != nil {
		return nil, err
	}
	f := s.listFacts(ctx, ps)
	for _, p := range ps {
		if notSignedIn != nil {
			no := optionOf(nil, notSignedIn)
			out[p.ID] = Options{Approve: no, Reject: no, Replan: no, Undo: no, FollowUp: no, DontAskAgain: no}
			continue
		}
		var o Options
		var needs []string
		sa, err := f.mayApprove(ctx, who, p)
		if err == nil {
			needs, err = f.approvalNeeds(ctx, who, p)
		}
		o.Approve = optionOf(needs, err)
		if err == nil {
			if err = inAdvance(p, sa); err == nil {
				o.Says = standingSentence(p, sa, s.now().Add(standingFor))
			}
		}
		o.DontAskAgain = optionOf(needs, err)
		o.Reject = optionOf(nil, f.mayReject(ctx, s.db, who, p))
		again := *p
		_, err = f.mayReplan(ctx, who, &again)
		o.Replan = optionOf(nil, err)
		_, _, needs, err = f.mayUndo(ctx, who, p)
		o.Undo = optionOf(needs, err)
		o.FollowUp = optionOf(nil, f.mayFollowUp(ctx, s.db, who, p))
		out[p.ID] = o
	}
	return out, nil
}

// facts looks up what decisions depend on, each thing once: an action has facts of its own, and a list shares them between its changes.
type facts struct {
	s           *Service
	open        func(context.Context) error
	pipelines   map[string]pipelineFact
	switches    map[[2]string]switchFact
	tools       map[[2]string]toolFact
	voters      map[string]*electorate
	use         map[[2]string]error
	denies      []*StandingRule
	askedDenies bool
	// list is what only a list keeps between its changes, nil for an action, which asks for each of these again.
	list *listFacts
}

type listFacts struct {
	guards  map[OriginKind]Guard
	reports map[string]reportFact
	actives map[string]error
	others  map[string]otherAccounts
	members map[string][]Member
}

type reportFact struct {
	served    *pluginserve.ServedTools
	connected bool
	err       error
}

// listFacts are facts for showing ps, so that what is asked of the database goes by how many pipelines, agents and people there are and not by how many changes.
func (s *Service) listFacts(ctx context.Context, ps []*Proposal) *facts {
	f := s.facts()
	f.list = &listFacts{guards: map[OriginKind]Guard{}, reports: map[string]reportFact{}, actives: map[string]error{}, others: map[string]otherAccounts{}, members: map[string][]Member{}}
	s.guardMu.RLock()
	defer s.guardMu.RUnlock()
	for kind, g := range s.guards {
		if l, ok := g.(ListGuard); ok {
			g = l.ForList(ctx, ps)
		}
		f.list.guards[kind] = g
	}
	return f
}

func (f *facts) guard(p *Proposal) (Guard, error) {
	if f.list != nil {
		if g := f.list.guards[p.OriginKind()]; g != nil {
			return g, nil
		}
	}
	return f.s.guard(p)
}

func (f *facts) report(ctx context.Context, pipeline string) (*pluginserve.ServedTools, bool, error) {
	if f.list == nil {
		return f.s.report(ctx, pipeline)
	}
	r, ok := f.list.reports[pipeline]
	if !ok {
		r.served, r.connected, r.err = f.s.report(ctx, pipeline)
		f.list.reports[pipeline] = r
	}
	return r.served, r.connected, r.err
}

// known is whether who may see p, asked through q unless a list has it already.
func (f *facts) known(ctx context.Context, q Queryer, p *Proposal, who Person) error {
	if f.list == nil {
		return f.s.known(ctx, q, p, who)
	}
	voters, err := f.electorate(ctx, p)
	if err != nil {
		return err
	}
	return knownTo(p, voters, who, func() error { return f.stillActive(ctx, q, who) })
}

// members is for a list. Each caller gets its own copy, since who counts differs between changes.
func (f *facts) members(ctx context.Context, pipelineID string, named []ApproverRef) ([]Member, error) {
	users, teams := splitRefs(named)
	key := pipelineID + "|" + strings.Join(users, ",") + "|" + strings.Join(teams, ",")
	all, ok := f.list.members[key]
	if !ok {
		var err error
		if all, err = f.s.deps.People.Members(ctx, f.s.db, pipelineID, named); err != nil {
			return nil, err
		}
		f.list.members[key] = all
	}
	return slices.Clone(all), nil
}

func (f *facts) stillActive(ctx context.Context, q Queryer, who Person) error {
	if f.list == nil {
		return stillActive(ctx, q, who)
	}
	err, ok := f.list.actives[who.userID]
	if !ok {
		err = stillActive(ctx, q, who)
		f.list.actives[who.userID] = err
	}
	return err
}

type pipelineFact struct {
	name    string
	binding *pluginserve.Binding
	err     error
}

type switchFact struct {
	on  bool
	err error
}

type toolFact struct {
	sa  *servedTool
	err error
}

func (s *Service) facts() *facts {
	var (
		asked bool
		why   error
	)
	return &facts{
		s: s, pipelines: map[string]pipelineFact{}, switches: map[[2]string]switchFact{}, tools: map[[2]string]toolFact{}, voters: map[string]*electorate{}, use: map[[2]string]error{},
		open: func(ctx context.Context) error {
			if !asked {
				asked, why = true, s.allowed(ctx)
			}
			return why
		},
	}
}

func (f *facts) pipeline(ctx context.Context, id string) (string, *pluginserve.Binding, error) {
	p, ok := f.pipelines[id]
	if !ok {
		p.name, p.binding, p.err = f.s.pipelineNow(ctx, id)
		f.pipelines[id] = p
	}
	return p.name, p.binding, p.err
}

func (f *facts) tool(ctx context.Context, pipeline, tool string) (*servedTool, error) {
	key := [2]string{pipeline, tool}
	t, ok := f.tools[key]
	if !ok {
		served, connected, err := f.report(ctx, pipeline)
		if t.err = err; err == nil {
			t.sa, t.err = pick(served, connected, pipeline, tool)
		}
		f.tools[key] = t
	}
	return t.sa, t.err
}

func (f *facts) toolOn(ctx context.Context, pipeline, tool string) (bool, error) {
	key := [2]string{pipeline, tool}
	t, ok := f.switches[key]
	if !ok {
		t.on, t.err = f.s.deps.Switches.ToolOn(ctx, pipeline, tool)
		f.switches[key] = t
	}
	return t.on, t.err
}

// whyOff is why a tool that is not on cannot be used: switching it on may not be what helps.
func (f *facts) whyOff(ctx context.Context, p *Proposal) error {
	source := p.Source
	if p.PipelineID != "" {
		name, _, err := f.pipeline(ctx, p.PipelineID)
		if errors.Is(err, ErrPipelineDeleted) {
			return err
		}
		if name != "" {
			source = name
		}
	}
	why, err := f.s.explain(ctx, source, p.Action)
	switch {
	case err != nil:
		return err
	case why.Cause == pipelinetools.CauseStarting || why.Cause == pipelinetools.CauseNotRunning:
		// It is on in the database and was not a moment ago, or a stand-in says it is off
		return &pipelinetools.Why{Cause: pipelinetools.CauseToolOff, Pipeline: source, Tool: p.Action}
	}
	return why
}

// electorate is read outside any transaction, for changes as they were saved.
func (f *facts) electorate(ctx context.Context, p *Proposal) (*electorate, error) {
	of := alike(p)
	if len(p.Approvers) == 0 {
		// With nobody named it goes by the pipeline alone
		of = &Proposal{PipelineID: p.PipelineID}
	}
	key, err := json.Marshal(of)
	if err != nil {
		return nil, err
	}
	if e := f.voters[string(key)]; e != nil {
		return e, nil
	}
	read := func(named []ApproverRef) ([]Member, error) {
		return f.s.deps.People.Members(ctx, f.s.db, p.PipelineID, named)
	}
	if f.list != nil {
		read = func(named []ApproverRef) ([]Member, error) { return f.members(ctx, p.PipelineID, named) }
	}
	e, err := electorateOf(ctx, f.s.db, p, read, f.guard)
	if err != nil {
		return nil, err
	}
	f.voters[string(key)] = e
	return e, nil
}

func (f *facts) mayStillUse(ctx context.Context, kind, id string) error {
	key := [2]string{kind, id}
	err, ok := f.use[key]
	if !ok {
		err = f.s.mayStillUse(ctx, kind, id)
		f.use[key] = err
	}
	return err
}

// runs is the runner's side of every one of them: that the tool may run and its runner is there to run it.
func (f *facts) runs(ctx context.Context, p *Proposal) (*servedTool, error) {
	if err := f.mayRun(ctx, p); err != nil {
		return nil, err
	}
	sa, err := f.tool(ctx, p.Source, p.Action)
	if err != nil {
		return nil, err
	}
	if !sa.connected {
		return nil, ErrRunnerOffline
	}
	return sa, nil
}

// mayDecide is what every decision takes but turning a change down: a person's own sign-in and permission to approve.
func (s *Service) mayDecide(ctx context.Context, who Person) error {
	if err := s.deciding(ctx, who); err != nil {
		return err
	}
	if !who.approves {
		return errMayNotApprove
	}
	return nil
}

// mayGive is mayDecide for an approval, which someone in chat may give as well when the instance allows that. They came with no request whose route asked for tool:use, so it is asked for here.
func (s *Service) mayGive(ctx context.Context, q Queryer, who Person) error {
	if who.chat == "" {
		return s.mayDecide(ctx, who)
	}
	if err := s.stopping(ctx, who); err != nil {
		return err
	}
	if !who.direct {
		return &approveInMarmot{"changes are only approved from chat in a direct message"}
	}
	if s.deps.ChatApprovals == nil {
		return &approveInMarmot{"approving from chat is switched off"}
	}
	on, err := s.deps.ChatApprovals(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("Could not tell whether changes may be approved from chat, so this one was not")
		return &approveInMarmot{"Marmot could not check whether approving from chat is allowed"}
	}
	if !on {
		return &approveInMarmot{"approving from chat is switched off"}
	}
	if !who.approves {
		return errMayNotApprove
	}
	uses, err := s.deps.People.Holds(ctx, q, ApproverUser, who.userID, "tool", "use")
	if err != nil {
		return err
	}
	if !uses {
		return errMayNotApprove
	}
	return nil
}

var errMayNotApprove = fmt.Errorf("%w: you need permission to approve changes", ErrNotAllowed)

// mayPlan is what a decision that plans something takes.
func (s *Service) mayPlan(ctx context.Context, who Person) error {
	if err := s.mayDecide(ctx, who); err != nil {
		return err
	}
	if !who.views {
		return fmt.Errorf("%w: you need permission to view assets", ErrNotAllowed)
	}
	return nil
}

// mayApprove is everything about approving p that can be asked before p is locked. What is left is standing's.
func (f *facts) mayApprove(ctx context.Context, who Person, p *Proposal) (*servedTool, error) {
	if err := f.s.mayGive(ctx, f.s.db, who); err != nil {
		return nil, err
	}
	voters, err := f.electorate(ctx, p)
	if err != nil {
		return nil, err
	}
	if err := knownTo(p, voters, who, func() error { return f.stillActive(ctx, f.s.db, who) }); err != nil {
		return nil, err
	}
	return f.couldRun(ctx, p)
}

// couldRun checks that p waits and would run as it was planned.
func (f *facts) couldRun(ctx context.Context, p *Proposal) (*servedTool, error) {
	if !isOpen(p.Status) || !p.ExpiresAt.After(f.s.now()) {
		return nil, ErrClosed
	}
	if err := f.unchanged(ctx, p); err != nil {
		return nil, err
	}
	sa, err := f.runs(ctx, p)
	if err != nil {
		return nil, err
	}
	return sa, changed(p, sa)
}

// approvalNeeds is what an approval that mayApprove allows still asks of who, or why it is refused after all.
func (f *facts) approvalNeeds(ctx context.Context, who Person, p *Proposal) ([]string, error) {
	if p.Version == "" {
		return nil, ErrPlanAgain
	}
	voters, err := f.electorate(ctx, p)
	if err != nil {
		return nil, err
	}
	sa, err := f.tool(ctx, p.Source, p.Action)
	if err != nil {
		return nil, err
	}
	st, err := standingOf(p, voters, sa, who, f.s.now().UTC())
	if err != nil {
		return nil, err
	}
	return st.needs, st.chatRefuses(who)
}

// standing is where someone's approval of a change would leave it.
type standing struct {
	me    Member
	pool  []Member
	rule  string
	floor int
	// lapsed is set when the approvals given so far ran out.
	lapsed bool
	needs  []string
}

// chatRefuses says why who, when they are in chat, has to approve in Marmot instead: chat only ever gives the one approval a change needs, and nothing there stands for a recent sign-in or a typed name.
func (st *standing) chatRefuses(who Person) error {
	n := needed(st.rule, st.floor)
	switch {
	case who.chat == "":
		return nil
	case st.rule == RuleSoleAdmin || slices.Contains(st.needs, NeedsConfirmName):
		return &approveInMarmot{"the name of its target has to be typed"}
	case n != 1:
		return &approveInMarmot{fmt.Sprintf("it needs %d approvals", n)}
	case len(st.needs) > 0:
		return &approveInMarmot{"it needs a recent sign-in"}
	}
	return nil
}

// standingOf says whether who may approve p now, given who may at all and what the runner reports.
func standingOf(p *Proposal, voters *electorate, sa *servedTool, who Person, now time.Time) (*standing, error) {
	st := &standing{pool: active(voters.all)}
	var ok bool
	if st.me, ok = find(st.pool, who.userID); !ok {
		return nil, ErrNotAllowed
	}
	st.floor = max(p.approvalsFloor, minApprovals(sa.spec, sa.policy.Approvals), 1)
	st.rule = ruleFor(p.Risk, st.floor, st.pool)
	if st.rule == RuleSoleAdmin && p.ApprovalRule != RuleSoleAdmin {
		return nil, fmt.Errorf("%w: fewer people may approve it than when it was planned", ErrPlanAgain)
	}
	if err := decider(p, st.me, st.rule, sa.policy); err != nil {
		return nil, err
	}
	st.lapsed = p.Status == StatusApproving && (p.ApprovalExpiresAt == nil || !p.ApprovalExpiresAt.After(now))
	if !st.lapsed && slices.ContainsFunc(p.Approvals, func(a Approval) bool { return a.UserID == who.userID }) {
		return nil, ErrAlreadyApproved
	}
	if NeedsRecentSignIn(p.Risk, p.Reversibility) && !auth.SignedInRecently(who.authenticatedAt, now) {
		st.needs = append(st.needs, NeedsRecentSignInAgain)
	}
	if st.rule == RuleSoleAdmin {
		if err := soleAdminAccepted(st.floor, sa); err != nil {
			return nil, err
		}
		if confirmName(p) == "" {
			return nil, fmt.Errorf("%w: its target has no name to type, so one person alone cannot approve it", ErrNotAllowed)
		}
		st.needs = append(st.needs, NeedsConfirmName)
	}
	if p.Path == PathBreakGlass && (st.lapsed || !slices.ContainsFunc(p.Approvals, func(a Approval) bool {
		m, ok := find(st.pool, a.UserID)
		return ok && a.Reason != "" && decider(p, m, st.rule, sa.policy) == nil
	})) {
		st.needs = append(st.needs, NeedsReason)
	}
	return st, nil
}

// askedFor reports whether who asked for p. An undo was asked for by whoever wanted it, and not by who the change it undoes acts as.
func askedFor(p *Proposal, who Person) bool {
	by := p.AskedBy()
	return by.Type == ApproverUser && by.ID == who.userID
}

// mayReject is asked with p locked. Withdrawing what one asked for takes no more than being active still, since it only ever stops something.
func (f *facts) mayReject(ctx context.Context, q Queryer, who Person, p *Proposal) error {
	if askedFor(p, who) {
		if err := f.s.stopping(ctx, who); err != nil {
			return err
		}
		if err := f.stillActive(ctx, q, who); err != nil {
			return err
		}
	} else {
		if err := f.s.stopping(ctx, who); err != nil {
			return err
		}
		if !who.approves {
			return errMayNotApprove
		}
		if err := f.known(ctx, q, p, who); err != nil {
			return err
		}
	}
	if !isOpen(p.Status) {
		return ErrClosed
	}
	return nil
}

func (f *facts) mayFollowUp(ctx context.Context, q Queryer, who Person, p *Proposal) error {
	if err := f.s.deciding(ctx, who); err != nil {
		return err
	}
	if err := f.known(ctx, q, p, who); err != nil {
		return err
	}
	if p.FollowUp != FollowUpOpen {
		return ErrNoFollowUp
	}
	return nil
}

// plannable includes a change somebody declined, which is how a decline is taken back.
func plannable(p *Proposal) bool {
	return p.Status == StatusStale || isOpen(p.Status) || (p.Status == StatusRejected && !p.Cancelled)
}

// mayReplan checks everything about planning p again short of planning it, and moves p to what its pipeline is now.
func (f *facts) mayReplan(ctx context.Context, who Person, p *Proposal) (*servedTool, error) {
	if err := f.s.mayPlan(ctx, who); err != nil {
		return nil, err
	}
	if err := f.known(ctx, f.s.db, p, who); err != nil {
		return nil, err
	}
	if err := f.mayStillUse(ctx, ApproverUser, who.userID); err != nil {
		return nil, err
	}
	if !plannable(p) {
		return nil, ErrNotPlannable
	}
	if p.Status == StatusRejected {
		// A no is taken back by who gave it or by someone who may approve, and not by whoever only asked
		voters, err := f.electorate(ctx, p)
		if err != nil {
			return nil, err
		}
		m, ok := find(active(voters.all), who.userID)
		if (!ok || !m.counts && !m.Admin) && p.DecidedBy != cleanLine(who.subject(), 255) {
			return nil, ErrNotAllowed
		}
	}
	if p.UndoOf != "" && !isOpen(p.Status) && p.undoTaken {
		return nil, errUndoTaken
	}
	if err := f.follow(ctx, p); err != nil {
		return nil, err
	}
	if err := f.mayRun(ctx, p); err != nil {
		return nil, err
	}
	if err := f.askerMayStill(ctx, p); err != nil {
		return nil, refused("It cannot be planned again: %v.", err)
	}
	sa, err := f.runs(ctx, p)
	if err != nil {
		return nil, err
	}
	if sa.spec.ReadOnly() {
		return nil, denied("%s only reads now, so there is nothing to approve.", p.Action)
	}
	if p.Params, err = checkParams(sa.spec, p.Params); err != nil {
		return nil, refused("It cannot be planned again: %v.", err)
	}
	return sa, nil
}

var errUndoTaken = fmt.Errorf("%w: an undo of it is already waiting or done", ErrNotUndoable)

// mayUndo checks everything about undoing orig short of planning it, and returns the change that would.
func (f *facts) mayUndo(ctx context.Context, who Person, orig *Proposal) (*Proposal, *servedTool, []string, error) {
	no := func(err error) (*Proposal, *servedTool, []string, error) { return nil, nil, nil, err }
	if err := f.s.mayPlan(ctx, who); err != nil {
		return no(err)
	}
	if err := f.known(ctx, f.s.db, orig, who); err != nil {
		return no(err)
	}
	if err := f.mayAskUndo(ctx, orig, who); err != nil {
		return no(err)
	}
	if err := f.mayStillUse(ctx, ApproverUser, who.userID); err != nil {
		return no(err)
	}
	if err := undoable(orig); err != nil {
		return no(err)
	}
	undo := orig.Result.Undo
	p := &Proposal{
		ID: uuid.NewString(), TaskID: orig.TaskID, TaskName: orig.TaskName, RunID: orig.RunID, Origin: orig.Origin, PipelineID: orig.PipelineID, Source: orig.Source, binding: orig.binding, Action: undo.Action, Params: undo.Params,
		RunAs: orig.RunAs, actor: who.subject(), Approvers: orig.Approvers, TriggerTarget: orig.TriggerTarget, UndoOf: orig.ID, UndoAskedByID: who.userID,
		Reason: Reason{Text: cleanLine("Undo of "+orig.Action+" on "+orig.Target+", asked for by "+who.username+".", 1000), WrittenBy: AuthorMarmot},
	}
	if err := f.follow(ctx, p); err != nil {
		return no(err)
	}
	if err := f.mayRun(ctx, p); err != nil {
		return no(err)
	}
	if err := f.isInverse(ctx, orig, undo.Action); err != nil {
		return no(err)
	}
	sa, err := f.runs(ctx, p)
	if err != nil {
		return no(err)
	}
	if sa.spec.ReadOnly() {
		return no(fmt.Errorf("%w: its undo only reads", ErrNotUndoable))
	}
	// The undo comes from the plugin rather than a model, and is held to its own manifest entry all the same.
	if p.Params, err = checkParams(sa.spec, undo.Params); err != nil {
		return no(fmt.Errorf("%w: its undo does not fit the plugin's own rules: %v", ErrNotUndoable, err))
	}
	p.Risk, p.Reversibility, p.ManifestDigest = max(int(sa.spec.Risk), orig.Risk), string(sa.spec.Reversibility), sa.digest
	p.ToolTitle = cleanLine(sa.spec.Title, 200)
	p.approvalsFloor = max(orig.approvalsFloor, minApprovals(sa.spec, sa.policy.Approvals))
	if p.Risk >= int(pluginsdk.RiskDestructive) {
		p.approvalsFloor = max(p.approvalsFloor, 2)
	}
	var needs []string
	if NeedsRecentSignIn(orig.Risk, orig.Reversibility) && !auth.SignedInRecently(who.authenticatedAt, f.s.now()) {
		needs = []string{NeedsRecentSignInAgain}
	}
	return p, sa, needs, nil
}
