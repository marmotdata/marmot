package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// Drafts waiting for their person. A draft is kept so it can be opened on another page than it was asked for on. It runs nothing, only the person who asked for it can read it, and it lapses.

// draftTTL is how long a draft waits to be saved.
const draftTTL = 24 * time.Hour

// actions are every binding of the draft with its reason, reads first.
func (d *Draft) actions() []DraftAction { return append(slices.Clone(d.Reads), d.Writes...) }

// Input is the draft as a definition to create, once the person accepts it as it stands. Create checks it like any other.
func (d *Draft) Input() Input {
	in := Input{Name: d.Name, Prompt: d.Prompt, Trigger: d.Trigger, ModelConnectionID: d.ModelConnectionID, ReportsTo: d.ReportsTo, DraftID: d.ID}
	for _, a := range d.actions() {
		in.Actions = append(in.Actions, a.Binding)
	}
	return in
}

// completeDraft fills in what depends on the instance now: what is switched off, and whether the model the task would run on can hold it.
func (s *Service) completeDraft(ctx context.Context, d *Draft) error {
	t := &Task{Name: d.Name, Prompt: d.Prompt, Trigger: d.Trigger, Actions: d.Input().Actions}
	if err := s.withSwitches(ctx, []*Task{t}); err != nil {
		return err
	}
	d.NeedsSwitchingOn = append([]SwitchOn{}, t.NeedsSwitchingOn...)
	d.ModelWarning, d.RunsOn = "", nil
	model, err := s.resolveModel(ctx, d.ModelConnectionID)
	if err != nil {
		// Having no model to run on is not about this draft: Capabilities says so
		return nil //nolint:nilerr // see above
	}
	d.RunsOn = &DraftModel{ID: model.Connection.ID, Name: model.Connection.Name, Default: d.ModelConnectionID == ""}
	cfg := agent.Config{TaskName: t.Name, Goal: t.Prompt, Now: s.now(), Actions: s.actionTools(ctx, t, "")}
	if err := modelconn.CheckContext(model.Connection, agent.Needs(cfg)); err != nil {
		d.ModelWarning = capitalize(err.Error()) + "."
	}
	return nil
}

// GetDraft returns a draft the actor asked for and has not taken.
func (s *Service) GetDraft(ctx context.Context, actor Actor, id string) (*Draft, error) {
	return s.readDraft(ctx, actor, id, `SELECT input FROM task_drafts WHERE id = $1 AND user_id = $2 AND expires_at > $3`)
}

// TakeDraft returns a draft the actor asked for and removes it, so it is used once however many times it is accepted.
func (s *Service) TakeDraft(ctx context.Context, actor Actor, id string) (*Draft, error) {
	return s.readDraft(ctx, actor, id, `DELETE FROM task_drafts WHERE id = $1 AND user_id = $2 AND expires_at > $3 RETURNING input`)
}

// forgetDraft removes the draft a task was just made from, if it is still there, so it is not offered again. The task is saved by then, so a failure is logged: the draft lapses anyway.
func (s *Service) forgetDraft(ctx context.Context, actor Actor, id string) {
	if id == "" || actor.userID() == "" {
		return
	}
	if _, err := s.store.db.Exec(ctx, `DELETE FROM task_drafts WHERE id::text = $1 AND user_id = $2`, id, actor.userID()); err != nil {
		log.Warn().Err(err).Msg("Forgetting a draft that was saved")
	}
}

// SavedFromDraft returns the task that was saved from a draft, with its name and whether it is on and nothing else, or ErrNotFound when none was or it is gone. It says nothing about who may see that task, which is the caller's to check.
func (s *Service) SavedFromDraft(ctx context.Context, draftID string) (*Task, error) {
	if draftUUID(draftID) == nil {
		return nil, ErrNotFound
	}
	var t Task
	// Only the person who had the draft made can have saved it, and it goes when they do, so there is at most one but for two saves at the same moment
	err := s.store.db.QueryRow(ctx, `SELECT id, name, enabled FROM tasks WHERE draft_id = $1`, draftID).Scan(&t.ID, &t.Name, &t.Enabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("finding the task a draft became: %w", err)
	}
	return &t, nil
}

// draftUUID is an id as a query takes it, or nil for what is not one: a client may send anything as draft_id, and it changes nothing about the task.
func draftUUID(id string) *string {
	if uuid.Validate(id) != nil {
		return nil
	}
	return &id
}

func (s *Service) readDraft(ctx context.Context, actor Actor, id, query string) (*Draft, error) {
	userID := actor.userID()
	if userID == "" {
		return nil, ErrDraftNotFound
	}
	var raw []byte
	err := s.store.db.QueryRow(ctx, query, id, userID, s.now()).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) || invalidUUID(err) {
		return nil, ErrDraftNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading a draft: %w", err)
	}
	var d Draft
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("decoding a draft: %w", err)
	}
	return &d, s.completeDraft(ctx, &d)
}

func (s *store) saveDraft(ctx context.Context, userID string, d *Draft, now time.Time) error {
	raw, err := json.Marshal(d)
	if err != nil {
		return fmt.Errorf("encoding a draft: %w", err)
	}
	if _, err := s.db.Exec(ctx, `INSERT INTO task_drafts (id, user_id, input, created_at, expires_at) VALUES ($1, $2, $3, $4, $5)`,
		d.ID, userID, raw, now, now.Add(draftTTL)); err != nil {
		return fmt.Errorf("saving a draft: %w", err)
	}
	return nil
}

// pruneDrafts removes the drafts that lapsed.
func (s *store) pruneDrafts(ctx context.Context, now time.Time) error {
	if _, err := s.db.Exec(ctx, `DELETE FROM task_drafts WHERE expires_at <= $1`, now); err != nil {
		return fmt.Errorf("pruning drafts: %w", err)
	}
	return nil
}
