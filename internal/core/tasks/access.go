package tasks

import (
	"context"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
)

// Access is everything this package asks about who may do what. FlatAccess implements it over Marmot's roles, where a permission covers the whole instance; an access system that decides asset by asset implements it elsewhere and is passed in instead. Every method must fail closed: a nil principal, a nil argument or a lookup that fails is never permission.
type Access interface {
	// Resolve loads the principal runAs names and what it may do, afresh on every call, so access taken away during a run applies to the run's next step: an implementation must not cache. It returns ErrRunAsUnavailable, wrapped with why, when that principal is gone, inactive, one of Marmot's own accounts or barred from signing in. Any other failure, such as a database that cannot be reached, is returned as it is and never as ErrRunAsUnavailable, because a run that meets that error pauses its task. The Identity is nil whenever the error is not.
	Resolve(ctx context.Context, runAs RunAs) (Identity, error)
	// MayRunAs returns nil when saver may have a task run as sa, and ErrServiceAccountForbidden, wrapped with why, when not. It is asked when a task is saved to run as sa, when someone asks to run or resume a task that already does, and of the task's owner when a run starts and before each thing it does, since each uses the account's access. One of Marmot's own accounts is refused whoever asks. It does not say whether sa is active: Resolve does, each time the task runs.
	MayRunAs(ctx context.Context, saver auth.Principal, sa *serviceaccount.ServiceAccount) error
	// MayRead reports whether viewer may read what t's runs produced: results, excerpts, steps and what the events that started them name. Whether a run failed and why is for anyone who may see the task. It reads only t's Owner and RunAs, so a list may ask it for each row, and an implementation should look up no more than whether an owner may still use the service account their task runs as, without which they may not read what it found. A failure is false.
	MayRead(ctx context.Context, viewer auth.Principal, t *Task) bool
	// MayChange reports whether p may change t: edit, rename, pause, resume, run or delete it, stop its runs or decide about its events and actions. It is asked on top of the permission to manage tasks, which lets people make tasks and says nothing about anyone else's. It reads only t's Owner, never who the task runs as or reports to. A failure is false.
	MayChange(ctx context.Context, p auth.Principal, t *Task) bool
}

// Identity is a principal with what it may do as Access.Resolve found it. It answers for one step of a run and is not kept for the next. Every method must fail closed.
type Identity interface {
	// Principal is who acts, for the services that take one and for audit entries.
	Principal() auth.Principal
	// Context returns ctx carrying what a request signed in as the principal would, for services that read access from the context. Every catalog, knowledge and query call of a run is made with it.
	Context(ctx context.Context) context.Context
	// Can reports whether the principal holds a permission across the whole instance, named as the API's route checks name it ("assets", "ingestion"). A permission held over only part of the instance is not enough.
	Can(resource, action string) bool
	// SeesAsset reports whether the principal holds an assets permission ("view", "query") on the asset with this MRN, which need not exist. An empty MRN is false even for a principal that sees everything. With an error the answer is false.
	SeesAsset(ctx context.Context, action, mrn string) (bool, error)
	// SeesEveryAsset reports whether the principal holds an assets permission on every asset. It decides what cannot be checked one by one, such as an asset that has been deleted.
	SeesEveryAsset(action string) bool
	// NarrowSearch limits f to the assets the principal may view and reports whether there can be any. On false the caller returns nothing without searching, because f is then not narrowed. An empty filter asks only whether the principal may view any asset at all.
	NarrowSearch(f *asset.SearchFilter) bool
	// MayUseSource reports whether the principal may use the tools of the pipeline with this name, which is what reading through them, reading its alerts and proposing changes to it take. It is what using them from chat takes and no more: querying the source's data is MayQuery's to decide. The actions service makes its own checks besides. A pipeline with no name is false.
	MayUseSource(ctx context.Context, source string) bool
	// MayQuery reports whether the principal may query anything in the source with this name, or in any source at all when the name is empty. It is asked when a task is saved, to say early that its queries would be refused; each query is decided on its own.
	MayQuery(ctx context.Context, source string) bool
}
