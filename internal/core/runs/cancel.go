package runs

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/plugin"
)

// OwnerOf is what the runs a principal starts are owned by, before the zone.
func OwnerOf(p auth.Principal) string {
	return string(p.Type()) + ":" + p.ID()
}

// Owns reports whether the principal started the run, in any zone.
func Owns(p auth.Principal, run *plugin.Run) bool {
	owner := OwnerOf(p)
	return run.Owner == owner || strings.HasPrefix(run.Owner, owner+"/")
}

// MayCancel reports whether somebody who manages ingestion may cancel the run: one they started, one the server does for a pipeline, or as an administrator any.
func MayCancel(p auth.Principal, run *plugin.Run) bool {
	return p.IsAdmin() || Owns(p, run) || strings.HasPrefix(run.Owner, "schedule:")
}

// CancelRefusal is what somebody hears who may not cancel the run. Who started it is for those to know who may see runs.
func CancelRefusal(p auth.Principal, run *plugin.Run) string {
	if run.CreatedBy == "" || !p.HasPermission("ingestion", "view") {
		return "Only whoever started this run or an administrator can cancel it"
	}
	return run.CreatedBy + " started this run, so only they or an administrator can cancel it"
}

// CancelRun cancels a run with its job run, if it has one. ErrInvalidStatus says that it has already ended.
func CancelRun(ctx context.Context, svc Service, jobs *ScheduleService, run *plugin.Run) error {
	if run.Status != plugin.StatusRunning {
		return fmt.Errorf("%w: this run has already ended", ErrInvalidStatus)
	}
	if jobs == nil {
		return svc.CompleteRun(ctx, run.RunID, plugin.StatusCancelled, nil, "")
	}
	job, err := jobs.GetJobRunByPluginRunID(ctx, run.ID)
	if errors.Is(err, ErrJobRunNotFound) {
		return svc.CompleteRun(ctx, run.RunID, plugin.StatusCancelled, nil, "")
	}
	if err != nil {
		return fmt.Errorf("finding the job run: %w", err)
	}
	err = CancelJobRun(ctx, svc, jobs, job)
	if errors.Is(err, ErrJobRunNotFound) && job.Status != JobStatusCancelled {
		return svc.CompleteRun(ctx, run.RunID, plugin.StatusCancelled, nil, "")
	}
	if errors.Is(err, ErrJobRunNotFound) {
		return nil
	}
	return err
}

// CancelJobRun cancels a job run and the run behind it. The server ends its own runs, as one that is writing to the catalog has to finish that first, and one from outside ends here. ErrJobRunNotFound says that there is nothing left to cancel.
func CancelJobRun(ctx context.Context, svc Service, jobs *ScheduleService, job *JobRun) error {
	cancelled := jobs.CancelJobRun(ctx, job.ID)
	if cancelled != nil && !errors.Is(cancelled, ErrJobRunNotFound) || job.ScheduleID != nil || job.PluginRunID == nil {
		return cancelled
	}
	run, err := svc.GetRun(ctx, *job.PluginRunID)
	if errors.Is(err, ErrNotFound) {
		return cancelled
	}
	if err != nil {
		return fmt.Errorf("finding the run of a job: %w", err)
	}
	if run.Status != plugin.StatusRunning {
		return cancelled
	}
	// It may end by itself at the same moment.
	if err := svc.CompleteRun(ctx, run.RunID, plugin.StatusCancelled, nil, ""); err != nil && !errors.Is(err, ErrInvalidStatus) {
		return fmt.Errorf("ending the run of a cancelled job: %w", err)
	}
	return nil
}
