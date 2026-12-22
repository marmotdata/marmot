package tasks

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/plugin"
)

// taskWithBindings reads a task as saved now, with its action bindings.
func (s *Service) taskWithBindings(ctx context.Context, id string) (*Task, error) {
	t, err := s.store.getTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := s.withBindings(ctx, []*Task{t}); err != nil {
		return nil, err
	}
	return t, nil
}

// withBindings fills in each task's bindings and reach.
func (s *Service) withBindings(ctx context.Context, list []*Task) error {
	ids := make([]string, 0, len(list))
	for _, t := range list {
		ids = append(ids, t.ID)
	}
	bs, err := s.store.bindings(ctx, ids)
	if err != nil {
		return err
	}
	for _, t := range list {
		if b := bs[t.ID]; b != nil {
			t.Actions = b
		}
		t.Reach = reachOf(t.Actions)
	}
	return nil
}

// notifyApprovers tells everyone who may approve p that it waits: the people it names and the members of the teams it names, resolved afresh, who hold tool:approve, apart from anyone the two-person rule keeps from approving it.
func (s *Service) notifyApprovers(ctx context.Context, t *Task, p *Proposal) {
	if t == nil || p == nil {
		return
	}
	recipients := s.approversOf(ctx, p)
	if s.notifier == nil || len(recipients) == 0 {
		return
	}
	// The notice names the target, which every approver may read; the parameters and evidence stay on the proposal's page.
	err := s.notifier.Create(context.WithoutCancel(ctx), notification.CreateNotificationInput{
		Recipients: recipients,
		Type:       notification.TypeSystem,
		Title:      "Approval needed",
		Message:    truncate(ApprovalSentence(t.Name, p, false), 1000),
		Data: map[string]any{
			"kind": "task_proposal", "task_id": t.ID, "proposal_id": p.ID, "link": ProposalPath(p),
			"task_name": t.Name, "tool_title": p.ToolTitle, "target": proposalTarget(p),
			"provider_name": p.Where(),
		},
	})
	if err != nil {
		log.Warn().Err(err).Str("proposal_id", p.ID).Msg("Notifying approvers failed")
	}
}

// approversOf lists the users who may approve p now: named on it, directly or through a team, holding tool:approve, and not kept from it by the two-person rule.
func (s *Service) approversOf(ctx context.Context, p *Proposal) []notification.Recipient {
	members, err := approverMembers(ctx, s.store.db, p.Approvers)
	if err != nil {
		log.Warn().Err(err).Msg("Listing approvers failed")
		return nil
	}
	var recipients []notification.Recipient
	for _, id := range members {
		if !s.holdsApprove(ctx, id) || mayApprove(p, &Approver{UserID: id}) != nil {
			continue
		}
		recipients = append(recipients, notification.Recipient{Type: notification.RecipientTypeUser, ID: id})
	}
	return recipients
}

// ProposalPath is the proposal's page in Marmot, where it is approved.
func ProposalPath(p *Proposal) string {
	return "/actions/" + p.ID
}

// TaskPath is the task's page in Marmot, which people know as an agent.
func TaskPath(taskID string) string {
	return "/agents/" + taskID
}

// RunPath is the page in Marmot of one run of a task.
func RunPath(taskID, runID string) string {
	return TaskPath(taskID) + "/runs/" + runID
}

// providerName is the plugin's name as people know it, or empty when the plugin is not registered here.
func providerName(id string) string {
	if id == "" {
		return ""
	}
	if e, err := plugin.GetRegistry().Get(id); err == nil {
		return e.Meta.Name
	}
	return ""
}

// ActionPhrase is the action as it reads inside a sentence: the tool's title with a lower-case first letter ("post a report"), never its id.
func (p *Proposal) ActionPhrase() string {
	if p.ToolTitle == "" {
		return "make a change"
	}
	r, size := utf8.DecodeRuneInString(p.ToolTitle)
	return string(unicode.ToLower(r)) + p.ToolTitle[size:]
}

// Where names the system the action changes: the plugin's name, or the source's own name when the plugin is unknown.
func (p *Proposal) Where() string {
	return cmp.Or(p.ProviderName, p.Source)
}

func proposalTarget(p *Proposal) string {
	if p.Plan != nil && p.Plan.Target != "" {
		return p.Plan.Target
	}
	return p.Target
}

// ApprovalSentence says in plain words what a waiting proposal would do, such as "Morning report wants to post a report to #homelab on Discord. Approve or decline."
func ApprovalSentence(taskName string, p *Proposal, inChat bool) string {
	var b strings.Builder
	target := proposalTarget(p)
	switch {
	case strings.HasPrefix(target, "#"):
		fmt.Fprintf(&b, "%s wants to %s to %s on %s.", taskName, p.ActionPhrase(), target, p.Where())
	case target != "":
		fmt.Fprintf(&b, "%s wants to %s (%s) on %s.", taskName, p.ActionPhrase(), target, p.Where())
	default:
		fmt.Fprintf(&b, "%s wants to %s on %s.", taskName, p.ActionPhrase(), p.Where())
	}
	if p.ApprovalReason != "" {
		r, size := utf8.DecodeRuneInString(p.ApprovalReason)
		fmt.Fprintf(&b, " It needs approval as it %s%s.", string(unicode.ToLower(r)), strings.TrimSuffix(p.ApprovalReason[size:], "."))
	}
	if inChat {
		b.WriteString(" Approve or decline.")
	} else {
		b.WriteString(" Approve or decline it in Marmot.")
	}
	return b.String()
}
