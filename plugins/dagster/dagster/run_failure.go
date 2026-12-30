package dagster

import (
	"context"

	"github.com/rs/zerolog/log"
)

// maxErrorRuns is how many of a job's newest failed runs are asked for their error, as each needs a request of its own.
const maxErrorRuns = 3

// readRunErrors reads the error of a job's newest failed runs, which Dagster keeps in their event logs and not in the list of runs.
func (s *Source) readRunErrors(ctx context.Context, jobName string, runs []Run) {
	asked := 0
	for i := range runs {
		if runs[i].Status != "FAILURE" {
			continue
		}
		if asked++; asked > maxErrorRuns {
			return
		}
		message, err := s.client.runFailure(ctx, runs[i].RunID)
		if err != nil {
			log.Debug().Err(err).Str("job", jobName).Str("run_id", runs[i].RunID).Msg("Failed to read why a run failed")
			continue
		}
		runs[i].Error = message
	}
}

// runFailure is the error of the first step that failed in a run, or the run's own when no step did.
func (c *Client) runFailure(ctx context.Context, runID string) (string, error) {
	cursor, more := "", true
	for page := 0; more && page < maxLogPages; page++ {
		events, next, hasMore, err := c.runLogPage(ctx, runID, cursor, logPageSize)
		if err != nil {
			return "", err
		}
		for _, ev := range events {
			if ev.Typename == "ExecutionStepFailureEvent" || ev.Typename == "RunFailureEvent" {
				return ev.failure(), nil
			}
		}
		if len(events) == 0 {
			break
		}
		cursor, more = next, hasMore
	}
	return "", nil
}

// failure is the exception the op raised, which Dagster wraps in one of its own.
func (e runEvent) failure() string {
	switch {
	case e.Error == nil:
		return e.Message
	case e.Error.Cause != nil && e.Error.Cause.Message != "":
		return e.Error.Cause.Message
	case e.Error.Message != "":
		return e.Error.Message
	}
	return e.Message
}
