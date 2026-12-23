package modelusage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/background"
)

// How well a cost is known.
const (
	// StatusActual is a cost from what the servers reported.
	StatusActual = "actual"
	// StatusEstimated is a cost where a server did not report its usage, or one carried over from before the ledger.
	StatusEstimated = "estimated"
	// StatusUnknown is where at least one call had no price.
	StatusUnknown = "unknown"
)

// Total is what a number of calls used and cost together.
type Total struct {
	Calls int64 `json:"calls"`
	// InputTokens counts those read from the prompt cache and written to it too.
	InputTokens      int64 `json:"input_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
	CacheReadTokens  int64 `json:"cache_read_tokens"`
	CacheWriteTokens int64 `json:"cache_write_tokens"`
	// CostUSD is the known part of the cost, by the prices at the time of each call. It is left out when no call had a price, which is not a cost of zero.
	CostUSD *float64 `json:"cost_usd,omitempty" extensions:"x-nullable"`
	// UnpricedTokens are the tokens of calls with no price, which cost_usd leaves out.
	UnpricedTokens int64 `json:"unpriced_tokens"`
	// CostStatus is unknown when part of the cost is, estimated when a server did not report what it used, and actual otherwise. It is left out when there were no calls.
	CostStatus string `json:"cost_status,omitempty" enums:"actual,estimated,unknown"`
} // @name ModelUsageTotal

const totalColumns = `COALESCE(SUM(calls), 0)::bigint, COALESCE(SUM(input_tokens), 0)::bigint, COALESCE(SUM(output_tokens), 0)::bigint,
	COALESCE(SUM(cache_read_tokens), 0)::bigint, COALESCE(SUM(cache_write_tokens), 0)::bigint,
	SUM(cost_usd)::double precision, COALESCE(SUM(unpriced_tokens), 0)::bigint,
	CASE WHEN COUNT(*) = 0 THEN '' WHEN bool_or(cost_status = 'unknown') THEN 'unknown' WHEN bool_or(cost_status = 'estimated') THEN 'estimated' ELSE 'actual' END`

func (t *Total) into() []any {
	return []any{&t.Calls, &t.InputTokens, &t.OutputTokens, &t.CacheReadTokens, &t.CacheWriteTokens, &t.CostUSD, &t.UnpricedTokens, &t.CostStatus}
}

// Filter chooses which usage is added up. Every field that is set has to match, and at least one must be.
type Filter struct {
	// Month is any time in the month, which is taken in UTC.
	Month   time.Time
	TaskID  string
	RunID   string
	UserID  string
	TurnIDs []string
}

// matching reads the calls that were made: a row whose only call never came back has none.
const matching = ` FROM model_usage WHERE calls > 0 AND ($1::date IS NULL OR month = $1) AND ($2::uuid IS NULL OR task_id = $2)
	AND ($3::uuid IS NULL OR run_id = $3) AND ($4::uuid IS NULL OR user_id = $4) AND ($5::uuid[] IS NULL OR turn_id = ANY($5))`

func (f Filter) args() ([]any, error) {
	if f.Month.IsZero() && f.TaskID == "" && f.RunID == "" && f.UserID == "" && f.TurnIDs == nil {
		return nil, errors.New("say which month, agent, run, person or turns to add up")
	}
	var month any
	if !f.Month.IsZero() {
		month = Month(f.Month)
	}
	return []any{month, orNull(f.TaskID), orNull(f.RunID), orNull(f.UserID), f.TurnIDs}, nil
}

// Total adds up everything f matches.
func (l *Ledger) Total(ctx context.Context, f Filter) (Total, error) {
	var t Total
	args, err := f.args()
	if err != nil {
		return t, err
	}
	if err := l.db.QueryRow(ctx, `SELECT `+totalColumns+matching, args...).Scan(t.into()...); err != nil {
		return Total{}, fmt.Errorf("adding up model usage: %w", err)
	}
	return t, nil
}

// Key is what TotalsBy tells usage apart by.
type Key string

const (
	ByUse        Key = "use"
	ByConnection Key = "connection_id"
	ByAgent      Key = "task_id"
	ByPerson     Key = "user_id"
	ByTurn       Key = "turn_id"
)

// TotalsBy adds up what f matches for each value of key. Usage that has none is left out, such as a chat's by agent. Calls to a connection that was tested before it was saved are under the empty id.
func (l *Ledger) TotalsBy(ctx context.Context, key Key, f Filter) (map[string]Total, error) {
	switch key {
	case ByUse, ByConnection, ByAgent, ByPerson, ByTurn:
	default:
		return nil, fmt.Errorf("usage is not kept by %q", key)
	}
	args, err := f.args()
	if err != nil {
		return nil, err
	}
	column := string(key)
	rows, err := l.db.Query(ctx, `SELECT `+column+`::text, `+totalColumns+matching+` AND `+column+` IS NOT NULL GROUP BY `+column, args...) //nolint:gosec // G202: the column is one of the constants above
	if err != nil {
		return nil, fmt.Errorf("adding up model usage: %w", err)
	}
	defer rows.Close()
	out := map[string]Total{}
	for rows.Next() {
		var (
			id string
			t  Total
		)
		if err := rows.Scan(append([]any{&id}, t.into()...)...); err != nil {
			return nil, fmt.Errorf("reading model usage: %w", err)
		}
		out[id] = t
	}
	return out, rows.Err()
}

// ModelTotal is what one connection used for one part of the work.
type ModelTotal struct {
	// Slot is run for the model the work began on, planning for the one that decides on changes, fallback for the one that took over when another failed, and sensitive for the one that went on where data marked sensitive may go.
	Slot         string `json:"slot" enums:"run,planning,fallback,sensitive"`
	ConnectionID string `json:"connection_id"`
	// Name, Location and Model are as they were at the last call.
	Name     string `json:"name"`
	Location string `json:"location" enums:"local,private,external"`
	Model    string `json:"model"`
	Total
} // @name ModelSlotUsage

// Models tells what f matches apart by slot and connection, in the order each was first used, which is which model did what in a run or for an agent.
func (l *Ledger) Models(ctx context.Context, f Filter) ([]ModelTotal, error) {
	args, err := f.args()
	if err != nil {
		return nil, err
	}
	const last = `(array_agg(%[1]s ORDER BY updated_at DESC, id DESC))[1]`
	rows, err := l.db.Query(ctx, `SELECT slot, connection_id, `+fmt.Sprintf(last, "connection_name")+`, `+fmt.Sprintf(last, "location")+`, `+fmt.Sprintf(last, "model")+`, `+
		totalColumns+matching+` GROUP BY slot, connection_id ORDER BY MIN(id)`, args...)
	if err != nil {
		return nil, fmt.Errorf("adding up model usage: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ModelTotal, error) {
		var m ModelTotal
		err := row.Scan(append([]any{&m.Slot, &m.ConnectionID, &m.Name, &m.Location, &m.Model}, m.into()...)...)
		return m, err
	})
}

const (
	// keepMonths is how many whole months of usage are kept beside the current one.
	keepMonths    = 24
	pruneInterval = 24 * time.Hour
)

type stopper interface{ Stop() }

// Prune removes usage from more than 24 months before the current one and returns how many rows went.
func (l *Ledger) Prune(ctx context.Context) (int64, error) {
	tag, err := l.db.Exec(ctx, `DELETE FROM model_usage WHERE month < $1`, Month(l.now()).AddDate(0, -keepMonths, 0))
	if err != nil {
		return 0, fmt.Errorf("removing old model usage: %w", err)
	}
	return tag.RowsAffected(), nil
}

// Start begins removing old usage daily, on one replica at a time, until Stop.
func (l *Ledger) Start(ctx context.Context) {
	task := background.NewSingletonTask(background.SingletonConfig{
		Name: "model-usage-retention", DB: l.db, Interval: pruneInterval, InitialDelay: 10 * time.Minute,
		TaskFn: func(ctx context.Context) error {
			n, err := l.Prune(ctx)
			if n > 0 {
				log.Info().Int64("rows", n).Msg("Removed old model usage")
			}
			return err
		},
	})
	task.Start(ctx)
	l.pruner = task
}

// Stop ends the removal of old usage.
func (l *Ledger) Stop() {
	if l.pruner != nil {
		l.pruner.Stop()
	}
}
