package tasks

import (
	"context"
	"errors"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// reportTimeout bounds finding out who to tell and handing the notifications over.
const reportTimeout = 10 * time.Second

// maxTitleName is how much of a task's name a notification's title has room for.
const maxTitleName = 200

// NotificationReporter is Reporter over the in-app notifications, which also reach the webhooks of a team that is told. What it says of a result goes only to people who may read it; everyone else hears that there is one.
type NotificationReporter struct {
	access   Access
	notifier Notifier
}

var _ Reporter = (*NotificationReporter)(nil)

// NewNotificationReporter returns a Reporter that sends through notifier and asks access who may read what.
func NewNotificationReporter(access Access, notifier Notifier) *NotificationReporter {
	return &NotificationReporter{access: access, notifier: notifier}
}

// RunFinished implements Reporter. It tells who the task reports to, or its owner, and its owner as well when a run fails. A chat channel is not told here: whatever keeps the chat bots posts to it. A cancelled run is not news to whoever cancelled it.
func (n *NotificationReporter) RunFinished(ctx context.Context, t *Task, r *Run) {
	if r.Status != StatusSucceeded && r.Status != StatusFailed {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), reportTimeout)
	defer cancel()

	owner := ownerToTell(t)
	told := []ReportsTo{owner}
	if t.ReportsTo != nil {
		told = []ReportsTo{*t.ReportsTo}
		if r.Status == StatusFailed && (t.ReportsTo.Type != owner.Type || t.ReportsTo.ID != owner.ID) {
			told = append(told, owner)
		}
	}
	title := runTitle(t, r)
	data := map[string]any{
		"task_id": t.ID, "task_name": t.Name, "run_id": r.ID, "status": r.Status, "outcome": r.Outcome, "link": RunPath(t.ID, r.ID),
	}
	for _, to := range told {
		p, ok := n.reaches(ctx, to)
		if !ok {
			continue
		}
		n.send(ctx, to, notification.TypeAgentResult, title, n.runMessage(ctx, p, t, r), data)
	}
}

// ownerToTell is the person who owns t, or nobody: a service account reads no notifications.
func ownerToTell(t *Task) ReportsTo {
	to := ReportsTo{Type: ApproverUser}
	if t.Owner != nil && t.Owner.Type == RunAsUser {
		to.ID = t.Owner.ID
	}
	return to
}

// NeedsYou implements Reporter. A task no person owns tells who it reports to instead.
func (n *NotificationReporter) NeedsYou(ctx context.Context, t *Task, title, message string, data map[string]any) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), reportTimeout)
	defer cancel()
	to := ownerToTell(t)
	if _, ok := n.reaches(ctx, to); !ok {
		if t.ReportsTo == nil {
			return
		}
		to = *t.ReportsTo
		if _, ok := n.reaches(ctx, to); !ok {
			return
		}
	}
	n.send(ctx, to, notification.TypeSystem, title, message, data)
}

// reaches reports whether to can be told anything, with the person as they are now. A team is always told, as a nil principal: its members and webhooks are looked up by the notifications, so nothing is known here of what they may read.
func (n *NotificationReporter) reaches(ctx context.Context, to ReportsTo) (auth.Principal, bool) {
	if to.ID == "" || to.Type == ReportsToChannel {
		return nil, false
	}
	if to.Type == ApproverTeam {
		return nil, true
	}
	id, err := n.access.Resolve(ctx, RunAs{Type: RunAsUser, ID: to.ID})
	if errors.Is(err, ErrRunAsUnavailable) {
		return nil, false
	}
	if err != nil {
		log.Warn().Err(err).Str("user_id", to.ID).Msg("Reading what a person told of a run may see failed; they are told without it")
		return nil, true
	}
	return id.Principal(), true
}

func (n *NotificationReporter) send(ctx context.Context, to ReportsTo, kind, title, message string, data map[string]any) {
	recipient := notification.Recipient{Type: notification.RecipientTypeUser, ID: to.ID}
	if to.Type == ApproverTeam {
		recipient.Type = notification.RecipientTypeTeam
	}
	if err := n.notifier.Create(ctx, notification.CreateNotificationInput{
		Recipients: []notification.Recipient{recipient}, Type: kind, Title: truncate(title, 255), Message: message, Data: data,
	}); err != nil {
		log.Warn().Err(err).Str("recipient_id", to.ID).Msg("Telling someone about a task failed")
	}
}

func runTitle(t *Task, r *Run) string {
	name := truncate(t.Name, maxTitleName)
	switch {
	case r.ErrorCode == CodeLimitExceeded:
		return name + " was stopped by a limit on all agents"
	case r.Status == StatusFailed:
		return name + " failed"
	case r.Outcome == agent.OutcomePartial:
		return name + " finished part of its work"
	case r.Outcome == agent.OutcomeNotCompleted, r.Outcome == agent.OutcomeDeclined:
		return name + " could not do what it was asked"
	}
	return name + " has a new result"
}

// runMessage is what p is told of a run: how the result starts for those who may read it, why it failed for those who may see the task, and otherwise only that there is something to open. p is nil for a team.
func (n *NotificationReporter) runMessage(ctx context.Context, p auth.Principal, t *Task, r *Run) string {
	mayRead := p != nil && n.access.MayRead(ctx, p, asRun(t, r.RunAs))
	if r.Status == StatusFailed {
		if !mayRead && (p == nil || !(p.IsAdmin() || p.HasPermission("tasks", "view"))) {
			return "Open the run in Marmot to see why."
		}
		message := r.Error
		if !mayRead {
			message = r.ErrorForAll()
		}
		if message == "" {
			message = "Open the run to see what it did."
		}
		if !t.Enabled && t.DisabledReason != "" && t.DisabledReason != message {
			message += " The agent is paused: " + t.DisabledReason
		}
		return message
	}
	if mayRead && r.Result != nil {
		if excerpt := excerptMarkup.Replace(agent.PlainText(r.Result, excerptRunes)); excerpt != "" {
			return excerpt
		}
	}
	return "Open the run in Marmot to read it."
}
