package v1

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/rs/zerolog/log"
)

const (
	dockerPlugin   = "docker"
	dockerPipeline = "Docker on this machine"
	// dockerSchedule is what the console suggests for a new pipeline.
	dockerSchedule = "0 2 * * *"
	// dockerAgain is how long after its first run the pipeline runs once more, as that one may have failed to download the plugin and nobody should wait for the night.
	dockerAgain = 5 * time.Minute
	// dockerOffered is set once a pipeline was made for docker.endpoint or was there already, so that one somebody deletes stays deleted.
	dockerOffered = "docker.offered"
)

// connectDocker makes the pipeline that catalogs the Docker at endpoint and starts its first run, once in the life of a database.
func connectDocker(ctx context.Context, endpoint string, schedules *runs.ScheduleService, store settings.Store) error {
	if endpoint == "" {
		return nil
	}
	var offered bool
	if _, err := store.Get(ctx, dockerOffered, &offered); err != nil || offered {
		return err
	}
	there, err := schedules.CountSchedulesByPlugin(ctx)
	if err != nil {
		return err
	}
	if there[dockerPlugin] == 0 {
		pipeline, err := schedules.CreateSchedule(ctx, dockerPipeline, dockerPlugin, map[string]any{"host": endpoint}, dockerSchedule, true, false, false, nil)
		// Another server that started at the same time has made it.
		if errors.Is(err, runs.ErrScheduleNameExists) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("making the pipeline: %w", err)
		}
		if _, err := schedules.CreateJobRun(ctx, &pipeline.ID, "system"); err != nil {
			return fmt.Errorf("starting its first run: %w", err)
		}
		if err := schedules.UpdateScheduleNextRun(ctx, pipeline.ID, time.Now().Add(dockerAgain)); err != nil {
			return fmt.Errorf("planning its second run: %w", err)
		}
		log.Info().Str("pipeline", dockerPipeline).Str("endpoint", endpoint).Msg("Cataloging Docker")
	}
	return store.Set(ctx, dockerOffered, true, "")
}
