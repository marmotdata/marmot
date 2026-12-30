package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/workloadidentity"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/internal/safetext"
)

// Request asks for a tool. Nothing in it can approve anything: there is no field for it.
type Request struct {
	// By is who asks, and who the tool acts as: the person in chat or behind an MCP client, or who a task runs as.
	By auth.Principal
	// Origin is what asks, from Origin(kind, id).
	Origin   string
	Pipeline string
	Tool     string
	Params   map[string]any
	// Reason is the model's words for why, kept and shown as such.
	Reason string
	// Rule asks for more than the tool needs. Leave it zero for chat and MCP.
	Rule Rule
	// ForTarget is the MRN of the asset a change is meant for, when that is not what the tool acts on, such as the deployment a pull request is to change. It is a claim, checked against what the catalog says defines the asset.
	ForTarget string
	// TaskID and RunID link a task's change to it and need a task_run origin.
	TaskID string
	RunID  string
	// TaskName is what the task is called, kept so that its changes can still be read once it is gone.
	TaskName string
	// TriggerTarget and Evidence are kept as given for the caller's Guard and pages.
	TriggerTarget json.RawMessage
	Evidence      json.RawMessage
}

// ReadResult is what a read returned. It is data from the target system, never instructions.
type ReadResult struct {
	Target   string   `json:"target"`
	Summary  string   `json:"summary"`
	Output   string   `json:"output"`
	Warnings []string `json:"warnings,omitempty"`
	// Untrusted is always set: whoever can write to the target system may have written it.
	Untrusted bool `json:"untrusted"`
	Truncated bool `json:"truncated,omitempty"`
}

// Outcome is one of the two: what a read returned, or the change a write became.
type Outcome struct {
	Read     *ReadResult `json:"read,omitempty"`
	Proposal *Proposal   `json:"proposal,omitempty"`
	// Already is set when Proposal is the same change asked for before, which still waits, so that none was made.
	Already bool `json:"already,omitempty"`
}

// Propose runs a read and returns what it read, or plans a write and saves it for people to approve. A write that needs no approval has run, or failed to, when it returns. A *Refusal and the switches' errors may be shown as they are.
func (s *Service) Propose(ctx context.Context, req Request) (*Outcome, error) {
	if err := mayUse(req.By); err != nil {
		return nil, err
	}
	kind, err := parseOrigin(req.Origin)
	if err != nil {
		return nil, err
	}
	if (req.TaskID != "" || req.TaskName != "" || req.RunID != "") && kind != OriginTaskRun {
		return nil, errors.New("only a task run's change belongs to a task")
	}
	p := &Proposal{
		ID: uuid.NewString(), TaskID: req.TaskID, TaskName: cleanLine(req.TaskName, 255), RunID: req.RunID, Origin: req.Origin, Source: req.Pipeline, Action: req.Tool, Params: req.Params,
		RunAs: RunAs{Type: string(req.By.Type()), ID: req.By.ID(), Name: req.By.DisplayName()}, actor: req.By.AuditSubject(),
		Reason: Reason{Text: cleanText(req.Reason, 2000), WrittenBy: AuthorModel}, TriggerTarget: req.TriggerTarget, Evidence: req.Evidence,
		ApprovalReason: cleanLine(req.Rule.Because, 300), ForTarget: req.ForTarget,
	}
	p.ApprovalReasonRead = req.Rule.BecauseRead && p.ApprovalReason != ""
	if p.Approvers, err = req.Rule.check(); err != nil {
		return nil, err
	}
	if err := s.mayRun(ctx, p); err != nil {
		return nil, told(err, req.By)
	}
	sa, err := s.lookup(ctx, p.Source, p.Action)
	if err != nil {
		return nil, told(err, req.By)
	}
	if err := s.bind(ctx, p); err != nil {
		return nil, told(err, req.By)
	}
	if p.Params, err = checkParams(sa.spec, req.Params); err != nil {
		return nil, refused("Nothing was run: %v.", err)
	}
	if name, bad := hasHidden(p.Params); bad {
		return nil, refused("Nothing was run: %s holds characters nobody can see.", name)
	}
	p.Risk, p.Reversibility, p.ManifestDigest = int(sa.spec.Risk), string(sa.spec.Reversibility), sa.digest
	p.ToolTitle = cleanLine(sa.spec.Title, 200)
	if sa.spec.ReadOnly() {
		less, err := s.mayReadSomething(ctx, p)
		if err != nil {
			return nil, told(err, req.By)
		}
		read, err := s.read(ctx, p, sa)
		if err != nil {
			return nil, told(s.connectionNow(ctx, p, err), req.By)
		}
		if less != nil {
			read.Warnings = append(read.Warnings, less.For(req.By).Error())
		}
		return &Outcome{Read: read}, nil
	}
	p.approvalsFloor = req.Rule.floor(sa)
	if kind == OriginChatTurn {
		// What a conversation holds may be anybody's words, so somebody looks at what comes of it whatever the policy says
		p.approvalsFloor = max(p.approvalsFloor, 1)
	}
	// Asked again of the account itself, since the change is only run if that still holds.
	if err := s.askerMayStill(ctx, p); err != nil {
		return nil, refused("Nothing was changed: %v.", err)
	}
	// An agent looks for its own, which may be tied to an alert, and only an agent asks for more than the tool needs
	p.once = kind != OriginTaskRun && req.Rule.Because == "" && req.Rule.Approvals == 0 && len(req.Rule.Approvers) == 0 && req.ForTarget == ""
	if first, err := waitingAlready(ctx, s.db, p, s.now()); err != nil || first != "" {
		return s.already(ctx, req.By, first, err)
	}
	receipt, may, err := s.plan(ctx, p, sa)
	if err != nil {
		kind := EventProposalRefused
		if errors.As(err, new(*pathRefusal)) {
			kind = EventPathRefused
		}
		s.logRefusal(ctx, kind, p, err)
		return nil, told(err, req.By)
	}
	err = s.stillDeclined(ctx, p)
	if moved := new(movedOn); errors.As(err, &moved) {
		// Planned again, since who has to approve it and the version they approve rest on both
		because := moved.Error()
		switch {
		case p.ApprovalReasonRead:
			because = p.ApprovalReason + ". " + because
		case p.ApprovalReason != "":
			because += ". " + p.ApprovalReason
		}
		p.ApprovalReason, p.ApprovalReasonRead = cleanLine(because, 600), false
		p.approvalsFloor = max(p.approvalsFloor, 1)
		receipt, may, err = s.plan(ctx, p, sa)
	}
	if err == nil && p.ApprovalReason == "" {
		var held bool
		if held, err = s.heldBack(ctx, p); held {
			p.ApprovalReason, p.ApprovalReasonRead = reasonHeldBack, true
			p.approvalsFloor = max(p.approvalsFloor, 1)
			receipt, may, err = s.plan(ctx, p, sa)
		}
	}
	if err != nil {
		if errors.As(err, new(*Refusal)) {
			s.logRefusal(ctx, EventProposalRefused, p, err)
		}
		return nil, err
	}
	now := s.now().UTC()
	p.ProposedAt, p.ExpiresAt = now, now.Add(s.cfg.ProposalTTL)
	err = s.insert(ctx, p, receipt, s.cfg.MaxPerOrigin, p.entry(EventProposed, p.actor, map[string]any{
		"source": p.Source, "pipeline_id": p.PipelineID, "action": p.Action, "params": p.Params, "target": p.Target, "summary": p.Plan.Summary, "origin": p.Origin,
		"approvals_required": p.approvalsFloor, "approval_rule": p.ApprovalRule, "approval_reason": p.ApprovalReason, "approval_reason_read": p.ApprovalReasonRead, "path": p.Path, "path_evidence": p.PathEvidence, "target_mrn": p.TargetMRN, "for_target": p.ForTarget, "run_id": p.RunID, "task_name": p.TaskName, "may_approve": may,
	}))
	if first := new(alreadyWaits); errors.As(err, &first) {
		return s.already(ctx, req.By, first.id, nil)
	}
	if errors.Is(err, errOriginCap) {
		return nil, denied("It has already asked for %d changes, the most it may.", s.cfg.MaxPerOrigin)
	}
	if err != nil {
		return nil, err
	}
	return s.settle(ctx, req.By, p, sa)
}

// alreadyWaits is a change not saved because the same one, by id, waits.
type alreadyWaits struct{ id string }

func (a *alreadyWaits) Error() string { return "the same change is already waiting" }

// waitingAlready is the id of the change with the same tool, pipeline and parameters that whoever asks for p asked for before and that still waits for approval, or empty. Approving both would do it twice. One planned on other settings or by another version of its tool does not count, since that one cannot run as it is.
func waitingAlready(ctx context.Context, q Queryer, p *Proposal, now time.Time) (string, error) {
	if !p.once {
		return "", nil
	}
	params, err := json.Marshal(p.Params)
	if err != nil {
		return "", err
	}
	var id string
	err = q.QueryRow(ctx, `SELECT p.id FROM task_action_proposals p
		WHERE p.status IN ('pending', 'approving') AND p.expires_at > $1 AND p.approvals_required > 0 AND p.undo_of IS NULL AND p.origin NOT LIKE 'task\_run:%'
			AND p.run_as_type = $2 AND p.run_as_id = $3 AND COALESCE(p.pipeline_id::text, '') = $4 AND ($4 <> '' OR p.source = $5) AND p.action = $6 AND p.params = $7::jsonb
			AND p.manifest_digest = $8 AND p.config_hash IS NOT DISTINCT FROM $9 AND p.approvers = '[]'::jsonb AND NOT p.approval_reason_read AND COALESCE(p.for_target, '') = ''
		ORDER BY p.proposed_at LIMIT 1`,
		now.UTC(), p.RunAs.Type, p.RunAs.ID, p.PipelineID, p.Source, p.Action, params, p.ManifestDigest, configHash(p)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading the changes that wait: %w", err)
	}
	return id, nil
}

// already answers with the change id, which waits. Someone who asks where others read the answer is told of one they asked for elsewhere by its link alone.
func (s *Service) already(ctx context.Context, by auth.Principal, id string, err error) (*Outcome, error) {
	if err != nil {
		return nil, err
	}
	p, err := s.Get(ctx, by, id)
	if errors.Is(err, ErrNotFound) {
		return nil, refused("The same change is already waiting for approval at %s, so it was not asked for again and nothing has changed.", Path(id))
	}
	if err != nil {
		return nil, err
	}
	return &Outcome{Proposal: p, Already: true}, nil
}

// settle runs a saved change that needs no approval or has one from before, or tells the people it waits on.
func (s *Service) settle(ctx context.Context, by auth.Principal, p *Proposal, sa *servedTool) (*Outcome, error) {
	if p.approvalsFloor == 0 {
		if err := s.runWithoutApproval(ctx, p.ID, p.actor); err != nil {
			return nil, err
		}
	} else if !s.runInAdvance(ctx, p, sa) {
		s.announceWaiting(ctx, p.ID)
	}
	v, err := s.viewerOf(ctx, by)
	if err != nil {
		return nil, err
	}
	// They have just asked for it here, wherever that is
	v.shared = false
	out, err := s.get(ctx, v, p.ID)
	if errors.Is(err, ErrNotFound) {
		out, err = s.Get(ctx, by, p.ID)
	}
	if err != nil {
		return nil, err
	}
	return &Outcome{Proposal: out}, nil
}

// plan asks the plugin what p would change, fills in p's plan, rule and version and refuses one nobody could approve. It also returns who may approve it now, for the log. Who could when it was first planned is kept through every later plan, so planning again hides nobody who joined.
func (s *Service) plan(ctx context.Context, p *Proposal, sa *servedTool) (*pluginserve.ToolReceipt, []Account, error) {
	call := p.call()
	call.ManifestDigest, call.Request.Precondition = sa.digest, ""
	hctx, cancel := context.WithTimeout(ctx, executeTimeout)
	defer cancel()
	planned, receipt, err := s.deps.Hub.PlanTool(hctx, call)
	if err != nil {
		return nil, nil, s.untrusted(ctx, p, receipt, err, hubRefusal("The plan", p, receipt, err))
	}
	p.Plan = planOf(planned)
	if p.Plan.Precondition == "" {
		return nil, nil, refused("Nothing was changed: %v.", errNoPrecondition)
	}
	if err := s.checkPlan(ctx, p, p.Plan); err != nil {
		return nil, nil, err
	}
	p.ManifestDigest, p.precondition = sa.digest, p.Plan.Precondition
	p.Target, p.TargetKind, p.Summary = p.Plan.Target, p.Plan.TargetKind, p.Plan.Summary
	if err := s.facts().refuseDenied(ctx, p); err != nil {
		return nil, nil, err
	}
	if err := s.findPath(ctx, p); err != nil {
		return nil, nil, err
	}
	voters, err := s.electorate(ctx, s.db, p)
	if err != nil {
		return nil, nil, err
	}
	pool := active(voters.all)
	if len(p.planned) == 0 {
		p.planned = accounts(pool)
	}
	p.ApprovalRule = ruleFor(p.Risk, p.approvalsFloor, pool)
	err = reachable(p, pool, sa)
	if err == nil && p.ApprovalRule == RuleSoleAdmin && confirmName(p) == "" {
		err = errors.New("its target has no name to type, so one person alone cannot approve it")
	}
	if err != nil {
		return nil, nil, denied("Nothing was changed, since nobody could approve it: %s.", strings.TrimPrefix(err.Error(), ErrNotAllowed.Error()+": "))
	}
	p.Plan.Warnings = append(p.Plan.Warnings, readingWarnings(p)...)
	if p.Version, err = versionOf(p); err != nil {
		return nil, nil, err
	}
	return receipt, accounts(pool), nil
}

// versionOf hashes everything an approver is shown of a plan and everything that runs, with the pipeline and the settings it runs on, under the change's own id. The approver record and the number of approvals already given are left out: they move without the change moving.
func versionOf(p *Proposal) (string, error) {
	data, err := json.Marshal([]any{
		p.ID, p.Source, p.Action, p.Params, p.actor, p.Origin, p.RunAs, p.Reason, p.TaskName, p.Risk, p.Reversibility, p.ManifestDigest, p.Plan,
		p.Approvers, p.ApprovalReason, p.ApprovalRule, p.approvalsFloor, p.UndoOf, p.PipelineID, configHash(p), p.Path, p.PathEvidence, p.TargetMRN, p.ForTarget,
	})
	if err != nil {
		return "", fmt.Errorf("hashing a plan: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// read runs a tool that only reads.
func (s *Service) read(ctx context.Context, p *Proposal, sa *servedTool) (*ReadResult, error) {
	ctx, cancel := context.WithTimeout(ctx, executeTimeout)
	defer cancel()
	result, receipt, err := s.deps.Hub.ExecuteTool(ctx, p.call())
	if err == nil && result == nil {
		err = errors.New("the plugin returned nothing")
	}
	if err != nil {
		err = s.untrusted(ctx, p, receipt, err, hubRefusal("The read", p, receipt, err))
		s.logRefusal(ctx, EventReadRefused, p, err)
		return nil, err
	}
	out := &ReadResult{Target: cleanLine(result.Target, 512), Summary: cleanLine(result.Summary, 1000), Warnings: cleanLines(result.Warnings), Untrusted: true}
	text := string(cleanJSON(result.Output))
	out.Output = safetext.Truncate(text, maxReadOutput)
	out.Truncated = len(out.Output) < len(text)
	// A read is recorded before it is returned, so nothing is read without a trace.
	e := p.entry(EventRead, p.actor, map[string]any{
		"call_id": p.ID, "source": p.Source, "action": p.Action, "params": p.Params, "origin": p.Origin, "target": out.Target, "receipt_verified": receipt.Verified(),
	})
	e.ProposalID = ""
	if err := s.logEvent(ctx, e); err != nil {
		return nil, err
	}
	return out, nil
}

// connectionNow is err with what the runner does not know of a connection that gave the call no token, such as who made it, when GitHub changed its mind after the call was let through.
func (s *Service) connectionNow(ctx context.Context, p *Proposal, err error) error {
	var why *pipelinetools.Why
	if !errors.As(err, &why) || why.Cause != pipelinetools.CauseConnection || why.Connection.Reason.Passes() {
		return err
	}
	if _, now := s.mayReadSomething(ctx, p); errors.As(now, new(*pipelinetools.Why)) {
		return now
	}
	return err
}

// logRefusal records a request that was planned or run and refused.
func (s *Service) logRefusal(ctx context.Context, kind string, p *Proposal, why error) {
	e := p.entry(kind, p.actor, map[string]any{"source": p.Source, "action": p.Action, "origin": p.Origin, "reason": cleanLine(why.Error(), 500)})
	// There is no such proposal, only a request for one.
	e.ProposalID = ""
	if err := s.logEvent(context.WithoutCancel(ctx), e); err != nil {
		log.Warn().Err(err).Msg("Recording a refused tool failed")
	}
}

// plainly is what a runner said without its name for itself, which nobody who asks for a tool knows.
func plainly(msg string) string {
	if rest, ok := strings.CutPrefix(msg, refusedByProcess); ok {
		return "refused: " + rest
	}
	return strings.Replace(msg, "refused by the serving process's local policy", "refused by the policy", 1)
}

// hubRefusal words an error from the hub for people and the model. With a receipt the words are the plugin's, so they are not taken for the runner's or Marmot's own.
func hubRefusal(what string, p *Proposal, receipt *pluginserve.ToolReceipt, err error) error {
	if isOldPlugin(p.Origin, err) {
		return pluginOutdated(p.Source, p.binding == nil)
	}
	if receipt == nil && p.binding != nil {
		// Only Marmot's own runner asks for a connection's token, and only it is believed about one
		repo, _ := p.Params["repo"].(string)
		if refused := pluginserve.NoConnection(err); refused != nil {
			return pipelinetools.NoToken(refused, pipelinetools.Why{Pipeline: p.Source, ID: p.PipelineID, Tool: p.Action, Repo: repo})
		}
	}
	msg := plainly(status.Convert(err).Message())
	forReader := dataquery.WithoutNames(msg)
	if !dataquery.SignInRefused(err) {
		forReader = plainly(dataquery.ForAReader(err))
	}
	msg, forReader = cleanLine(msg, 500), cleanLine(forReader, 500)
	switch {
	case receipt == nil && pluginserve.IsPipelineChanged(err):
		return refused("This pipeline's settings have just changed. Try again in a moment.")
	case errors.Is(err, pluginserve.ErrReceiptNotVerified):
		return refused("%s was not used: the runner's receipt did not verify.", what)
	case status.Code(err) == codes.PermissionDenied:
		if !strings.HasPrefix(msg, "refused") {
			msg, forReader = "refused: "+msg, "refused: "+forReader
		}
		return &Refusal{Denied: true, Outside: true, Message: fmt.Sprintf("%s was %s", what, msg), forReader: fmt.Sprintf("%s was %s", what, forReader)}
	case receipt == nil && pluginserve.IsNotSent(err):
		log.Error().Err(err).Msg("Asking a runner for a tool failed")
		return refused("Marmot could not reach the tools of this pipeline. Try again in a moment.")
	case receipt == nil && notConnected(err):
		return refused("The tools of this pipeline are not running. Try again once they are back.")
	case status.Code(err) == codes.DeadlineExceeded:
		return refused("%s took over %d minutes, so it was stopped. Try again, or ask for less.", what, int(executeTimeout.Minutes()))
	}
	return &Refusal{Outside: true, Message: fmt.Sprintf("%s failed: %s", what, msg), forReader: fmt.Sprintf("%s failed: %s", what, forReader)}
}

// untrusted adds to why what a system must trust when it did not accept the token of Marmot's own identity it was sent. Most often its pipeline was renamed, which nothing in the system's own answer says. For any other sign-in it did not accept, why says that it was that.
func (s *Service) untrusted(ctx context.Context, p *Proposal, receipt *pluginserve.ToolReceipt, err, why error) error {
	var r *Refusal
	if receipt == nil || !errors.As(why, &r) || !r.Outside {
		return why
	}
	if !dataquery.SignInRefused(err) {
		return why
	}
	var subject, pluginID string
	if s.deps.SignsInAs != nil {
		var serr error
		if subject, pluginID, serr = s.deps.SignsInAs(ctx, p.PipelineID); serr != nil {
			log.Warn().Err(serr).Str("pipeline", p.Source).Msg("Reading who a pipeline signs in as failed")
			return why
		}
	}
	if subject == "" {
		out := *r
		out.SignIn = pipelinetools.SignIn(p.Source, p.PipelineID, p.binding == nil, why)
		return &out
	}
	renamed := ""
	if subject == workloadidentity.Subject(workloadidentity.KindPipeline, p.Source) {
		renamed = " and which changes when the pipeline is renamed"
	}
	out := *r
	trust := fmt.Sprintf(". Marmot signed in as %q, which the system must trust%s: see the README of the %s plugin.", subject, renamed, pluginID)
	out.Message, out.forReader = strings.TrimRight(r.Message, ". ")+trust, strings.TrimRight(r.forReader, ". ")+trust
	return &out
}

func notConnected(err error) bool {
	return errors.Is(err, pluginserve.ErrNotConnected) || (status.Code(err) == codes.Unavailable && status.Convert(err).Message() == pluginserve.ErrNotConnected.Error())
}

// runWithoutApproval sends a change that needs no approval down the same path as an approved one, so it is recorded and can be undone like any other. The runner's own policy decides whether it may run that way.
func (s *Service) runWithoutApproval(ctx context.Context, id, actor string) error {
	now := s.now().UTC()
	run := false
	err := s.locked(ctx, id, func(tx pgx.Tx, p *Proposal) error {
		if p.Status != StatusPending || p.approvalsFloor != 0 || !mayRunUnapproved(p.Risk, p.Reversibility) || !p.ExpiresAt.After(now) {
			return nil
		}
		if err := s.start(ctx, tx, p, byMarmot, now); err != nil {
			return err
		}
		run = true
		return Append(ctx, tx, now, p.entry(EventRanWithoutApproval, actor, map[string]any{"risk": p.Risk, "reversibility": p.Reversibility}))
	})
	if err != nil {
		return err
	}
	if run {
		s.execute(ctx, id)
	}
	return nil
}

// start moves a locked proposal to executing. It is the one place that does, only ever from an open status, which is what makes an approval spent once however many servers race for it.
func (s *Service) start(ctx context.Context, tx pgx.Tx, p *Proposal, by string, now time.Time) error {
	tag, err := tx.Exec(ctx, `
		UPDATE task_action_proposals SET status = 'executing', executed_at = $2, decided_by = $3, decided_at = $2, updated_at = $2,
			approval_expires_at = $4, approval_digest = $5, approvals_required = $6, approval_rule = $7, approver_record = $8, standing_rule_id = $9
		WHERE id = $1 AND status IN ('pending', 'approving')`, p.ID, now, cleanLine(by, 255), p.ApprovalExpiresAt, p.approvalDigest, p.approvalsFloor, p.ApprovalRule, p.ApproverRecord, nullUUID(p.StandingRuleID))
	if err != nil {
		return fmt.Errorf("starting the change: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrClosed
	}
	return nil
}
