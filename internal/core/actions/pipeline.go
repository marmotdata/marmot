package actions

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/pluginserve"
)

// A change belongs to a pipeline's id, never its name: a name can pass to another pipeline, and its owner then has no part in what was asked of the first. A pipeline served by a runner outside Marmot has an id here too, made when it was first claimed, and only its settings are its own.

// Bindings says what the tools of a pipeline Marmot runs itself would act on now: its id and a keyed hash of its settings, the same on every server. internal/localrunner answers it.
type Bindings interface {
	Binding(ctx context.Context, pipelineID string) (*pluginserve.Binding, error)
}

// ErrPipelineDeleted means the pipeline a change was asked of is gone, so it can never run.
var ErrPipelineDeleted = errors.New("its pipeline was deleted")

// CodePipelineDeleted is the error code of a change closed because its pipeline was deleted.
const CodePipelineDeleted = "pipeline_deleted"

// pipelineID is the id of the pipeline that has a name now.
func (s *Service) pipelineID(ctx context.Context, name string) (string, error) {
	var id string
	err := s.db.QueryRow(ctx, `SELECT id::text FROM ingestion_schedules WHERE name = $1`, name).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", refused("There is no pipeline %q.", name)
	}
	if err != nil {
		return "", fmt.Errorf("reading the pipeline: %w", err)
	}
	return id, nil
}

// pipelineNow is what the pipeline with an id is called and points at now. The binding is nil only for one served from outside Marmot.
func (s *Service) pipelineNow(ctx context.Context, id string) (string, *pluginserve.Binding, error) {
	var (
		name   string
		served bool
	)
	err := s.db.QueryRow(ctx, `SELECT name, served_by_id IS NOT NULL FROM ingestion_schedules WHERE id::text = $1`, id).Scan(&name, &served)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, ErrPipelineDeleted
	}
	if err != nil {
		return "", nil, fmt.Errorf("reading the pipeline: %w", err)
	}
	if served {
		return name, nil, nil
	}
	if s.deps.Bindings == nil {
		return "", nil, ErrUnavailable
	}
	b, err := s.deps.Bindings.Binding(ctx, id)
	if err != nil {
		return "", nil, fmt.Errorf("reading the settings of pipeline %q: %w", name, err)
	}
	if b == nil || b.PipelineID != id {
		return "", nil, fmt.Errorf("the settings of pipeline %q could not be told apart", name)
	}
	return name, b, nil
}

// bind ties a new change to the pipeline its caller named, as it is now.
func (s *Service) bind(ctx context.Context, p *Proposal) error {
	id, err := s.pipelineID(ctx, p.Source)
	if err != nil {
		return err
	}
	name, b, err := s.pipelineNow(ctx, id)
	if err != nil {
		return err
	}
	if name != p.Source {
		return refused("Pipeline %q was just renamed. Try again.", p.Source)
	}
	p.PipelineID, p.binding = id, b
	return nil
}

// errUndoMoved is what an undo is refused with, whether it is asked for, planned again, approved or about to be sent.
var errUndoMoved = fmt.Errorf("%w: the pipeline's settings changed after it ran, so an undo could reach something else. Ask for the opposite change instead", ErrNotUndoable)

// follow moves a change to what its pipeline is called and points at now, for planning it again. An undo stays with the settings the change it undoes ran on: its parameters came from there, and mean nothing anywhere else.
func (s *Service) follow(ctx context.Context, p *Proposal) error {
	name, b, err := s.pipelineNow(ctx, p.PipelineID)
	if err != nil {
		if p.UndoOf != "" && errors.Is(err, ErrPipelineDeleted) {
			return fmt.Errorf("%w: %w", ErrNotUndoable, err)
		}
		return err
	}
	if p.UndoOf != "" && !b.Equal(p.binding) {
		return errUndoMoved
	}
	p.Source, p.binding = name, b
	return nil
}

// unchanged refuses a change whose pipeline is not what it was planned against, and says at once when an undo can never be planned again. The runner checks the same for itself.
func (s *Service) unchanged(ctx context.Context, p *Proposal) error {
	name, b, err := s.pipelineNow(ctx, p.PipelineID)
	if err != nil {
		return err
	}
	if p.UndoOf != "" && !b.Equal(p.binding) {
		return errUndoMoved
	}
	if name != p.Source || !b.Equal(p.binding) {
		return fmt.Errorf("%w: this pipeline has changed since the change was planned", ErrPlanAgain)
	}
	return nil
}

// pipelineNames are the names now of the pipelines open changes belong to, by id. One that was deleted is missing.
func pipelineNames(ctx context.Context, q Queryer, ps []*Proposal) (map[string]string, error) {
	ids := []string{}
	for _, p := range ps {
		if isOpen(p.Status) {
			ids = append(ids, p.PipelineID)
		}
	}
	out := map[string]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `SELECT id::text, name FROM ingestion_schedules WHERE id::text = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("reading the changes' pipelines: %w", err)
	}
	var id, name string
	if _, err := pgx.ForEachRow(rows, []any{&id, &name}, func() error { out[id] = name; return nil }); err != nil {
		return nil, fmt.Errorf("reading the changes' pipelines: %w", err)
	}
	return out, nil
}
