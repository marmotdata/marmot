package runs

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestATimeZoneWithNothingAfterItIsNoCronExpression(t *testing.T) {
	for _, expr := range []string{"TZ=UTC", "CRON_TZ=UTC", "TZ=", "TZ=UTC "} {
		if _, err := validateCronExpression(expr); err == nil {
			t.Errorf("%q was taken", expr)
		}
	}
	if _, err := validateCronExpression("TZ=Europe/London 0 9 * * *"); err != nil {
		t.Error(err)
	}
}

// twoDue is a repository in which one of two schedules breaks.
type twoDue struct {
	ScheduleRepository
	made, next []string
}

func (r *twoDue) CreateJobRun(_ context.Context, run *JobRun) error {
	r.made = append(r.made, *run.ScheduleID)
	if *run.ScheduleID == "breaks" {
		panic("run")
	}
	return nil
}

func (r *twoDue) UpdateScheduleNextRun(_ context.Context, id string, _ time.Time) error {
	r.next = append(r.next, id)
	return nil
}

func TestAScheduleThatBreaksHoldsUpNoOtherAndWaitsForItsNextTime(t *testing.T) {
	repo := &twoDue{}
	s := &Scheduler{service: NewScheduleService(repo)}
	for _, id := range []string{"breaks", "fine"} {
		s.runDue(t.Context(), &Schedule{ID: id, CronExpression: "0 9 * * *"})
	}
	s.runDue(t.Context(), &Schedule{ID: "unreadable", CronExpression: "TZ=UTC"})
	if want := []string{"breaks", "fine"}; !slices.Equal(repo.next, want) || !slices.Equal(repo.made, want) {
		t.Errorf("runs were made for %v and next times set for %v, want %v for both", repo.made, repo.next, want)
	}
}
