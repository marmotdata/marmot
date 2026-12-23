package tasks

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/actions"
)

// ownerAnnouncer tells the owner of a task what became of the changes it asked for, besides whoever next tells. Owning a task gives nobody a say in them, so the owner may well not be told otherwise.
type ownerAnnouncer struct {
	next     actions.Announcer
	store    *store
	reporter Reporter
}

// NewAnnouncer returns next with the owners of tasks told too, once each. next is what tells the people a change waits on, and who it was made as; it may be nil.
func NewAnnouncer(next actions.Announcer, db *pgxpool.Pool, reporter Reporter) actions.Announcer {
	return &ownerAnnouncer{next: next, store: &store{db: db}, reporter: reporter}
}

// Waiting implements actions.Announcer.
func (a *ownerAnnouncer) Waiting(ctx context.Context, p *actions.Proposal, userIDs []string) {
	if a.next != nil {
		a.next.Waiting(ctx, p, userIDs)
	}
	t := a.taskOf(ctx, p)
	if t == nil || slices.Contains(userIDs, personOwning(t)) {
		return
	}
	what := t.Name + " asked to make a change"
	if p.UndoOf != "" {
		what = undoWords(t, p)
	}
	a.tell(ctx, t, p, "A change waits for approval", fmt.Sprintf("%s: %s. The people who may approve it have been told.", what, changeWords(p)))
}

// Ended implements actions.Announcer.
func (a *ownerAnnouncer) Ended(ctx context.Context, p *actions.Proposal) {
	if a.next != nil {
		a.next.Ended(ctx, p)
	}
	t := a.taskOf(ctx, p)
	// next tells the person who asked for it
	if by := p.AskedBy(); t == nil || (by.Type == RunAsUser && by.ID == personOwning(t)) {
		return
	}
	what := t.Name + " asked for"
	if p.UndoOf != "" {
		what = undoWords(t, p) + ":"
	}
	a.tell(ctx, t, p, "A change did not run as planned", fmt.Sprintf("%s %s. %s", what, changeWords(p), p.Error))
}

// undoWords says whose request an undo is: a person's, though it is kept with the agent whose change it undoes.
func undoWords(t *Task, p *actions.Proposal) string {
	return cmp.Or(p.UndoAskedBy, "Someone") + " asked to undo a change agent " + strconv.Quote(t.Name) + " made"
}

// taskOf is the task that asked for p, nil when none did or it is gone.
func (a *ownerAnnouncer) taskOf(ctx context.Context, p *actions.Proposal) *Task {
	if p.TaskID == "" || a.reporter == nil {
		return nil
	}
	t, err := a.store.getTask(ctx, p.TaskID)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			log.Warn().Err(err).Str("proposal_id", p.ID).Msg("Reading the task to tell its owner about a change failed")
		}
		return nil
	}
	return t
}

func (a *ownerAnnouncer) tell(ctx context.Context, t *Task, p *actions.Proposal, title, message string) {
	a.reporter.NeedsYou(context.WithoutCancel(ctx), t, title, truncate(message, 1000), map[string]any{
		"task_id": t.ID, "task_name": t.Name, "run_id": p.RunID, "proposal_id": p.ID, "status": p.Status, "link": actions.Path(p.ID),
	})
}

// personOwning is the id of the person who owns t, empty when a service account does.
func personOwning(t *Task) string { return ownerToTell(t).ID }

// changeWords names a change inside a sentence, from its tool and plan and never from what a model said.
func changeWords(p *actions.Proposal) string {
	what := strings.ReplaceAll(p.Action, "_", " ")
	if p.ToolTitle != "" {
		what = strconv.Quote(p.ToolTitle)
	}
	if p.Target != "" {
		what += " (" + p.Target + ")"
	}
	return what + " on " + p.Source
}
