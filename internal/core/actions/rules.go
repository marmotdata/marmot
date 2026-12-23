package actions

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// Approval rules, as Proposal.ApprovalRule records them.
const (
	// RuleNone is a risk 1 change that can be undone, on a runner whose policy says it needs no approval, asked for anywhere but in chat.
	RuleNone = "none"
	// RuleApprovers is any other change below destructive: as many people as it asks for, one unless something asks for more.
	RuleApprovers = "approvers"
	// RuleTwoPeople is a destructive change where two or more people may approve: two different ones must.
	RuleTwoPeople = "two_people"
	// RuleSoleAdmin is a destructive change where nobody but one admin may approve: they may alone, freshly signed in and typing the target's name.
	RuleSoleAdmin = "sole_admin"
	// RuleEarlier marks a change that ran without approval before only risk 1 could. Nothing new has it.
	RuleEarlier = "earlier"
)

// soleAdminReplaces is the number of approvers a sole admin stands in for. A rule or policy that asks for more is never met by one person.
const soleAdminReplaces = 2

// Rule is what a caller asks of an approval beyond what the tool and the runner's policy need. It can only ask for more. The zero Rule is chat's and MCP's.
type Rule struct {
	// Approvers are the only people and teams who may approve. Empty means the pipeline's owner and the admins.
	Approvers []ApproverRef
	// Approvals is how many different people must approve, when more than the tool needs.
	Approvals int
	// Because, when set, makes a change wait for approval, also where it could run without or was approved in advance, and says why, such as "Read customers.email".
	Because string
	// BecauseRead says that Because is only what the run read before it asked. An approval in advance then still covers the exact change it was made from, since nothing that was read can be in it.
	BecauseRead bool
}

// check checks the shape of a rule and returns its approvers with repeats dropped.
func (r Rule) check() ([]ApproverRef, error) {
	if r.Approvals < 0 || r.Approvals > maxApprovals {
		return nil, fmt.Errorf("a change can need at most %d approvals", maxApprovals)
	}
	return checkApprovers(r.Approvers)
}

// floor is how many approvals a write needs under r.
func (r Rule) floor(sa *servedTool) int {
	n := max(r.Approvals, minApprovals(sa.spec, sa.policy.Approvals))
	if cleanLine(r.Because, 300) != "" {
		n = max(n, 1)
	}
	return n
}

// Reachable checks, when an agent is saved, that enough people could approve what it would ask for: tool on pipeline, acting as by, under rule. It wraps ErrNotAllowed when nobody could. Any other error means it cannot be told, such as when no runner has reported the tool.
//
// It asks nothing of the target, does not mind a tool that is switched off or a runner that is away, and promises nothing: people come and go, and Propose and Approve work it out again.
func (s *Service) Reachable(ctx context.Context, by auth.Principal, pipeline, tool string, rule Rule) error {
	if err := mayUse(by); err != nil {
		return err
	}
	approvers, err := rule.check()
	if err != nil {
		return err
	}
	sa, err := s.lookup(ctx, pipeline, tool)
	if err != nil {
		return err
	}
	if sa.spec.ReadOnly() {
		return nil
	}
	id, err := s.pipelineID(ctx, pipeline)
	if err != nil {
		return err
	}
	all, err := s.deps.People.Members(ctx, s.db, id, approvers)
	if err != nil {
		return err
	}
	for i := range all {
		all[i].counts = len(approvers) == 0 || all[i].Named
	}
	pool := active(all)
	p := &Proposal{
		Origin: Origin(OriginTaskRun, "x"), PipelineID: id, Source: pipeline, Action: tool, Risk: int(sa.spec.Risk), Reversibility: string(sa.spec.Reversibility),
		RunAs: RunAs{Type: string(by.Type()), ID: by.ID()}, Approvers: approvers, approvalsFloor: rule.floor(sa),
	}
	p.ApprovalRule = ruleFor(p.Risk, p.approvalsFloor, pool)
	return reachable(p, pool, sa)
}

// minApprovals is the fewest approvals a write needs: none for a risk 1 change that can be undone when the runner's policy says none, otherwise one, two for a destructive one, and never fewer than the policy asks for.
func minApprovals(spec pluginsdk.ToolSpec, policy int) int {
	if policy <= 0 && mayRunUnapproved(int(spec.Risk), string(spec.Reversibility)) {
		return 0
	}
	n := max(1, policy)
	if spec.Risk >= pluginsdk.RiskDestructive {
		n = max(n, 2)
	}
	return n
}

// mayRunUnapproved reports whether a write is the only kind that may run without approval.
func mayRunUnapproved(risk int, reversibility string) bool {
	return risk == int(pluginsdk.RiskBounded) && reversibility == string(pluginsdk.ReversibilityReversible)
}

// NeedsRecentSignIn reports whether approving or undoing an action needs a recent sign-in: one that can destroy production state or cannot simply be undone.
func NeedsRecentSignIn(risk int, reversibility string) bool {
	return risk >= int(pluginsdk.RiskDestructive) || reversibility != string(pluginsdk.ReversibilityReversible)
}

// ruleFor decides which rule applies when floor approvals are needed and pool may approve. The pool is everyone who could, whoever the rule names, so naming one person never makes them the only one.
func ruleFor(risk, floor int, pool []Member) string {
	switch {
	case floor == 0:
		return RuleNone
	case risk < int(pluginsdk.RiskDestructive):
		return RuleApprovers
	case len(pool) >= 2:
		return RuleTwoPeople
	}
	return RuleSoleAdmin
}

// needed is how many people must approve under rule.
func needed(rule string, floor int) int {
	if rule == RuleSoleAdmin {
		return 1
	}
	return floor
}

// decider says whether m, of p's electorate, may approve p under rule, given what the runner reports. nil means they may.
func decider(p *Proposal, m Member, rule string, policy pluginserve.ToolSummary) error {
	if !m.Active {
		return ErrNotAllowed
	}
	if !m.counts {
		return fmt.Errorf("%w: it waits on the people it names", ErrNotAllowed)
	}
	// Two people means two besides whoever a task acts as, who is not there to ask. Someone asking in chat or over MCP is, and counts as one of the two.
	if rule == RuleTwoPeople && p.OriginKind() == OriginTaskRun && p.RunAs.Type == ApproverUser && p.RunAs.ID == m.ID {
		return fmt.Errorf("%w: a destructive change cannot be approved by the person the task acts as", ErrNotAllowed)
	}
	if len(policy.Approvers) > 0 && !slices.Contains(policy.Approvers, m.ID) && !slices.Contains(policy.Approvers, m.Username) {
		return fmt.Errorf("%w: the runner's own policy names who may", ErrNotAllowed)
	}
	if rule == RuleSoleAdmin && !m.Admin {
		return fmt.Errorf("%w: approving a destructive change alone takes an admin", ErrNotAllowed)
	}
	return nil
}

// soleAdminAccepted reports whether the runner would run a destructive tool on a sole admin's approval: its policy asks for one approver, or says it accepts a sole admin in place of two. Marmot cannot answer for it, and the runner checks for itself.
func soleAdminAccepted(floor int, sa *servedTool) error {
	if floor > soleAdminReplaces {
		return fmt.Errorf("%w: it needs %d approvals and only one person can approve it", ErrNotAllowed, floor)
	}
	if sa.policy.Approvals >= soleAdminReplaces && sa.spec.Risk < pluginsdk.RiskDestructive {
		return fmt.Errorf("%w: the runner's own policy asks for two approvers", ErrNotAllowed)
	}
	if sa.policy.Approvals >= soleAdminReplaces && !sa.soleAdmin {
		return fmt.Errorf("%w: the runner's own policy asks for two approvers and does not accept a sole admin", ErrNotAllowed)
	}
	return nil
}

// reachable checks that enough people could approve p, so nothing is left waiting on approvals nobody can give.
func reachable(p *Proposal, pool []Member, sa *servedTool) error {
	if p.ApprovalRule == RuleNone {
		return nil
	}
	if p.ApprovalRule == RuleSoleAdmin {
		if err := soleAdminAccepted(p.approvalsFloor, sa); err != nil {
			return err
		}
	}
	n := 0
	for _, m := range pool {
		if decider(p, m, p.ApprovalRule, sa.policy) == nil {
			n++
		}
	}
	if need := needed(p.ApprovalRule, p.approvalsFloor); n < need {
		return fmt.Errorf("%w: it needs %d approvals and %d of the people who may approve can give one", ErrNotAllowed, need, n)
	}
	return nil
}

// confirmName is the target's name a sole admin types: the target the plugin's plan names, without the kind that stands before it. It is empty when the plan names none, and then nobody can approve it alone: a parameter is what a model chose, so typing one back would confirm nothing.
func confirmName(p *Proposal) string {
	target := cleanLine(p.Target, 512)
	if first, rest, ok := strings.Cut(target, "/"); ok && rest != "" && suits(p.TargetKind, first) {
		target = rest
	}
	return strings.TrimSpace(target)
}

// changed says whether the tool is no longer the one that was planned.
func changed(p *Proposal, sa *servedTool) error {
	if p.ManifestDigest != sa.digest {
		return fmt.Errorf("%w: the tool changed since it was planned", ErrPlanAgain)
	}
	return nil
}

var errNoPrecondition = errors.New("the plan names no state to hold the change to, so it could never be run safely")
