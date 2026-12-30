package tasks

import (
	"context"

	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
	"github.com/marmotdata/marmot/internal/core/user"
)

// Users looks up the people tasks run as. The user service implements it. Get returns user.ErrUserNotFound for one that is gone, and the user's roles with their permissions as they are now.
type Users interface {
	Get(ctx context.Context, id string) (*user.User, error)
}

// ServiceAccounts looks up the service accounts tasks run as. The service account service implements it. Get returns serviceaccount.ErrNotFound for one that is gone, and the account's roles with their permissions as they are now.
type ServiceAccounts interface {
	Get(ctx context.Context, id string) (*serviceaccount.ServiceAccount, error)
}

// Models finds the language model a run or a draft uses and is the only way to it, through its Gate. The model connection service implements it. It is asked for every run, so a changed connection or default applies to the next one.
type Models interface {
	modelconn.Gate
	// Resolve returns the model connection id names, or the default for p when id is empty. It returns modelconn.ErrNotFound when id names a connection that is gone and must never answer with another one instead. With an empty id it returns modelconn.ErrNoModel when nothing is connected and modelconn.ErrNoDefault when models are and none is chosen for p.
	Resolve(ctx context.Context, p modelconn.Purpose, id string) (*modelconn.Resolved, error)
	// ForAgent returns every connection a run could call whose task names these three, each empty as in modelconn.Opening.
	ForAgent(ctx context.Context, run, planning, fallback string) (modelconn.AgentModels, error)
	// MayHave reports whether a connection may be sent a context that holds h, false when that cannot be read.
	MayHave(ctx context.Context, id string, h sensitivity.Held) bool
}

var _ Models = (*modelconn.Service)(nil)

// Reporter tells people about a task outside its own page. The in-app notifications implement it, and so may anything that passes results on to chat. It is optional. A Reporter must return soon and handle its own failures, since a run has ended whether or not anyone could be told. It is handed everything and decides what each audience may see: a result goes only to people Access.MayRead allows or whom the task's owner chose. It keeps neither t nor r after it returns.
type Reporter interface {
	// RunFinished is called once for each run that ends, however it ended, on the replica that ended it. Of the runs in a row that a limit on all agents stopped in one month, only the first is told of. r carries its result and no steps.
	RunFinished(ctx context.Context, t *Task, r *Run)
	// NeedsYou tells the task's owner that the task waits for a decision that is not an approval, such as events held in a flood or actions paused by the circuit breaker. message holds no data the task read. data goes with the notification and holds at least task_id and link.
	NeedsYou(ctx context.Context, t *Task, title, message string, data map[string]any)
}

// Mirror keeps an Agent asset in the catalog for each task, so tasks are found, owned and tagged as other agents are. It is optional. The asset never holds the task's prompt or results, which fewer people may read than may read the catalog. The task is what counts and the asset follows it: a failure here never undoes or refuses a change to a task, and the scheduler makes good what failed. Every method may be called again for the same task with the same effect.
type Mirror interface {
	// Ensure makes the task's asset, or brings its name and state up to date, and returns the asset's id for Task.AssetID. It is called after the task is saved and leaves alone the tags, owners and documentation people added. It must refuse to take over an asset that is not this task's.
	Ensure(ctx context.Context, a AgentAsset) (assetID string, err error)
	// Remove takes away the asset of the task with this id, which is usually gone by then. It must not remove an asset it did not make, and none being there is not an error.
	Remove(ctx context.Context, taskID string) error
	// TaskIDs lists the tasks that have an asset, so the scheduler can remove those whose task is gone. The caller reads it before it reads the tasks, so one saved in between is never taken for gone.
	TaskIDs(ctx context.Context) ([]string, error)
}

// AgentAsset is all that a task's asset may show. Anyone who may view assets can read it, which is more people than may see the task, so it never holds who the task runs as, its instructions or description, what its tools are given or anything a run produced.
type AgentAsset struct {
	TaskID string `json:"task_id"`
	Name   string `json:"name"`
	// Trigger is the kind of trigger, such as schedule, without its settings.
	Trigger string `json:"trigger"`
	Enabled bool   `json:"enabled"`
}

// agentAsset is the asset that stands for t.
func agentAsset(t *Task) AgentAsset {
	return AgentAsset{TaskID: t.ID, Name: t.Name, Trigger: t.Trigger.Type, Enabled: t.Enabled}
}

// SearchObserver hears of each task that was saved or deleted, so an index outside Postgres follows. Postgres keeps its own search entries up to date.
type SearchObserver interface {
	OnEntityChanged(ctx context.Context, entityType, entityID string)
	OnEntityDeleted(ctx context.Context, entityType, entityID string)
}
