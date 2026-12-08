package v1

import (
	"context"
	"testing"
	"time"

	notificationService "github.com/marmotdata/marmot/internal/core/notification"
	userService "github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/stretchr/testify/assert"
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
			n := &runCompletionNotifier{notificationSvc: svc, userSvc: &usersByID{users: []*userService.User{admin}}}

			run := tt.run
			run.ID = "run-1"
			run.PipelineName = "orders"
			run.Status = plugin.StatusCompleted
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
