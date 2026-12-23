package tasks

import (
	"cmp"
	"context"
	"errors"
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
	access   Access
}

// NewAnnouncer returns next with the owners of tasks told too, once each. next is what tells the people a change waits on, and who it was made as; it may be nil. access says whether an owner may open the change, who is told no more of it than its tool and target otherwise.
func NewAnnouncer(next actions.Announcer, db *pgxpool.Pool, reporter Reporter, access Access) actions.Announcer {
	return &ownerAnnouncer{next: next, store: &store{db: db}, reporter: reporter, access: access}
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
	what += ": " + changeWords(p)
	if said, ok := actions.WaitingSentence(p); ok && a.opens(ctx, t) {
		what = said
	}
	a.tell(ctx, t, p, "A change waits for approval", what+".", " The people who may approve it have been told.")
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
	what += " " + changeWords(p)
	if said, ok := actions.AskedSentence(p); ok && a.opens(ctx, t) {
		what = said
	}
	a.tell(ctx, t, p, "A change did not run as planned", what+". "+p.Error, "")
}

// opens reports whether the person who owns t is there and may open the changes it asks for. When they are gone, whoever is told in their place may not be able to.
func (a *ownerAnnouncer) opens(ctx context.Context, t *Task) bool {
	owner := personOwning(t)
	if owner == "" || a.access == nil {
		return false
	}
	id, err := a.access.Resolve(ctx, RunAs{Type: RunAsUser, ID: owner})
	return err == nil && id.Can("tool", "use") && a.access.MayRead(ctx, id.Principal(), t)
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

// tell says message to the owner. waits is what follows it only while the change waits.
func (a *ownerAnnouncer) tell(ctx context.Context, t *Task, p *actions.Proposal, title, message, waits string) {
	data := map[string]any{
		"task_id": t.ID, "task_name": t.Name, "run_id": p.RunID, "proposal_id": p.ID, "status": p.Status, "link": actions.Path(p.ID),
	}
	if waits != "" {
		data[actions.NoticeAbout] = truncate(message, 1000)
	}
	a.reporter.NeedsYou(context.WithoutCancel(ctx), t, title, truncate(message+waits, 1000), data)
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
