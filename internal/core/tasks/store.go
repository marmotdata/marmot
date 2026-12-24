package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/core/actions"
	limitspkg "github.com/marmotdata/marmot/internal/core/limits"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// claimLockID serialises run claims across replicas, so the instance's limit on concurrent runs is exact. Arbitrary, fixed.
const claimLockID int64 = 0x6d61726d74736b // "marmtsk"

// createLockID serialises task creation when the instance caps the number of tasks.
const createLockID int64 = 0x6d61726d74736c

// maxEventsPerRun is how many events one event run keeps. The rest are counted, not kept.
const maxEventsPerRun = 20

type store struct {
	db *pgxpool.Pool
}

// ownerColumns are who owns a task: type, id and name now, each empty when nobody does. A removed service account keeps its row, marked as deleted, and owns nothing.
const ownerColumns = `
	CASE WHEN t.owner_user_id IS NOT NULL THEN 'user'
		WHEN EXISTS (SELECT 1 FROM service_accounts sa WHERE sa.id = t.owner_service_account_id AND sa.deleted_at IS NULL) THEN 'service_account'
		ELSE '' END,
	COALESCE(t.owner_user_id, t.owner_service_account_id)::text,
	COALESCE((SELECT COALESCE(NULLIF(u.name, ''), u.username) FROM users u WHERE u.id = t.owner_user_id),
		(SELECT sa.name FROM service_accounts sa WHERE sa.id = t.owner_service_account_id), '')`

// scannedOwner is the TaskOwner ownerColumns read as.
func scannedOwner(kind string, id *string, name string) *TaskOwner {
	if kind == "" || id == nil {
		return nil
	}
	return &TaskOwner{Type: kind, ID: *id, Name: name}
}

const taskColumns = `t.id, t.name, t.description, t.prompt, t.enabled, t.disabled_reason, t.paused_for,
	t.trigger_type, t.run_at, t.cron, t.cooldown_seconds, t.concurrency, t.queue_limit,
	t.run_as_type, t.run_as_id, t.run_as_name, t.sources,
	t.max_steps, t.max_queries, t.max_rows, t.max_tokens, t.timeout_seconds,
	t.next_run_at, t.created_by, t.updated_by, t.created_at, t.updated_at,
	t.actions_paused, t.actions_paused_reason, t.actions_paused_by, t.actions_paused_at, t.on_event,
	t.model_connection_id, t.planning_model_connection_id, t.fallback_model_connection_id, t.monthly_budget_usd::double precision, t.posts_received_to, COALESCE(t.asset_id, ''), ` + ownerColumns + `,
	CASE WHEN t.reports_to_user_id IS NOT NULL THEN 'user' WHEN t.reports_to_team_id IS NOT NULL THEN 'team' WHEN t.reports_to_chat_destination_id IS NOT NULL THEN 'channel' ELSE '' END,
	COALESCE(t.reports_to_user_id, t.reports_to_team_id, t.reports_to_chat_destination_id)::text,
	COALESCE((SELECT COALESCE(NULLIF(u.name, ''), u.username) FROM users u WHERE u.id = t.reports_to_user_id),
		(SELECT tm.name FROM teams tm WHERE tm.id = t.reports_to_team_id),
		(SELECT cd.channel_name FROM chat_destinations cd WHERE cd.id = t.reports_to_chat_destination_id), ''),
	COALESCE((SELECT cd.provider FROM chat_destinations cd WHERE cd.id = t.reports_to_chat_destination_id), ''),
	COALESCE((SELECT cd.connection_id || ' ' || cd.channel_id FROM chat_destinations cd WHERE cd.id = t.reports_to_chat_destination_id), ''),
	(SELECT COUNT(*) FROM task_trigger_matches m WHERE m.task_id = t.id AND m.outcome = 'held'), t.time_zone, CASE WHEN t.limit_reached_until > NOW() THEN t.limit_reached_until END`

func scanTask(row pgx.Row) (*Task, error) {
	var (
		t     Task
		on    []byte
		limit int16
		to    ReportsTo
		toID  *string
		owner TaskOwner
		ownID *string
	)
	err := row.Scan(
		&t.ID, &t.Name, &t.Description, &t.Prompt, &t.Enabled, &t.DisabledReason, &t.PausedFor,
		&t.Trigger.Type, &t.Trigger.RunAt, &t.Trigger.Cron, &t.Trigger.CooldownSeconds, &t.Trigger.Concurrency, &limit,
		&t.RunAs.Type, &t.RunAs.ID, &t.RunAs.Name, &t.Sources,
		&t.Limits.MaxSteps, &t.Limits.MaxQueries, &t.Limits.MaxRows, &t.Limits.MaxTokens, &t.Limits.TimeoutSeconds,
		&t.NextRunAt, &t.CreatedBy, &t.UpdatedBy, &t.CreatedAt, &t.UpdatedAt,
		&t.ActionsPaused, &t.ActionsPausedReason, &t.ActionsPausedBy, &t.ActionsPausedAt, &on,
		&t.ModelConnectionID, &t.PlanningModelConnectionID, &t.FallbackModelConnectionID, &t.MonthlyBudgetUSD, &t.postsTo, &t.AssetID, &owner.Type, &ownID, &owner.Name,
		&to.Type, &toID, &to.Name, &to.Provider, &to.place, &t.HeldEvents, &t.Trigger.TimeZone, &t.LimitReachedUntil,
	)
	if err != nil {
		return nil, err
	}
	utc(t.Trigger.RunAt, t.NextRunAt, t.LimitReachedUntil, &t.CreatedAt, &t.UpdatedAt, t.ActionsPausedAt)
	t.Owner = scannedOwner(owner.Type, ownID, owner.Name)
	if toID != nil {
		to.ID = *toID
		t.ReportsTo = &to
		t.PostsReceived = t.postsTo != "" && t.postsTo == to.place
	}
	t.Trigger.QueueLimit = int(limit)
	if t.Trigger.Type == TriggerEvent {
		if len(on) > 0 {
			t.Trigger.On = &EventTrigger{}
			if err := json.Unmarshal(on, t.Trigger.On); err != nil {
				return nil, fmt.Errorf("decoding event trigger: %w", err)
			}
		}
		t.Trigger.Repeat = RepeatEveryTime
		if t.Trigger.CooldownSeconds > 0 {
			t.Trigger.Repeat = RepeatAfterCooldown
		}
	} else {
		t.Trigger.CooldownSeconds, t.Trigger.Concurrency, t.Trigger.QueueLimit = 0, "", 0
	}
	t.Actions = []ActionBinding{}
	t.Reach = Reach{On: []string{}}
	if t.Sources == nil {
		t.Sources = []string{}
	}
	return &t, nil
}

// taskArgs are a task's writable columns, in the order createTask and updateTask bind them.
func taskArgs(t *Task) ([]any, error) {
	sources := t.Sources
	if sources == nil {
		sources = []string{}
	}
	concurrency, limit := t.Trigger.Concurrency, t.Trigger.QueueLimit
	if concurrency == "" {
		concurrency = ConcurrencyCoalesce
	}
	if limit == 0 {
		limit = defaultQueueLimit
	}
	var on []byte
	if t.Trigger.Type == TriggerEvent && t.Trigger.On != nil {
		var err error
		if on, err = json.Marshal(t.Trigger.On); err != nil {
			return nil, err
		}
	}
	var toUser, toTeam, toChannel string
	switch to := t.ReportsTo; {
	case to == nil:
	case to.Type == ApproverUser:
		toUser = to.ID
	case to.Type == ApproverTeam:
		toTeam = to.ID
	case to.Type == ReportsToChannel:
		toChannel = to.ID
	default:
		return nil, fmt.Errorf("unknown kind of reports_to %q", to.Type)
	}
	var ownerUser, ownerAccount string
	switch o := t.Owner; {
	case o == nil:
	case o.Type == RunAsUser:
		ownerUser = o.ID
	case o.Type == RunAsServiceAccount:
		ownerAccount = o.ID
	default:
		return nil, fmt.Errorf("unknown owner type %q", o.Type)
	}
	pausedFor := t.PausedFor
	if pausedFor == nil {
		pausedFor = []PausedFor{}
	}
	return []any{
		t.Name, t.Description, t.Prompt, t.Enabled,
		t.Trigger.Type, t.Trigger.RunAt, t.Trigger.Cron, t.Trigger.CooldownSeconds, concurrency, limit,
		t.RunAs.Type, t.RunAs.ID, t.RunAs.Name, sources,
		t.Limits.MaxSteps, t.Limits.MaxQueries, t.Limits.MaxRows, t.Limits.MaxTokens, t.Limits.TimeoutSeconds,
		t.NextRunAt, on, t.ModelConnectionID, nullUUID(ownerUser), nullUUID(ownerAccount),
		nullUUID(toUser), nullUUID(toTeam), nullUUID(toChannel), t.DisabledReason, pausedFor,
		t.PlanningModelConnectionID, t.FallbackModelConnectionID, t.MonthlyBudgetUSD, t.postsTo, t.Trigger.TimeZone,
	}, nil
}

func nameTaken(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "tasks_name_key"
}

// createTask inserts a task. maxTasks, when above zero, is the instance's cap on tasks, checked under a lock so concurrent creates cannot pass it.
func (s *store) createTask(ctx context.Context, t *Task, actor Actor, draftID string, maxTasks int64) (*Task, error) {
	args, err := taskArgs(t)
	if err != nil {
		return nil, err
	}
	args = append(args, actor.name(), draftUUID(draftID), draftUUID(actor.userID()))
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	if maxTasks > 0 {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, createLockID); err != nil {
			return nil, fmt.Errorf("taking create lock: %w", err)
		}
		var n int64
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM tasks`).Scan(&n); err != nil {
			return nil, fmt.Errorf("counting tasks: %w", err)
		}
		if n >= maxTasks {
			return nil, &limitspkg.ErrLimitExceeded{
				Resource: ResourceTasks, Current: n, Limit: maxTasks,
				Message: fmt.Sprintf("this instance allows %d agents", maxTasks),
			}
		}
	}
	row := tx.QueryRow(ctx, `
		INSERT INTO tasks AS t (name, description, prompt, enabled,
			trigger_type, run_at, cron, cooldown_seconds, concurrency, queue_limit,
			run_as_type, run_as_id, run_as_name, sources,
			max_steps, max_queries, max_rows, max_tokens, timeout_seconds,
			next_run_at, on_event, model_connection_id, owner_user_id, owner_service_account_id,
			reports_to_user_id, reports_to_team_id, reports_to_chat_destination_id, disabled_reason, paused_for,
			planning_model_connection_id, fallback_model_connection_id, monthly_budget_usd, posts_received_to, time_zone, created_by, updated_by, draft_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29, $30, $31, $32, $33, $34, $35, $35,
			(SELECT id FROM task_drafts WHERE id = $36 AND user_id = $37))
		RETURNING `+taskColumns, args...)
	created, err := scanTask(row)
	if nameTaken(err) {
		return nil, ErrAlreadyExists
	}
	if err != nil {
		return nil, fmt.Errorf("creating task: %w", err)
	}
	// The bindings are saved with the task, so a task never exists, even for a moment, with actions nobody saved.
	if err := replaceBindings(ctx, tx, created.ID, t.Actions); err != nil {
		return nil, err
	}
	created.Actions, created.Reach = t.Actions, reachOf(t.Actions)
	return created, tx.Commit(ctx)
}

// updateTask replaces a task's definition. The reason the task was disabled for goes with the old definition: a saved one is a fresh start, disabled only for what t says.
func (s *store) updateTask(ctx context.Context, t *Task, actor string, now time.Time) (*Task, error) {
	args, err := taskArgs(t)
	if err != nil {
		return nil, err
	}
	// Its limit stays reached unless what it may spend changed, whatever a run that ended meanwhile found
	args = append(args, actor, t.ID, !t.limitChanged, t.LimitReachedUntil)
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	was, err := scanTask(tx.QueryRow(ctx, `SELECT `+taskColumns+` FROM tasks t WHERE t.id = $1 FOR UPDATE OF t`, t.ID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading task: %w", err)
	}
	row := tx.QueryRow(ctx, `
		UPDATE tasks AS t SET name = $1, description = $2, prompt = $3, enabled = $4,
			trigger_type = $5, run_at = $6, cron = $7, cooldown_seconds = $8, concurrency = $9, queue_limit = $10,
			run_as_type = $11, run_as_id = $12, run_as_name = $13, sources = $14,
			max_steps = $15, max_queries = $16, max_rows = $17, max_tokens = $18, timeout_seconds = $19,
			next_run_at = $20, on_event = $21, model_connection_id = $22, owner_user_id = $23, owner_service_account_id = $24,
			reports_to_user_id = $25, reports_to_team_id = $26, reports_to_chat_destination_id = $27, disabled_reason = $28, paused_for = $29,
			planning_model_connection_id = $30, fallback_model_connection_id = $31, monthly_budget_usd = $32, posts_received_to = $33, time_zone = $34, updated_by = $35, updated_at = NOW(),
			limit_reached_until = CASE WHEN $37 THEN limit_reached_until ELSE $38 END
		WHERE t.id = $36
		RETURNING `+taskColumns, args...)
	updated, err := scanTask(row)
	if nameTaken(err) {
		return nil, ErrAlreadyExists
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("updating task: %w", err)
	}
	if err := replaceBindings(ctx, tx, updated.ID, t.Actions); err != nil {
		return nil, err
	}
	// A run waiting to start was asked for by, or with the access of, whoever had the task until now
	switch {
	case !updated.sameHands(was):
		err = cancelPending(ctx, tx, updated.ID, reasonTakenOver)
	case !updated.Enabled:
		err = cancelPending(ctx, tx, updated.ID, reasonPausedFirst)
	}
	if err == nil && !updated.Enabled {
		err = stopRunning(ctx, tx, updated.ID)
	}
	if err != nil {
		return nil, err
	}
	// A saved definition is a new one: changes asked for under the old one are refused rather than left for someone to approve against bindings or a principal that no longer apply. Closing them comes last, as it takes the log's lock.
	if err := actions.CloseOpen(ctx, tx, updated.ID, "The agent was saved after this was asked for.", actor, now); err != nil {
		return nil, err
	}
	updated.Actions, updated.Reach = t.Actions, reachOf(t.Actions)
	return updated, tx.Commit(ctx)
}

func (s *store) renameTask(ctx context.Context, id, name string) error {
	tag, err := s.db.Exec(ctx, `UPDATE tasks SET name = $2, updated_at = NOW() WHERE id = $1`, id, name)
	if nameTaken(err) {
		return ErrAlreadyExists
	}
	if invalidUUID(err) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("renaming task: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *store) getTask(ctx context.Context, id string) (*Task, error) {
	t, err := scanTask(s.db.QueryRow(ctx, `SELECT `+taskColumns+` FROM tasks t WHERE t.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) || invalidUUID(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading task: %w", err)
	}
	return t, nil
}

// invalidUUID reports whether err is Postgres refusing a string as a UUID, which for a lookup by id means there is no such row.
func invalidUUID(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "22P02"
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// taskLatest joins each task's most recent run (lr_any) and most recent finished run (lr_done), each one index lookup on task_runs_task_idx.
const taskLatest = `
	LEFT JOIN LATERAL (SELECT r.created_at FROM task_runs r
		WHERE r.task_id = t.id ORDER BY r.created_at DESC LIMIT 1) lr_any ON true
	LEFT JOIN LATERAL (SELECT r.status, r.outcome, r.error_code FROM task_runs r
		WHERE r.task_id = t.id AND r.status IN ('succeeded', 'failed', 'cancelled')
		ORDER BY r.created_at DESC LIMIT 1) lr_done ON true`

// limitCodes are the codes of runs a limit stopped, for SQL.
const limitCodes = `'` + CodeLimitExceeded + `', '` + agent.CodeBudgetReached + `'`

// pausedCond is true for a task that starts no runs: someone or Marmot paused it, or its monthly limit is reached.
const pausedCond = `(NOT t.enabled OR ` + restingCond + `)`

const restingCond = `COALESCE(t.limit_reached_until > NOW(), false)`

// attentionCond is true for a task someone should look at: its last finished run failed (which includes declined and not completed) or only partly ran, or Marmot paused it. A task a person paused has no reason and does not count, nor does one a limit stopped, its own or one on all agents, since nothing about it is wrong.
const attentionCond = `((lr_done.status = 'failed' AND lr_done.error_code NOT IN (` + limitCodes + `)) OR lr_done.outcome = 'partial' OR (NOT t.enabled AND t.disabled_reason <> ''))`

// runningCond is true for a task with a run waiting to start or under way.
const runningCond = `EXISTS (SELECT 1 FROM task_runs rr WHERE rr.task_id = t.id AND rr.status IN ('pending', 'running'))`

// ownerCond is true for a task the principal ($n, $n+1, $n+2: type, id, audit subject) owns: it runs as them, or they last saved it.
func ownerCond(n int) string {
	return fmt.Sprintf(`((t.run_as_type = $%[1]d AND t.run_as_id = $%[2]d) OR ($%[1]d = 'user' AND t.owner_user_id::text = $%[2]d) OR ($%[1]d = 'service_account' AND t.owner_service_account_id::text = $%[2]d) OR t.updated_by = $%[3]d)`, n, n+1, n+2)
}

// taskWhere builds the WHERE clause for a list filter. withState leaves the state filter out, for counting across states.
func taskWhere(f ListFilter, withState bool) (string, []any) {
	var (
		conds []string
		args  []any
	)
	add := func(cond string, a ...any) {
		conds = append(conds, cond)
		args = append(args, a...)
	}
	if search := strings.TrimSpace(f.Search); search != "" {
		add(fmt.Sprintf(`(t.name ILIKE $%[1]d OR t.description ILIKE $%[1]d)`, len(args)+1), "%"+likeEscaper.Replace(search)+"%")
	}
	if f.Owner != nil {
		add(ownerCond(len(args)+1), f.Owner.Type, f.Owner.ID, f.Owner.Subject)
	}
	if f.Trigger != "" {
		add(fmt.Sprintf(`t.trigger_type = $%d`, len(args)+1), f.Trigger)
	}
	if f.Model != "" {
		add(fmt.Sprintf(`$%d IN (t.model_connection_id, t.planning_model_connection_id, t.fallback_model_connection_id)`, len(args)+1), f.Model)
	}
	if f.Repeating != nil {
		if *f.Repeating {
			add(`t.trigger_type IN ('schedule', 'event')`)
		} else {
			add(`t.trigger_type IN ('once', 'manual')`)
		}
	}
	if withState {
		switch f.State {
		case StateActive:
			add(`t.enabled`)
		case StatePaused:
			add(pausedCond)
		case StateAttention:
			add(attentionCond)
		case StateRunning:
			add(runningCond)
		}
	}
	if len(conds) == 0 {
		return "", nil
	}
	return "WHERE " + strings.Join(conds, " AND "), args
}

func (s *store) listTasks(ctx context.Context, f ListFilter) ([]*Task, int, ListCounts, error) {
	where, args := taskWhere(f, true)
	var total int
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM tasks t`+taskLatest+` `+where, args...).Scan(&total); err != nil {
		return nil, 0, ListCounts{}, fmt.Errorf("counting tasks: %w", err)
	}
	countWhere, countArgs := taskWhere(f, false)
	var counts ListCounts
	if err := s.db.QueryRow(ctx, `SELECT
			COUNT(*) FILTER (WHERE `+attentionCond+`),
			COUNT(*) FILTER (WHERE `+runningCond+`),
			COUNT(*) FILTER (WHERE `+pausedCond+`)
		FROM tasks t`+taskLatest+` `+countWhere, countArgs...).Scan(&counts.Attention, &counts.Running, &counts.Paused); err != nil {
		return nil, 0, ListCounts{}, fmt.Errorf("counting tasks by state: %w", err)
	}
	order := `t.name, t.id`
	switch f.Sort {
	case SortRecent:
		order = `COALESCE(lr_any.created_at, t.updated_at) DESC, t.name, t.id`
	case SortAttention:
		// What needs a look, then what is running, then what runs soonest.
		order = `COALESCE(` + attentionCond + `, false) DESC, ` + runningCond + ` DESC, t.next_run_at NULLS LAST, t.name, t.id`
	}
	n := len(args)
	rows, err := s.db.Query(ctx, `
		SELECT `+taskColumns+` FROM tasks t`+taskLatest+`
		`+where+`
		ORDER BY `+order+fmt.Sprintf(`
		LIMIT $%d OFFSET $%d`, n+1, n+2), append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, ListCounts{}, fmt.Errorf("listing tasks: %w", err)
	}
	defer rows.Close()
	out := []*Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, 0, ListCounts{}, fmt.Errorf("reading task: %w", err)
		}
		out = append(out, t)
	}
	return out, total, counts, rows.Err()
}

// listResults returns finished runs across tasks, most recently finished first. Cancelled runs are left out: they produced nothing to read.
func (s *store) listResults(ctx context.Context, f ResultFilter, withResult bool) ([]*Run, int, error) {
	conds := []string{`r.finished_at IS NOT NULL`, `r.status IN ('succeeded', 'failed')`}
	var args []any
	if f.Owner != nil {
		conds = append(conds, ownerCond(len(args)+1))
		args = append(args, f.Owner.Type, f.Owner.ID, f.Owner.Subject)
	}
	if f.Attention {
		// Only a failure nobody has run past: the task's latest finished run.
		conds = append(conds, `r.status = 'failed'`, `r.error_code NOT IN (`+limitCodes+`)`, `r.id = (SELECT r2.id FROM task_runs r2
			WHERE r2.task_id = r.task_id AND r2.status IN ('succeeded', 'failed', 'cancelled')
			ORDER BY r2.created_at DESC LIMIT 1)`)
	}
	where := "WHERE " + strings.Join(conds, " AND ")
	var total int
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM task_runs r JOIN tasks t ON t.id = r.task_id `+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("counting results: %w", err)
	}
	n := len(args)
	rows, err := s.db.Query(ctx, `
		SELECT `+runColumns(withResult)+`
		FROM task_runs r JOIN tasks t ON t.id = r.task_id
		`+where+`
		ORDER BY r.finished_at DESC, r.id`+fmt.Sprintf(`
		LIMIT $%d OFFSET $%d`, n+1, n+2), append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("listing results: %w", err)
	}
	defer rows.Close()
	out := []*Run{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("reading run: %w", err)
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// deleteTask removes a task and its runs. The changes it asked for stay on record, and those still waiting are refused. The row is locked first, so none is added meanwhile.
func (s *store) deleteTask(ctx context.Context, id, actor string, now time.Time) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	tag, err := tx.Exec(ctx, `SELECT 1 FROM tasks WHERE id = $1 FOR UPDATE`, id)
	if invalidUUID(err) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("locking task: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	// Its runs before the log that CloseOpen locks, as everything that takes both does
	if _, err := tx.Exec(ctx, `SELECT 1 FROM task_runs WHERE task_id = $1 ORDER BY id FOR NO KEY UPDATE`, id); err != nil {
		return fmt.Errorf("locking the task's runs: %w", err)
	}
	if err := actions.CloseOpen(ctx, tx, id, "The agent was deleted.", actor, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, dropRuns(`task_id = $1`), id); err != nil {
		return fmt.Errorf("deleting task runs: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM tasks WHERE id = $1`, id); err != nil {
		return fmt.Errorf("deleting task: %w", err)
	}
	return tx.Commit(ctx)
}

// errTaskTakenOver is a task that no longer has the owner or runs as whom it did when it was read.
var errTaskTakenOver = errors.New("the task was taken over")

// setEnabled pauses or resumes a task. Pausing cancels the runs that had not started and asks one under way to stop. nextRunAt replaces the schedule position when setNext. When was is given, only a task that still has its owner and runs as it does is changed, and any other is errTaskTakenOver.
func (s *store) setEnabled(ctx context.Context, id string, enabled bool, reason string, nextRunAt *time.Time, setNext bool, was *Task) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op

	wasRunAs, wasOwner := "", ""
	if was != nil {
		wasRunAs = was.RunAs.Type + ":" + was.RunAs.ID
		if was.Owner != nil {
			wasOwner = was.Owner.ID
		}
	}
	tag, err := tx.Exec(ctx, `
		UPDATE tasks SET enabled = $2, disabled_reason = $3, paused_for = '[]',
			next_run_at = CASE WHEN $5 THEN $4 ELSE next_run_at END
		WHERE id = $1 AND ($6 = '' OR run_as_type || ':' || run_as_id = $6)
			AND ($7 = '' OR COALESCE(owner_user_id, owner_service_account_id)::text = $7)`, id, enabled, reason, nextRunAt, setNext, wasRunAs, wasOwner)
	if invalidUUID(err) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("updating task: %w", err)
	}
	if tag.RowsAffected() == 0 {
		if was != nil {
			return errTaskTakenOver
		}
		return ErrNotFound
	}
	if !enabled {
		if err := cancelPending(ctx, tx, id, reasonPausedFirst); err != nil {
			return err
		}
		if err := stopRunning(ctx, tx, id); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// reasonPausedDuring is why a run ended that was under way when its task was paused. The run carries it from then on, which tells it from one somebody asked to stop.
const reasonPausedDuring = "Stopped because the agent was paused."

// reasonStoppedAll is why a run ended that was under way when every agent was stopped, as reasonPausedDuring is for one agent.
const reasonStoppedAll = "Stopped because every agent was stopped."

// allStopped reports whether every agent is stopped. When that cannot be told, they are.
func allStopped(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}) (bool, error) {
	var stopped bool
	if err := q.QueryRow(ctx, `SELECT COALESCE((SELECT actions_paused FROM task_action_settings WHERE id), true)`).Scan(&stopped); err != nil {
		return true, fmt.Errorf("reading whether every agent is stopped: %w", err)
	}
	return stopped, nil
}

// stopRunning asks a task's run under way to stop.
func stopRunning(ctx context.Context, tx pgx.Tx, taskID string) error {
	if _, err := tx.Exec(ctx, `
		UPDATE task_runs SET cancel_requested = true, error = $2
		WHERE task_id = $1 AND status = 'running'`, taskID, reasonPausedDuring); err != nil {
		return fmt.Errorf("stopping the run under way: %w", err)
	}
	return nil
}

// stopping returns why a run has to stop: errStoppedAll, errPausedDuring, errCancelRequested or nothing. A task paused and resumed again within its run still stops it.
func (s *store) stopping(ctx context.Context, runID string) (error, error) {
	var (
		requested, enabled bool
		why                string
	)
	if err := s.db.QueryRow(ctx, `
		SELECT r.cancel_requested, r.error, t.enabled FROM task_runs r JOIN tasks t ON t.id = r.task_id
		WHERE r.id = $1`, runID).Scan(&requested, &why, &enabled); err != nil {
		return nil, fmt.Errorf("reading whether the run may go on: %w", err)
	}
	return stopCause(requested, why, enabled), nil
}

func stopCause(requested bool, why string, enabled bool) error {
	switch {
	case requested && why == reasonStoppedAll:
		return errStoppedAll
	case !enabled, requested && why == reasonPausedDuring:
		return errPausedDuring
	case requested:
		return errCancelRequested
	}
	return nil
}

// Why a run was cancelled before it started.
const (
	reasonLimitReached   = "The agent reached its monthly limit before this run started."
	reasonPausedFirst    = "The agent was paused before this run started."
	reasonTakenOver      = "Someone else took the agent over, or it was saved to run as someone else, before this run started."
	reasonCancelledFirst = "Cancelled before it started."
	reasonNoEvents       = "The agent no longer runs on events."
	reasonAskedAgain     = "The agent was asked to run again before this run started."
)

// cancelPending cancels the runs of a task that have not started.
func cancelPending(ctx context.Context, tx pgx.Tx, taskID, why string) error {
	_, err := tx.Exec(ctx, `
		UPDATE task_runs SET status = 'cancelled', error_code = $2, error = $3, finished_at = NOW()
		WHERE task_id = $1 AND status = 'pending'`, taskID, agent.CodeCancelled, why)
	if err != nil {
		return fmt.Errorf("cancelling pending runs: %w", err)
	}
	return nil
}

// sameHands reports whether t has the owner was had and runs as the same principal.
func (t *Task) sameHands(was *Task) bool {
	if t.RunAs.Type != was.RunAs.Type || t.RunAs.ID != was.RunAs.ID {
		return false
	}
	if t.Owner == nil || was.Owner == nil {
		return t.Owner == nil && was.Owner == nil
	}
	return t.Owner.is(was.Owner.Type, was.Owner.ID)
}

// stillRuns returns nil when was, which someone was found to have a right to run, is on and in the same hands, and keeps it so until tx ends.
func stillRuns(ctx context.Context, tx pgx.Tx, was *Task) error {
	now, err := scanTask(tx.QueryRow(ctx, `SELECT `+taskColumns+` FROM tasks t WHERE t.id = $1 FOR SHARE OF t`, was.ID))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case err != nil:
		return fmt.Errorf("reading task: %w", err)
	case !now.sameHands(was):
		return ErrNotRunAs
	case !now.Enabled:
		return ErrPaused
	}
	return nil
}

func runColumns(withResult bool) string {
	result := "NULL::jsonb"
	if withResult {
		result = "r.result"
	}
	return `r.id, r.task_id, t.name, r.status, r.triggered_by, r.trigger_detail, r.requested_by,
	r.scheduled_for, r.run_as_type, r.run_as_id, r.run_as_name, r.model, r.error_code, r.error, r.outcome, ` + result + `,
	r.steps_used, r.queries_used, r.input_tokens, r.output_tokens, r.estimated_cost_usd, r.cancel_requested,
	r.created_at, r.started_at, r.finished_at, COALESCE(r.connection_id, ''), r.connection_name, r.held_class, r.held_why,
	EXISTS (SELECT 1 FROM task_action_proposals w WHERE w.run_id = r.id AND w.status IN ('pending', 'approving') AND w.expires_at > NOW())`
}

func scanRun(row pgx.Row) (*Run, error) {
	var (
		r      Run
		detail []byte
		result []byte
	)
	err := row.Scan(
		&r.ID, &r.TaskID, &r.TaskName, &r.Status, &r.Trigger, &detail, &r.RequestedBy,
		&r.ScheduledFor, &r.RunAs.Type, &r.RunAs.ID, &r.RunAs.Name, &r.Model, &r.ErrorCode, &r.Error, &r.Outcome, &result,
		&r.Usage.Steps, &r.Usage.Queries, &r.Usage.InputTokens, &r.Usage.OutputTokens, &r.Usage.EstimatedCostUSD, &r.cancelRequested,
		&r.CreatedAt, &r.StartedAt, &r.FinishedAt, &r.ModelConnectionID, &r.ModelConnectionName, &r.Held.Class, &r.Held.Why, &r.WaitsForApproval,
	)
	if err != nil {
		return nil, err
	}
	utc(&r.ScheduledFor, &r.CreatedAt, r.StartedAt, r.FinishedAt)
	if r.Status == StatusPending {
		// One that was put back has started nothing yet
		r.StartedAt = nil
	}
	if len(detail) > 0 {
		r.TriggerDetail = detail
	}
	if len(result) > 0 {
		var res agent.Result
		if err := json.Unmarshal(result, &res); err != nil {
			return nil, fmt.Errorf("decoding result: %w", err)
		}
		r.Result = &res
	}
	return &r, nil
}

func (s *store) getRun(ctx context.Context, id string, withResult bool) (*Run, error) {
	r, err := scanRun(s.db.QueryRow(ctx, `
		SELECT `+runColumns(withResult)+`
		FROM task_runs r JOIN tasks t ON t.id = r.task_id
		WHERE r.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) || invalidUUID(err) {
		return nil, ErrRunNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading run: %w", err)
	}
	return r, nil
}

// latestResult returns the most recent run of a task that handed in a result, with the result, or nil.
func (s *store) latestResult(ctx context.Context, taskID string) (*Run, error) {
	r, err := scanRun(s.db.QueryRow(ctx, `
		SELECT `+runColumns(true)+`
		FROM task_runs r JOIN tasks t ON t.id = r.task_id
		WHERE r.task_id = $1 AND r.result IS NOT NULL
		ORDER BY r.finished_at DESC NULLS LAST, r.created_at DESC
		LIMIT 1`, taskID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading latest result: %w", err)
	}
	return r, nil
}

// lastSucceeded is when the last run of a task that succeeded began, or zero.
func (s *store) lastSucceeded(ctx context.Context, taskID string) (time.Time, error) {
	var at *time.Time
	if err := s.db.QueryRow(ctx, `SELECT MAX(started_at) FROM task_runs WHERE task_id = $1 AND status = 'succeeded'`, taskID).Scan(&at); err != nil {
		return time.Time{}, fmt.Errorf("reading when an agent last ran: %w", err)
	}
	if at == nil {
		return time.Time{}, nil
	}
	return *at, nil
}

// latestNews returns the most recent run of a task that handed in a result other than that it found nothing, made with the access the task has now, or nil.
func (s *store) latestNews(ctx context.Context, t *Task) (*Run, error) {
	r, err := scanRun(s.db.QueryRow(ctx, `
		SELECT `+runColumns(true)+`
		FROM task_runs r JOIN tasks t ON t.id = r.task_id
		WHERE r.task_id = $1 AND r.result IS NOT NULL AND r.outcome <> $2 AND r.run_as_type = $3 AND r.run_as_id = $4
		ORDER BY r.finished_at DESC NULLS LAST, r.created_at DESC
		LIMIT 1`, t.ID, agent.OutcomeNothingFound, t.RunAs.Type, t.RunAs.ID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading an agent's last news: %w", err)
	}
	return r, nil
}

// problemRunCond is true for a run that failed (including declined and not completed) or only partly did the task.
const problemRunCond = `(r.status = 'failed' OR r.outcome = 'partial')`

// changeRunCond is true for a run that proposed a change.
const changeRunCond = `EXISTS (SELECT 1 FROM task_action_proposals p WHERE p.run_id = r.id)`

func (s *store) listRuns(ctx context.Context, taskID string, f RunFilter, withResult bool) ([]*Run, int, RunCounts, error) {
	var counts RunCounts
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FILTER (WHERE `+problemRunCond+`), COUNT(*) FILTER (WHERE `+changeRunCond+`)
		FROM task_runs r WHERE r.task_id = $1`, taskID).Scan(&counts.Problems, &counts.Changes); err != nil {
		return nil, 0, RunCounts{}, fmt.Errorf("counting runs by kind: %w", err)
	}
	where := `r.task_id = $1`
	switch f.Kind {
	case RunsProblems:
		where += ` AND ` + problemRunCond
	case RunsChanges:
		where += ` AND ` + changeRunCond
	}
	var total int
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM task_runs r WHERE `+where, taskID).Scan(&total); err != nil {
		return nil, 0, RunCounts{}, fmt.Errorf("counting runs: %w", err)
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+runColumns(withResult)+`
		FROM task_runs r JOIN tasks t ON t.id = r.task_id
		WHERE `+where+`
		ORDER BY r.created_at DESC, r.id
		LIMIT $2 OFFSET $3`, taskID, f.Limit, f.Offset)
	if err != nil {
		return nil, 0, RunCounts{}, fmt.Errorf("listing runs: %w", err)
	}
	defer rows.Close()
	out := []*Run{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, 0, RunCounts{}, fmt.Errorf("reading run: %w", err)
		}
		out = append(out, r)
	}
	return out, total, counts, rows.Err()
}

// lastRuns returns the most recent run of each task.
func (s *store) lastRuns(ctx context.Context, taskIDs []string) (map[string]*Run, error) {
	out := map[string]*Run{}
	if len(taskIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT DISTINCT ON (r.task_id) `+runColumns(false)+`
		FROM task_runs r JOIN tasks t ON t.id = r.task_id
		WHERE r.task_id = ANY($1::uuid[])
		ORDER BY r.task_id, r.created_at DESC`, taskIDs)
	if err != nil {
		return nil, fmt.Errorf("reading last runs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, fmt.Errorf("reading run: %w", err)
		}
		out[r.TaskID] = r
	}
	return out, rows.Err()
}

// latestResults returns, per task, the most recent run that handed in a result, with the result.
func (s *store) latestResults(ctx context.Context, taskIDs []string) (map[string]*Run, error) {
	out := map[string]*Run{}
	if len(taskIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT DISTINCT ON (r.task_id) `+runColumns(true)+`
		FROM task_runs r JOIN tasks t ON t.id = r.task_id
		WHERE r.task_id = ANY($1::uuid[]) AND r.result IS NOT NULL
		ORDER BY r.task_id, r.finished_at DESC NULLS LAST, r.created_at DESC`, taskIDs)
	if err != nil {
		return nil, fmt.Errorf("reading latest results: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, fmt.Errorf("reading run: %w", err)
		}
		out[r.TaskID] = r
	}
	return out, rows.Err()
}

// hasSlotRun reports whether a once or schedule run exists for the slot.
func (s *store) hasSlotRun(ctx context.Context, taskID string, slot time.Time) (bool, error) {
	var exists bool
	err := s.db.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM task_runs
			WHERE task_id = $1 AND scheduled_for = $2 AND triggered_by IN ('once', 'schedule'))`, taskID, slot).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("checking for a slot run: %w", err)
	}
	return exists, nil
}

// insertManualRun queues a manual run, or returns the one already waiting: a task has at most one pending manual run.
func insertManualRun(ctx context.Context, q actions.Queryer, taskID, requestedBy string, detail []byte) (string, error) {
	// The one that waited may have started or ended before it was read, and then there is room for this one
	for range 5 {
		var id string
		err := q.QueryRow(ctx, `
			WITH new AS (
				INSERT INTO task_runs (task_id, status, triggered_by, requested_by, trigger_detail)
				VALUES ($1, 'pending', 'manual', $2, $3)
				ON CONFLICT (task_id) WHERE status = 'pending' AND triggered_by = 'manual' DO NOTHING
				RETURNING id)
			SELECT id FROM new UNION ALL
			SELECT id FROM task_runs WHERE task_id = $1 AND status = 'pending' AND triggered_by = 'manual'
			LIMIT 1`, taskID, requestedBy, detail).Scan(&id)
		if err == nil {
			return id, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("creating run: %w", err)
		}
	}
	return "", errors.New("creating run: the one that waits kept changing")
}

// enqueueDue turns every due once and schedule task into a pending run and moves the task to its next slot. A slot that was missed while nothing was running, or while every agent was stopped, produces one run, not one per missed slot.
func (s *store) enqueueDue(ctx context.Context, now time.Time) (int, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op

	if stopped, err := allStopped(ctx, tx); err != nil || stopped {
		return 0, err
	}
	rows, err := tx.Query(ctx, `
		SELECT `+taskColumns+` FROM tasks t
		WHERE t.enabled AND t.next_run_at IS NOT NULL AND t.next_run_at <= $1
		  AND NOT (t.trigger_type = 'once' AND COALESCE(t.limit_reached_until > $1, false))
		ORDER BY t.next_run_at
		LIMIT 200
		FOR UPDATE SKIP LOCKED`, now)
	if err != nil {
		return 0, fmt.Errorf("finding due tasks: %w", err)
	}
	var due []*Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return 0, fmt.Errorf("reading task: %w", err)
		}
		due = append(due, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	enqueued := 0
	for _, t := range due {
		var next *time.Time
		if t.Trigger.Type == TriggerSchedule {
			// The next slot is at least the minimum interval after this one, whatever the expression says: validation only samples a year of firings.
			from := now
			if floor := t.NextRunAt.Add(minScheduleInterval - time.Second); floor.After(from) {
				from = floor
			}
			at, err := t.Trigger.next(from)
			if err == nil && !at.IsZero() {
				next = &at
			}
		}
		// One whose limit is reached misses the slot, which is not made up for. A once task has no other, so it is not due until its rest ends
		if (t.Trigger.Type == TriggerOnce || t.Trigger.Type == TriggerSchedule) && !t.resting(now) {
			// A once run is for the date the task was given, however late it starts, since that is how a later save knows it has run
			slot := *t.NextRunAt
			if t.Trigger.Type == TriggerOnce && t.Trigger.RunAt != nil {
				slot = *t.Trigger.RunAt
			}
			tag, err := tx.Exec(ctx, `
				INSERT INTO task_runs (task_id, status, triggered_by, scheduled_for)
				VALUES ($1, 'pending', $2, $3)
				ON CONFLICT (task_id, scheduled_for) WHERE triggered_by IN ('once', 'schedule') DO NOTHING`,
				t.ID, t.Trigger.Type, slot)
			if err != nil {
				return 0, fmt.Errorf("enqueueing run: %w", err)
			}
			enqueued += int(tag.RowsAffected())
		}
		if _, err := tx.Exec(ctx, `UPDATE tasks SET next_run_at = $2 WHERE id = $1`, t.ID, next); err != nil {
			return 0, fmt.Errorf("advancing task: %w", err)
		}
	}
	return enqueued, tx.Commit(ctx)
}

// claimRun takes the oldest pending run that is due and marks it running for this replica. The run is held to the task as it is then: it records whose access it uses, and the runs of a paused task are cancelled instead, however it came to be paused, as are those that would start by themselves of one whose limit is reached. Nil when there is nothing to run, every agent is stopped or the instance is at its limit of concurrent runs.
func (s *store) claimRun(ctx context.Context, replica string, maxRunning int) (*Run, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, claimLockID); err != nil {
		return nil, fmt.Errorf("taking claim lock: %w", err)
	}
	if stopped, err := allStopped(ctx, tx); err != nil || stopped {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE task_runs r SET status = 'cancelled', error_code = $1, error = $2, finished_at = NOW()
		FROM tasks t WHERE t.id = r.task_id AND NOT t.enabled AND r.status = 'pending'`, agent.CodeCancelled, reasonPausedFirst); err != nil {
		return nil, fmt.Errorf("cancelling the runs of paused tasks: %w", err)
	}
	if _, err := tx.Exec(ctx, giveBackOnce(`r.status = 'pending' AND `+restingCond)); err != nil {
		return nil, fmt.Errorf("giving tasks at their limit their one time back: %w", err)
	}
	// One asked for by hand goes on to say why it cannot run
	if _, err := tx.Exec(ctx, `
		UPDATE task_runs r SET status = 'cancelled', error_code = $1, error = $2, finished_at = NOW()
		FROM tasks t WHERE t.id = r.task_id AND `+restingCond+` AND r.status = 'pending' AND r.triggered_by <> 'manual'`, agent.CodeCancelled, reasonLimitReached); err != nil {
		return nil, fmt.Errorf("cancelling the runs of tasks at their limit: %w", err)
	}
	var running int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM task_runs WHERE status = 'running'`).Scan(&running); err != nil {
		return nil, fmt.Errorf("counting running runs: %w", err)
	}
	if running >= maxRunning {
		return nil, tx.Commit(ctx)
	}
	var id string
	err = tx.QueryRow(ctx, `
		WITH next AS (
			SELECT r.id, t.run_as_type, t.run_as_id, t.run_as_name FROM task_runs r JOIN tasks t ON t.id = r.task_id
			WHERE r.status = 'pending' AND r.scheduled_for <= NOW() AND t.enabled
			  AND (r.heartbeat_at IS NULL OR r.heartbeat_at <= NOW() - make_interval(secs => CASE WHEN r.started_at > NOW() - make_interval(secs => $4) THEN $3::float8 ELSE $2::float8 END))
			  AND NOT EXISTS (SELECT 1 FROM task_runs x WHERE x.task_id = r.task_id AND x.status = 'running')
			ORDER BY r.scheduled_for, r.created_at
			LIMIT 1
			FOR UPDATE OF r SKIP LOCKED
			FOR SHARE OF t SKIP LOCKED)
		UPDATE task_runs x SET status = 'running', claimed_by = $1, started_at = COALESCE(x.started_at, NOW()), heartbeat_at = NOW(), error = '',
			run_as_type = next.run_as_type, run_as_id = next.run_as_id, run_as_name = next.run_as_name
		FROM next WHERE x.id = next.id
		RETURNING x.id`, replica, eventRetryEvery.Seconds(), toolsRetryFirst.Seconds(), toolsRetrySoon.Seconds()).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, tx.Commit(ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("claiming run: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.getRun(ctx, id, false)
}

// giveBackOnce removes the runs of once tasks that cond picks, which have done nothing, and gives each task back the time it was for, since it has no other. While another call holds part of its budget that time is when the hold ends. A task that has been given a new time meanwhile keeps that.
func giveBackOnce(cond string) string {
	return `
		WITH gone AS (
			DELETE FROM task_runs r USING tasks t
			WHERE t.id = r.task_id AND t.trigger_type = 'once' AND r.triggered_by = 'once' AND ` + cond + `
			RETURNING r.task_id, r.scheduled_for)
		UPDATE tasks t SET next_run_at = GREATEST(gone.scheduled_for, (
			SELECT MAX(h.reserved_until) FROM model_usage h WHERE h.task_id = t.id AND h.reserved_usd > 0 AND h.reserved_until > NOW()))
		FROM gone WHERE t.id = gone.task_id AND t.next_run_at IS NULL`
}

// giveBackOnce does that for a run its budget stopped before it asked a model anything, and for one that waits behind it when the task now rests. One that had begun may have made changes, so it is not run again.
func (s *store) giveBackOnce(ctx context.Context, runID string) error {
	_, err := s.db.Exec(ctx, giveBackOnce(`(r.id = $1 AND r.status = 'failed' AND r.error_code = $2 AND NOT EXISTS (SELECT 1 FROM model_usage u WHERE u.run_id = r.id AND u.calls > 0)
		OR r.status = 'pending' AND `+restingCond+` AND t.id = (SELECT x.task_id FROM task_runs x WHERE x.id = $1))`), runID, agent.CodeBudgetReached)
	return err
}

// putBack has a claimed run that has done nothing yet wait and be claimed again, saying why. It keeps when it was first claimed, from which it is given up, and its last heartbeat, from which it waits. It is not put back when what cancels a run that waits happened since it was claimed, which stopped names, or when it is no longer this replica's. was is the task as it was read when the run began. It is locked, so that whoever saves it or asks for a run meanwhile finds this one waiting.
func (s *store) putBack(ctx context.Context, runID, replica string, was *Task, why string) (back bool, stopped string, err error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return false, "", fmt.Errorf("putting a run back: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	now, err := scanTask(tx.QueryRow(ctx, `SELECT `+taskColumns+` FROM tasks t WHERE t.id = $1 FOR NO KEY UPDATE OF t`, was.ID))
	if err != nil {
		return false, "", fmt.Errorf("putting a run back: %w", err)
	}
	var (
		requested, byEvent, beaten bool
		cause                      string
	)
	err = tx.QueryRow(ctx, `
		SELECT r.cancel_requested, r.error, r.triggered_by = 'event',
			r.triggered_by = 'manual' AND EXISTS (SELECT 1 FROM task_runs x WHERE x.task_id = r.task_id AND x.status = 'pending' AND x.triggered_by = 'manual')
		FROM task_runs r WHERE r.id = $1 AND r.status = 'running' AND r.claimed_by = $2 FOR UPDATE`, runID, replica).Scan(&requested, &cause, &byEvent, &beaten)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", fmt.Errorf("putting a run back: %w", err)
	}
	switch stop := stopCause(requested, cause, now.Enabled); {
	case !now.sameHands(was):
		return false, reasonTakenOver, nil
	case errors.Is(stop, errPausedDuring):
		return false, reasonPausedFirst, nil
	case errors.Is(stop, errStoppedAll):
		return false, reasonStoppedAll, nil
	case stop != nil:
		return false, reasonCancelledFirst, nil
	case byEvent && now.Trigger.Type != TriggerEvent:
		return false, reasonNoEvents, nil
	case beaten:
		return false, reasonAskedAgain, nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE task_runs SET status = 'pending', claimed_by = '', heartbeat_at = NOW(), error = $2 WHERE id = $1`, runID, why); err != nil {
		return false, "", fmt.Errorf("putting a run back: %w", err)
	}
	return true, "", tx.Commit(ctx)
}

// heartbeat marks a run alive. stop is why it has to stop, if it has to; lost is whether the run is no longer this replica's to run.
func (s *store) heartbeat(ctx context.Context, runID, replica string) (stop error, lost bool, err error) {
	var (
		requested bool
		why       string
	)
	err = s.db.QueryRow(ctx, `
		UPDATE task_runs SET heartbeat_at = NOW()
		WHERE id = $1 AND status = 'running' AND claimed_by = $2
		RETURNING cancel_requested, error`, runID, replica).Scan(&requested, &why)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, true, nil
	}
	return stopCause(requested, why, true), false, err
}

// maxModelRunes is how much of a model's name a run keeps.
const maxModelRunes = 100

// setRunConnection records the connection a run uses and the model it asks for or was answered by.
func (s *store) setRunConnection(ctx context.Context, runID string, c modelconn.Connection) error {
	if _, err := s.db.Exec(ctx, `
		UPDATE task_runs SET model = $2, connection_id = $3, connection_name = $4
		WHERE id = $1`, runID, truncate(c.Model, maxModelRunes), c.ID, c.Name); err != nil {
		return fmt.Errorf("recording the run's model: %w", err)
	}
	return nil
}

// cancelPendingEventRuns cancels a task's event runs that have not started.
func (s *store) cancelPendingEventRuns(ctx context.Context, taskID string) error {
	_, err := s.db.Exec(ctx, `
		UPDATE task_runs SET status = 'cancelled', error_code = $2,
			error = $3, finished_at = NOW()
		WHERE task_id = $1 AND status = 'pending' AND triggered_by = 'event'`, taskID, agent.CodeCancelled, reasonNoEvents)
	return err
}

// setTriggerDetail replaces what started a run.
func (s *store) setTriggerDetail(ctx context.Context, runID string, d *triggerDetail) error {
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `UPDATE task_runs SET trigger_detail = $2 WHERE id = $1`, runID, data)
	return err
}

func (s *store) recordUsage(ctx context.Context, runID string, u agent.Usage) error {
	_, err := s.db.Exec(ctx, `
		UPDATE task_runs SET steps_used = $2, queries_used = $3, input_tokens = $4, output_tokens = $5
		WHERE id = $1 AND status = 'running'`, runID, u.Steps, u.Queries, u.InputTokens, u.OutputTokens)
	return err
}

// requestCancel cancels a run that has not started and asks a running one to stop.
func (s *store) requestCancel(ctx context.Context, runID string) error {
	tag, err := s.db.Exec(ctx, `
		UPDATE task_runs SET status = 'cancelled', error_code = $2,
			error = $3, finished_at = NOW()
		WHERE id = $1 AND status = 'pending'`, runID, agent.CodeCancelled, reasonCancelledFirst)
	if invalidUUID(err) {
		return ErrRunNotFound
	}
	if err != nil {
		return fmt.Errorf("cancelling run: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	tag, err = s.db.Exec(ctx, `
		UPDATE task_runs SET cancel_requested = true
		WHERE id = $1 AND status = 'running'`, runID)
	if err != nil {
		return fmt.Errorf("cancelling run: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	var exists bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM task_runs WHERE id = $1)`, runID).Scan(&exists); err != nil {
		return fmt.Errorf("reading run: %w", err)
	}
	if !exists {
		return ErrRunNotFound
	}
	return ErrRunFinished
}

// finish is how a run ends.
type finish struct {
	status string
	code   string
	msg    string
	result *agent.Result
	usage  *agent.Usage
	// held is what the run's context held, zero when nobody can tell.
	held sensitivity.Held
	// costUSD is what the run is estimated to have cost, nil when there is no telling.
	costUSD *float64
	// staleBefore, when set, only finishes the run if its heartbeat is older: the run is being failed because its replica went away.
	staleBefore *time.Time
}

// finishRun ends a running run. False when the run was not running any more, in which case nothing is written.
func (s *store) finishRun(ctx context.Context, runID string, f finish) (bool, error) {
	var resultJSON []byte
	outcome := ""
	if f.result != nil {
		outcome = f.result.Outcome
		var err error
		if resultJSON, err = json.Marshal(f.result); err != nil {
			return false, fmt.Errorf("encoding result: %w", err)
		}
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op

	tag, err := tx.Exec(ctx, `
		UPDATE task_runs SET status = $2, error_code = $3, error = $4, result = $5, outcome = $7, estimated_cost_usd = $8, held_class = $9, held_why = $10, finished_at = NOW()
		WHERE id = $1 AND status = 'running' AND ($6::timestamptz IS NULL OR heartbeat_at < $6)`,
		runID, f.status, f.code, f.msg, resultJSON, f.staleBefore, outcome, f.costUSD, string(f.held.Class), f.held.Why)
	if err != nil {
		return false, fmt.Errorf("finishing run: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if f.usage != nil {
		_, err = tx.Exec(ctx, `
			UPDATE task_runs SET steps_used = $2, queries_used = $3, input_tokens = $4, output_tokens = $5
			WHERE id = $1`, runID, f.usage.Steps, f.usage.Queries, f.usage.InputTokens, f.usage.OutputTokens)
		if err != nil {
			return false, fmt.Errorf("recording usage: %w", err)
		}
	}
	return true, tx.Commit(ctx)
}

// staleRuns returns the running runs whose heartbeat is older than before.
func (s *store) staleRuns(ctx context.Context, before time.Time) ([]string, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id FROM task_runs WHERE status = 'running' AND heartbeat_at < $1`, before)
	if err != nil {
		return nil, fmt.Errorf("finding stale runs: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *store) insertStep(ctx context.Context, runID string, seq int, step agent.Step) error {
	var input any
	if len(step.Input) > 0 {
		input = []byte(step.Input)
	}
	var queryID any
	if step.QueryID != "" {
		queryID = step.QueryID
	}
	var output any
	if step.Output != "" {
		output = step.Output
	}
	_, err := s.db.Exec(ctx, `
		INSERT INTO task_run_steps (run_id, seq, kind, tool, input, summary, status, query_id, duration_ms, output, held_class)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		runID, seq, string(step.Kind), step.Tool, input, step.Summary, string(step.Status), queryID,
		int(step.Duration.Milliseconds()), output, string(step.Kept))
	return err
}

func (s *store) listSteps(ctx context.Context, runID string) ([]Step, error) {
	rows, err := s.db.Query(ctx, `
		SELECT seq, kind, tool, input, summary, status, COALESCE(query_id::text, ''), duration_ms, created_at, COALESCE(output, '')
		FROM task_run_steps WHERE run_id = $1 ORDER BY seq`, runID)
	if err != nil {
		return nil, fmt.Errorf("listing steps: %w", err)
	}
	defer rows.Close()
	out := []Step{}
	for rows.Next() {
		var (
			st    Step
			input []byte
		)
		if err := rows.Scan(&st.Seq, &st.Kind, &st.Tool, &input, &st.Summary, &st.Status, &st.QueryID, &st.DurationMS, &st.CreatedAt, &st.Output); err != nil {
			return nil, fmt.Errorf("reading step: %w", err)
		}
		utc(&st.CreatedAt)
		if len(input) > 0 {
			st.Input = input
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// deleteRunsBefore removes finished runs older than the cutoff, with their steps.
func (s *store) deleteRunsBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	var n int64
	if err := s.db.QueryRow(ctx, dropRuns(`created_at < $1 AND status IN ('succeeded', 'failed', 'cancelled')`), cutoff).Scan(&n); err != nil {
		return 0, fmt.Errorf("deleting old runs: %w", err)
	}
	return n, nil
}

// dropRuns deletes the runs where cond holds and returns how many. What they used still counts towards their month, or deleting an agent would give its tokens back.
func dropRuns(cond string) string {
	return `
		WITH gone AS (
			DELETE FROM task_runs WHERE ` + cond + `
			RETURNING started_at, input_tokens + output_tokens AS tokens
		), kept AS (
			INSERT INTO task_dropped_tokens (month, tokens)
			SELECT date_trunc('month', started_at AT TIME ZONE 'UTC')::date, SUM(tokens) FROM gone
			WHERE started_at IS NOT NULL AND tokens > 0 GROUP BY 1
			ON CONFLICT (month) DO UPDATE SET tokens = task_dropped_tokens.tokens + EXCLUDED.tokens
		)
		SELECT COUNT(*) FROM gone`
}

// stoppedByLimitBefore reports whether the run of r's task that finished before it was stopped by a limit on all agents, or for want of a price, too, since a time.
func (s *store) stoppedByLimitBefore(ctx context.Context, r *Run, since time.Time) (bool, error) {
	var stopped bool
	err := s.db.QueryRow(ctx, `
		SELECT error_code = ANY($4) AND finished_at >= $3 FROM task_runs
		WHERE task_id = $1 AND id <> $2 AND finished_at IS NOT NULL
		ORDER BY finished_at DESC, created_at DESC LIMIT 1`, r.TaskID, r.ID, since, []string{CodeLimitExceeded, agent.CodeNoPrice}).Scan(&stopped)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return stopped, err
}

// keptBefore reports whether, since t was last saved, a run that finished before r had a result its channel did not get for the text from outside in it.
func (s *store) keptBefore(ctx context.Context, t *Task, r *Run) (bool, error) {
	place := ""
	if t.PostsReceived {
		place = t.postsTo
	}
	var kept bool
	err := s.db.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM task_runs q JOIN task_run_steps st ON st.run_id = q.id AND st.kind = $4 AND st.input ? 'read_sensitive'
			WHERE q.task_id = $1 AND q.id <> $2 AND q.finished_at > $3 AND q.finished_at <= $5 AND q.status = 'succeeded' AND q.outcome <> $6
			  AND st.input->>'received' = 'true' AND st.input->>'read_sensitive' = 'false'
			  AND ($7 = '' OR COALESCE(st.input->>'posts_to', '') <> $7))`,
		t.ID, r.ID, t.UpdatedAt, string(agent.StepNote), r.FinishedAt, agent.OutcomeNothingFound, place).Scan(&kept)
	return kept, err
}

// runsStartedSince counts the runs that reached the model since a time, and the runs waiting to, when withPending.
func (s *store) runsStartedSince(ctx context.Context, since time.Time, withPending bool) (int64, error) {
	var n int64
	err := s.db.QueryRow(ctx, `
		SELECT COUNT(*) FROM task_runs
		WHERE (started_at >= $1 AND status <> 'pending' AND (steps_used > 0 OR error_code <> ALL($2))) OR ($3 AND status = 'pending')`,
		since, []string{CodeLimitExceeded, agent.CodeBudgetReached, agent.CodeNoPrice, CodeRunAsUnavailable, CodeNoModel, CodeModelUnavailable, CodeToolsUnavailable, CodeContextTooSmall}, withPending).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("counting runs: %w", err)
	}
	return n, nil
}

// tokensSince sums the tokens runs used since the start of a month, those of deleted runs included.
func (s *store) tokensSince(ctx context.Context, since time.Time) (int64, error) {
	var n int64
	err := s.db.QueryRow(ctx, `
		SELECT (SELECT COALESCE(SUM(input_tokens + output_tokens), 0) FROM task_runs WHERE started_at >= $1::timestamptz)
		     + (SELECT COALESCE(SUM(tokens), 0) FROM task_dropped_tokens WHERE month >= ($1::timestamptz AT TIME ZONE 'UTC')::date)`, since).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("summing tokens: %w", err)
	}
	return n, nil
}

// utc puts times read from Postgres in UTC, so the API answers the same way whatever the server's time zone.
func utc(times ...*time.Time) {
	for _, t := range times {
		if t != nil {
			*t = t.UTC()
		}
	}
}

// tasksByID reads the tasks with these ids, without their bindings. One that is gone is left out.
func (s *store) tasksByID(ctx context.Context, ids []string) (map[string]*Task, error) {
	out := map[string]*Task{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `SELECT `+taskColumns+` FROM tasks t WHERE t.id = ANY($1::uuid[])`, ids)
	if err != nil {
		return nil, fmt.Errorf("reading tasks: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, fmt.Errorf("reading task: %w", err)
		}
		out[t.ID] = t
	}
	return out, rows.Err()
}
