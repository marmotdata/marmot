package v1

import (
	"context"
	"testing"
	"time"

	notificationService "github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/core/runs"
	userService "github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// usersByID stands in for the user service with the users it holds; methods the notifier does not call panic through the nil embedded interface.
type usersByID struct {
	userService.Service
	users []*userService.User
}

func (u *usersByID) Get(_ context.Context, id string) (*userService.User, error) {
	for _, usr := range u.users {
		if usr.ID == id {
			return usr, nil
		}
	}
	return nil, userService.ErrUserNotFound
}

func (u *usersByID) GetUserByUsername(_ context.Context, username string) (*userService.User, error) {
	for _, usr := range u.users {
		if usr.Username == username {
			return usr, nil
		}
	}
	return nil, userService.ErrUserNotFound
}

// inbox stands in for the notification store and hands each batch it is asked to write to the test.
type inbox struct {
	notificationService.Repository
	sent chan []string
}

func (i *inbox) CreateBatch(_ context.Context, recipients map[string]notificationService.Recipient, _ notificationService.CreateNotificationInput, _ int) (int, error) {
	ids := make([]string, 0, len(recipients))
	for id := range recipients {
		ids = append(ids, id)
	}
	i.sent <- ids
	return len(ids), nil
}

func TestRunCompletionNotifierTellsWhoStartedTheRun(t *testing.T) {
	admin := &userService.User{ID: "0b6f3a52-5d0c-4c43-9a43-2f1f3f8f6a10", Username: "admin", Name: "Admin User"}

	tests := []struct {
		name string
		run  plugin.Run
		want []string
	}{
		// A CLI or API run records the caller's display name and owns the run by principal id.
		{"cli run", plugin.Run{CreatedBy: "Admin User", Owner: "user:" + admin.ID}, []string{admin.ID}},
		{"cli run in a zone", plugin.Run{CreatedBy: "Admin User", Owner: "user:" + admin.ID + "/laptop"}, []string{admin.ID}},
		// A pipeline someone triggers from the UI records their username and is owned by the schedule.
		{"triggered pipeline", plugin.Run{CreatedBy: "admin", Owner: "schedule:3d0e8f3c-8f2c-4d43-a5b1-9c0f9b8d2e11"}, []string{admin.ID}},
		// A service account has no inbox, so nobody is told.
		{"service account run", plugin.Run{CreatedBy: "ci-bot", Owner: "service_account:5e1c2a4b-1f7d-4c8e-8a2b-6d3f0e9c7b21"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			box := &inbox{sent: make(chan []string, 1)}
			svc := notificationService.NewService(box, nil, notificationService.WithConfig(&notificationService.ServiceConfig{
				MaxWorkers: 1, QueueSize: 1, BatchSize: 100, PruneInterval: time.Hour, DisableAggregation: true,
			}))
			svc.Start(context.Background())
			defer svc.Stop()
			n := &runCompletionNotifier{notificationSvc: svc, userSvc: &usersByID{users: []*userService.User{admin}}, overtaken: func(context.Context, *plugin.Run) (bool, error) { return false, nil }}

			run := tt.run
			run.ID = "run-1"
			run.PipelineName = "orders"
			run.Status = plugin.StatusFailed
			n.OnRunCompleted(context.Background(), &run)

			select {
			case got := <-box.sent:
				assert.Equal(t, tt.want, got)
			case <-time.After(500 * time.Millisecond):
				assert.Nil(t, tt.want, "no notification was sent")
			}
		})
	}
}

// titles stands in for the notification store and keeps the title of each batch it is asked to write.
type titles struct {
	notificationService.Repository
	sent chan string
}

func (i *titles) CreateBatch(_ context.Context, to map[string]notificationService.Recipient, in notificationService.CreateNotificationInput, _ int) (int, error) {
	i.sent <- in.Title
	return len(to), nil
}

// A pipeline that went as usual is no news to whoever started it. One that failed is, and so is the first that works after that, whoever started either.
func TestOnlyAPipelineThatDidNotGoAsUsualIsNews(t *testing.T) {
	ctx := t.Context()
	repo := runs.NewPostgresRepository(pgtest.TempDB(t))
	svc := runs.NewService(repo, nil, nil, nil, nil, nil)
	box := &titles{sent: make(chan string, 1)}
	told := notificationService.NewService(box, nil, notificationService.WithConfig(&notificationService.ServiceConfig{
		MaxWorkers: 1, QueueSize: 1, BatchSize: 100, PruneInterval: time.Hour, DisableAggregation: true,
	}))
	told.Start(context.Background())
	defer told.Stop()
	admin := &userService.User{ID: "0b6f3a52-5d0c-4c43-9a43-2f1f3f8f6a10", Username: "admin", Name: "Admin User"}
	svc.SetCompletionObserver(&runCompletionNotifier{notificationSvc: told, userSvc: &usersByID{users: []*userService.User{admin}}, failedBefore: repo.FailedBefore, overtaken: repo.Overtaken})

	const schedule, other = "schedule:3d0e8f3c-8f2c-4d43-a5b1-9c0f9b8d2e11", "schedule:5e1c2a4b-1f7d-4c8e-8a2b-6d3f0e9c7b21"
	for i, step := range []struct {
		pipeline, owner, by string
		status              plugin.RunStatus
		want                string
	}{
		{"orders", schedule, "admin", plugin.StatusCompleted, ""},
		{"orders", schedule, "admin", plugin.StatusCompleted, ""},
		{"orders", schedule, "admin", plugin.StatusFailed, "Pipeline Failed"},
		{"stock", other, "admin", plugin.StatusCompleted, ""},
		{"orders", schedule, "admin", plugin.StatusFailed, "Pipeline Failed"},
		{"orders", schedule, "admin", plugin.StatusCancelled, "Pipeline Cancelled"},
		{"orders", schedule, "admin", plugin.StatusCompleted, "Pipeline Works Again"},
		{"orders", schedule, "admin", plugin.StatusCompleted, ""},
		{"orders", schedule, "scheduler", plugin.StatusFailed, ""},
		{"orders", schedule, "admin", plugin.StatusCompleted, "Pipeline Works Again"},
	} {
		run, err := svc.StartRunAs(ctx, step.pipeline, "postgresql", step.by, step.owner, nil)
		require.NoError(t, err)
		require.NoError(t, svc.CompleteRun(ctx, run.RunID, step.status, &plugin.RunSummary{TotalEntities: 3}, ""))
		got := ""
		wait := 5 * time.Second
		if step.want == "" {
			wait = 200 * time.Millisecond
		}
		select {
		case got = <-box.sent:
		case <-time.After(wait):
		}
		assert.Equal(t, step.want, got, "step %d", i+1)
	}
}

// Runs of one pipeline may overlap, and only what ended before a run counts: of two that work after a failure one is news, and a failure that comes after a run is nothing it put right.
func TestOnlyARunThatEndedBeforeCounts(t *testing.T) {
	ctx := t.Context()
	db := pgtest.TempDB(t)
	repo := runs.NewPostgresRepository(db)
	svc := runs.NewService(repo, nil, nil, nil, nil, nil)
	ended := func(status plugin.RunStatus, minute int) *plugin.Run {
		run, err := svc.StartRunAs(ctx, "orders", "postgresql", "admin", "schedule:a", nil)
		require.NoError(t, err)
		require.NoError(t, svc.CompleteRun(ctx, run.RunID, status, &plugin.RunSummary{}, ""))
		_, err = db.Exec(ctx, `UPDATE runs SET completed_at = $2 WHERE id = $1`, run.ID, time.Date(2026, 12, 1, 9, minute, 0, 0, time.UTC))
		require.NoError(t, err)
		return run
	}
	early, failed := ended(plugin.StatusCompleted, 1), ended(plugin.StatusFailed, 2)
	first, second := ended(plugin.StatusCompleted, 3), ended(plugin.StatusCompleted, 4)
	for name, c := range map[string]struct {
		run  *plugin.Run
		want bool
	}{"before the failure": {early, false}, "the failure": {failed, false}, "the first after it": {first, true}, "the second after it": {second, false}} {
		got, err := repo.FailedBefore(ctx, c.run)
		require.NoError(t, err)
		assert.Equal(t, c.want, got, name)
	}
}

// A run that failed before its plugin started, such as on a plugin that could not be installed, is told to its starter as any other.
func TestARunThatFailedBeforeItStartedIsNewsToo(t *testing.T) {
	db := pgtest.TempDB(t)
	box := &titles{sent: make(chan string, 1)}
	told := notificationService.NewService(box, nil)
	admin := &userService.User{ID: "0b6f3a52-5d0c-4c43-9a43-2f1f3f8f6a10", Username: "admin", Name: "Admin User"}
	svc := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	svc.SetFinishObserver(toldOfRunEnd{&runCompletionNotifier{notificationSvc: told, userSvc: &usersByID{users: []*userService.User{admin}}}})
	for i, by := range []string{"admin", "scheduler"} {
		p, err := svc.CreateSchedule(t.Context(), by, "postgresql", map[string]any{}, "", true, false, false, nil)
		require.NoError(t, err)
		job, err := svc.CreateJobRun(t.Context(), &p.ID, by)
		require.NoError(t, err)
		why := "the plugin could not be installed"
		require.NoError(t, svc.CompleteJobRun(t.Context(), job.ID, false, &why, 0, 0, 0, 0, 0))
		assert.Len(t, box.sent, 1-i)
		if i == 0 {
			assert.Equal(t, "Pipeline Failed", <-box.sent)
		}
	}
}

// A CI job that is killed is often started again at once, and by the time the dead run is ended the pipeline has long worked. Whoever stops a run of marmot ingest knows of it too.
func TestAFailureThatALaterRunMadeGoodIsNoNews(t *testing.T) {
	ctx := t.Context()
	repo := runs.NewPostgresRepository(pgtest.TempDB(t))
	svc := runs.NewService(repo, nil, nil, nil, nil, nil)
	box := &titles{sent: make(chan string, 9)}
	admin := &userService.User{ID: "0b6f3a52-5d0c-4c43-9a43-2f1f3f8f6a10", Username: "admin", Name: "Admin User"}
	svc.SetCompletionObserver(&runCompletionNotifier{notificationSvc: notificationService.NewService(box, nil), userSvc: &usersByID{users: []*userService.User{admin}}, failedBefore: repo.FailedBefore, overtaken: repo.Overtaken})
	start := func(source string) func(plugin.RunStatus) {
		run, err := svc.StartRunAs(ctx, "nightly", source, "admin", "user:"+admin.ID, nil)
		require.NoError(t, err)
		return func(status plugin.RunStatus) {
			require.NoError(t, svc.CompleteRun(ctx, run.RunID, status, &plugin.RunSummary{}, ""))
		}
	}
	killed, again := start("postgresql"), start("postgresql")
	again(plugin.StatusCompleted)
	killed(plugin.StatusFailed)
	start("postgresql")(plugin.StatusCompleted)
	start("postgresql")(plugin.StatusCancelled)
	assert.Empty(t, box.sent)

	killed, other := start("postgresql"), start("mysql")
	other(plugin.StatusCompleted)
	killed(plugin.StatusFailed)
	start("postgresql")(plugin.StatusCompleted)
	require.Len(t, box.sent, 2)
	assert.Equal(t, []string{"Pipeline Failed", "Pipeline Works Again"}, []string{<-box.sent, <-box.sent})
}
