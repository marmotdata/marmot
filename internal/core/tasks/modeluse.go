package tasks

import (
	"context"
	"fmt"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/modelconn"
)

// CountByModel is how many agents name each model connection, for whichever of their work. An agent that names none follows the default and is counted under none.
func (s *Service) CountByModel(ctx context.Context) (map[string]int, error) {
	rows, err := s.store.db.Query(ctx, `
		SELECT m.id, COUNT(DISTINCT t.id) FROM tasks t
		CROSS JOIN LATERAL unnest(ARRAY[t.model_connection_id, t.planning_model_connection_id, t.fallback_model_connection_id]) AS m(id)
		WHERE m.id <> '' GROUP BY m.id`)
	if err != nil {
		return nil, fmt.Errorf("counting the agents of each model: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var (
			id string
			n  int
		)
		if err := rows.Scan(&id, &n); err != nil {
			return nil, fmt.Errorf("reading the agents of a model: %w", err)
		}
		out[id] = n
	}
	return out, rows.Err()
}

// ReadableNames are the names of those of the agents with ids whose results viewer may read. The others, and those deleted since, are left out.
func (s *Service) ReadableNames(ctx context.Context, viewer auth.Principal, ids []string) (map[string]string, error) {
	out := map[string]string{}
	if viewer == nil {
		return out, nil
	}
	all, err := s.store.tasksByID(ctx, ids)
	if err != nil {
		return nil, err
	}
	for id, t := range all {
		if s.access.MayRead(ctx, viewer, t) {
			out[id] = t.Name
		}
	}
	return out, nil
}

// dataStops says which data would stop every agent here, whatever model it runs on, because no connected model may receive it.
type dataStops interface {
	Stops(ctx context.Context) (modelconn.Stop, error)
}

var _ dataStops = (*modelconn.Service)(nil)

func (s *Service) stops(ctx context.Context) modelconn.Stop {
	m, ok := s.models.(dataStops)
	if !ok {
		return modelconn.StopsNothing
	}
	stop, err := m.Stops(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("Telling whether any model may receive sensitive data failed")
		return modelconn.StopsNothing
	}
	return stop
}
