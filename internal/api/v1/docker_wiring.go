package v1

import (
	"context"
	"errors"
	"fmt"
	"strings"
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
	// dockerKey holds a dockerMade once docker.endpoint was seen, so that a pipeline somebody deletes stays deleted.
	dockerKey = "docker.pipeline"
)

// dockerMade is the pipeline that was made for docker.endpoint, or no id when somebody had one already.
type dockerMade struct {
	ID       string `json:"id"`
	Endpoint string `json:"endpoint"`
	// Off says that Marmot switched it off, because docker.endpoint was taken away.
	Off bool `json:"off"`
}

// connectDocker makes the pipeline that catalogs the Docker at endpoint, once in the life of a database. It switches that pipeline off when the endpoint is taken away, so that it does not fail every night, and on again when it is back.
func connectDocker(ctx context.Context, endpoint string, schedules *runs.ScheduleService, store settings.Store) error {
	// A user, a password or a token in it would be stored as plain text. A socket's path has none.
	if !strings.HasPrefix(endpoint, "unix://") && strings.ContainsAny(endpoint, "@?#") {
		return errors.New("docker.endpoint has to be an address alone, without a user, a password or anything after the port")
	}
	var made dockerMade
	known, err := store.Get(ctx, dockerKey, &made)
	if err != nil {
		return err
	}
	if known {
		return switchDocker(ctx, endpoint, made, schedules, store)
	}
	if endpoint == "" {
		return nil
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
		made = dockerMade{ID: pipeline.ID, Endpoint: endpoint}
		// Before its first run, so that it is known as ours should that fail to start.
		if err := store.Set(ctx, dockerKey, made, ""); err != nil {
			return err
		}
		log.Info().Str("pipeline", dockerPipeline).Msg("Cataloging Docker")
		return runDocker(ctx, pipeline.ID, schedules)
	}
	return store.Set(ctx, dockerKey, made, "")
}

func switchDocker(ctx context.Context, endpoint string, made dockerMade, schedules *runs.ScheduleService, store settings.Store) error {
	shared := endpoint != ""
	if made.ID == "" || shared != made.Off {
		return nil
	}
	p, err := schedules.GetSchedule(ctx, made.ID)
	if errors.Is(err, runs.ErrScheduleNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	// Whoever switched it off themselves or pointed it at another Docker has decided.
	if (!shared && !p.Enabled) || p.Config["host"] != made.Endpoint {
		return nil
	}
	if shared {
		p.Config["host"], made.Endpoint = endpoint, endpoint
	}
	if _, err := schedules.UpdateSchedule(ctx, p.ID, p.Name, p.PluginID, p.Config, p.CronExpression, shared, p.Queryable, p.IngestOnQuery); err != nil {
		return fmt.Errorf("switching the pipeline: %w", err)
	}
	made.Off = !shared
	if err := store.Set(ctx, dockerKey, made, ""); err != nil {
		return err
	}
	if !shared {
		log.Info().Str("pipeline", p.Name).Msg("Docker is no longer shared with Marmot, so its pipeline is switched off. What it cataloged stays")
		return nil
	}
	log.Info().Str("pipeline", p.Name).Msg("Docker is shared with Marmot again, so its pipeline is switched on")
	return runDocker(ctx, p.ID, schedules)
}

func runDocker(ctx context.Context, id string, schedules *runs.ScheduleService) error {
	// One that is going does as well.
	if _, err := schedules.CreateJobRun(ctx, &id, "system"); err != nil && !errors.Is(err, runs.ErrJobRunGoing) {
		return fmt.Errorf("starting its first run: %w", err)
	}
	if err := schedules.UpdateScheduleNextRun(ctx, id, time.Now().Add(dockerAgain)); err != nil {
		return fmt.Errorf("planning its second run: %w", err)
	}
	return nil
}
