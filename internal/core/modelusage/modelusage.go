// Package modelusage is the ledger of what calls to language models used and cost, and what holds an agent to its monthly budget. Whatever calls a model opens a Session here and records every call on it. A cost is worked out when the call is recorded, by the prices of that moment, and never again. A call with no price has an unknown cost, which is kept apart from a cost of zero everywhere.
package modelusage

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/core/llm"
)

var (
	// ErrBudgetReached is returned when a call could take an agent over its budget for the month. The error is a *BudgetError.
	ErrBudgetReached = errors.New("the budget for the month is reached")
	// ErrNoPrice is returned when a call would count against a budget but the model has no price, so nobody can tell what it would spend.
	ErrNoPrice = errors.New("the model has no price, so its cost cannot be held to a budget")
)

// BudgetError says how far an agent's spending is from its budget.
type BudgetError struct {
	BudgetUSD float64
	// SpentUSD is what the month's calls with a known price cost.
	SpentUSD float64
	// ReservedUSD is what the agent's other calls under way may still cost.
	ReservedUSD float64
	// NeededUSD is the most the refused call could have cost.
	NeededUSD float64
	// Until is when the next month starts, in UTC.
	Until time.Time
}

func (e *BudgetError) Error() string {
	return fmt.Sprintf("%v: $%.4f of $%.2f is spent, calls under way may cost $%.4f and this one up to $%.4f", ErrBudgetReached, e.SpentUSD, e.BudgetUSD, e.ReservedUSD, e.NeededUSD)
}

func (e *BudgetError) Unwrap() error { return ErrBudgetReached }

// cacheWriteRate is what an input token written to the prompt cache costs, as a multiple of the input price. Anthropic charges it for the 5-minute cache Marmot asks for, and OpenAI for the writes it reports (GPT-5.6 and later); Marmot never asks either for a longer-lived cache, which costs more.
var cacheWriteRate = big.NewRat(5, 4)

// Prices are a connection's prices in US dollars per million tokens. Nil means no price is set, which is not the same as 0.
type Prices struct {
	Input, Output *float64
	// CachedInput is what input tokens read from the prompt cache cost. Without it they cost the input price.
	CachedInput *float64
	// Long is what a longer prompt costs, nil when it costs the same.
	Long *Long
}

// Long is how much more a call costs whose prompt has more than Above tokens, those from the cache included. It applies to the whole call.
type Long struct {
	Above       int64   `json:"above_tokens"`
	InputTimes  float64 `json:"input_times"`
	OutputTimes float64 `json:"output_times"`
} // @name ModelLongPrompt

// Known reports whether there is a price for both input and output: half a cost would pass for all of it.
func (p Prices) Known() bool { return p.Input != nil && p.Output != nil }

// Cost is what usage costs by these prices, false when they are not known.
func (p Prices) Cost(u llm.TokenUsage) (float64, bool) {
	c, err := p.cost(u)
	if c == nil || err != nil {
		return 0, false
	}
	f, _ := c.Float64()
	return f, true
}

// cost is exact, so that many small amounts add up to what they are. It is nil when the prices are not known.
func (p Prices) cost(u llm.TokenUsage) (*big.Rat, error) {
	if !p.Known() {
		return nil, nil
	}
	in, out, cached, err := p.exact(u.Input)
	if err != nil {
		return nil, err
	}
	// Input already counts the tokens read from the cache and written to it once.
	read := min(max(u.CacheRead, 0), max(u.Input, 0))
	total := tokens(u.Input-read, in)
	total.Add(total, tokens(read, cached))
	total.Add(total, tokens(u.CacheWrite, new(big.Rat).Mul(in, new(big.Rat).Sub(cacheWriteRate, big.NewRat(1, 1)))))
	total.Add(total, tokens(u.Output, out))
	return total, nil
}

// most is the most a call can cost when nobody can say yet which of its input is cached: all of it at the dearest rate.
func (p Prices) most(input, output int64) (*big.Rat, error) {
	in, out, cached, err := p.exact(input)
	if err != nil {
		return nil, err
	}
	dearest := new(big.Rat).Mul(in, cacheWriteRate)
	if cached.Cmp(dearest) > 0 {
		dearest = cached
	}
	total := tokens(input, dearest)
	return total.Add(total, tokens(output, out)), nil
}

// exact are the prices of a call whose prompt has input tokens.
func (p Prices) exact(input int64) (in, out, cached *big.Rat, err error) {
	if in, err = decimal(*p.Input); err != nil {
		return nil, nil, nil, fmt.Errorf("input price: %w", err)
	}
	if out, err = decimal(*p.Output); err != nil {
		return nil, nil, nil, fmt.Errorf("output price: %w", err)
	}
	cached = new(big.Rat).Set(in)
	if p.CachedInput != nil {
		if cached, err = decimal(*p.CachedInput); err != nil {
			return nil, nil, nil, fmt.Errorf("cached input price: %w", err)
		}
	}
	if p.Long == nil || input <= p.Long.Above {
		return in, out, cached, nil
	}
	more, err := decimal(p.Long.InputTimes)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("long input price: %w", err)
	}
	moreOut, err := decimal(p.Long.OutputTimes)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("long output price: %w", err)
	}
	return in.Mul(in, more), out.Mul(out, moreOut), cached.Mul(cached, more), nil
}

// tokens is what n tokens cost at a price per million.
func tokens(n int64, perMillion *big.Rat) *big.Rat {
	return new(big.Rat).Mul(big.NewRat(max(n, 0), 1e6), perMillion)
}

// decimal reads an amount as the decimal a person typed, so 0.1 is a tenth and not the binary fraction nearest to it.
func decimal(f float64) (*big.Rat, error) {
	r, ok := new(big.Rat).SetString(strconv.FormatFloat(f, 'f', -1, 64))
	if !ok || r.Sign() < 0 {
		return nil, fmt.Errorf("%v is not an amount of 0 or more", f)
	}
	return r, nil
}

// numeric writes an amount for Postgres in full. Every amount here is a decimal over a power of ten, so it always ends.
func numeric(r *big.Rat) string {
	n, _ := r.FloatPrec()
	return r.FloatString(n)
}

// Month is the first day of t's month in UTC.
func Month(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// Ledger keeps the usage in Postgres.
type Ledger struct {
	db  *pgxpool.Pool
	now func() time.Time

	pruner stopper
}

// New returns the ledger in db.
func New(db *pgxpool.Pool) *Ledger {
	return &Ledger{db: db, now: time.Now}
}

// Subject is what a session's usage counts towards. Ids that do not apply are empty.
type Subject struct {
	// Use is what the model is called for, such as chat or agent.
	Use            string
	UserID         string
	ConversationID string
	TurnID         string
	TaskID         string
	RunID          string
}

// Answerer is the connection that answers a call, as it is at that moment.
type Answerer struct {
	// Slot is the choice that made it answer, such as run or planning.
	Slot         string
	ConnectionID string
	Name         string
	Location     string
	// Model is the model the connection asks for.
	Model  string
	Prices Prices
}

// Session is one conversation, run, draft or test. It makes one call at a time, and everything it uses counts towards the month it started in.
type Session struct {
	ledger  *Ledger
	id      string
	subject Subject
	started time.Time
}

// Open starts a session. Nothing is stored until a call is reserved or recorded.
func (l *Ledger) Open(s Subject) *Session {
	return &Session{ledger: l, id: uuid.NewString(), subject: s, started: l.now().UTC()}
}

// Reservation is what a call that is about to be made may use at most.
type Reservation struct {
	BudgetUSD    float64
	InputTokens  int64
	OutputTokens int64
	// For is how long the call can take. A reservation nobody settles, because the server died, counts for nothing once it has passed, so it must be no shorter than the call.
	For time.Duration
}

// Reserve holds the most a call can cost against the agent's budget for the session's month, or refuses with a *BudgetError when that does not fit beside what the agent has spent and what its other calls have reserved. A call that reaches the budget exactly fits. It replaces what the session had reserved before. Every call that counts against a budget reserves first and is then recorded.
func (s *Session) Reserve(ctx context.Context, by Answerer, r Reservation) error {
	switch {
	case s.subject.TaskID == "":
		return errors.New("only an agent has a budget")
	case r.For <= 0:
		return errors.New("a reservation needs a time to end")
	case r.InputTokens < 0 || r.OutputTokens < 0:
		return errors.New("a reservation cannot be for fewer than 0 tokens")
	case !by.Prices.Known():
		return ErrNoPrice
	}
	budget, err := decimal(r.BudgetUSD)
	if err != nil {
		return fmt.Errorf("budget: %w", err)
	}
	need, err := by.Prices.most(r.InputTokens, r.OutputTokens)
	if err != nil {
		return err
	}
	// Each statement has to see what was committed while it waited for the lock, whatever the database's own default is.
	tx, err := s.ledger.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("reserving against a budget: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('model_usage:' || $1::uuid::text, 0))`, s.subject.TaskID); err != nil {
		return fmt.Errorf("waiting for the agent's other calls: %w", err)
	}
	e := &BudgetError{BudgetUSD: r.BudgetUSD, Until: Month(s.started).AddDate(0, 1, 0)}
	e.NeededUSD, _ = need.Float64()
	var fits bool
	if err := tx.QueryRow(ctx, `
		SELECT spent + reserved + $4::numeric <= $5::numeric, spent::double precision, reserved::double precision FROM (
			SELECT COALESCE(SUM(cost_usd), 0) AS spent,
			       COALESCE(SUM(reserved_usd) FILTER (WHERE reserved_until > clock_timestamp() AND session_id <> $3), 0) AS reserved
			  FROM model_usage WHERE task_id = $1 AND month = $2) m`,
		s.subject.TaskID, Month(s.started), s.id, numeric(need), numeric(budget)).Scan(&fits, &e.SpentUSD, &e.ReservedUSD); err != nil {
		return fmt.Errorf("adding up the agent's month: %w", err)
	}
	if !fits {
		return e
	}
	if _, err := tx.Exec(ctx, `UPDATE model_usage SET reserved_usd = 0, reserved_until = NULL WHERE session_id = $1 AND reserved_until IS NOT NULL`, s.id); err != nil {
		return fmt.Errorf("replacing a reservation: %w", err)
	}
	// Until a call is recorded there is no cost to know, so the row says unknown and not 0.
	if _, err := tx.Exec(ctx, insert+`, reserved_usd, reserved_until) VALUES (`+values+`, 'unknown', $16::numeric, clock_timestamp() + $17::interval)
		ON CONFLICT ON CONSTRAINT model_usage_session_key DO UPDATE SET reserved_usd = EXCLUDED.reserved_usd, reserved_until = EXCLUDED.reserved_until, updated_at = clock_timestamp()`,
		append(s.row(by), numeric(need), r.For)...); err != nil {
		return fmt.Errorf("reserving against a budget: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("reserving against a budget: %w", err)
	}
	return nil
}

// The columns a row starts with, which row gives the values of.
const (
	insert = `INSERT INTO model_usage AS m (month, use, slot, connection_id, connection_name, location, model, user_id, conversation_id, turn_id, task_id, run_id, session_id, started_at, updated_at, cost_status`
	values = `$1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15`
)

func (s *Session) row(by Answerer) []any {
	return []any{
		Month(s.started), s.subject.Use, by.Slot, by.ConnectionID, by.Name, by.Location, by.Model,
		orNull(s.subject.UserID), orNull(s.subject.ConversationID), orNull(s.subject.TurnID), orNull(s.subject.TaskID), orNull(s.subject.RunID),
		s.id, s.started, s.ledger.now().UTC(),
	}
}

func orNull(id string) any {
	if id == "" {
		return nil
	}
	return id
}

// Call is a call that was made.
type Call struct {
	Usage llm.TokenUsage
	// Estimated is set when the server did not report what it used and Usage is Marmot's own count.
	Estimated bool
	// Model is the model the server says answered, empty when it did not say.
	Model string
}

// settleTime bounds how long recording a call may take once whatever asked for the call is gone.
const settleTime = 10 * time.Second

// Record counts a call with its cost by the prices of now, and gives back what was reserved for it. It also does so when ctx has ended, because the tokens are spent either way.
func (s *Session) Record(ctx context.Context, by Answerer, c Call) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTime)
	defer cancel()
	u := llm.TokenUsage{Input: max(c.Usage.Input, 0), Output: max(c.Usage.Output, 0), CacheRead: max(c.Usage.CacheRead, 0), CacheWrite: max(c.Usage.CacheWrite, 0)}
	if c.Model != "" {
		by.Model = c.Model
	}
	// A price that is no price leaves the cost unknown rather than the call uncounted.
	amount, err := by.Prices.cost(u)
	if err != nil {
		amount = nil
	}
	var cost any
	status, unpriced := StatusUnknown, u.Input+u.Output
	if amount != nil {
		cost, unpriced, status = numeric(amount), 0, StatusActual
		if c.Estimated {
			status = StatusEstimated
		}
	}
	if _, err := s.ledger.db.Exec(ctx, insert+`, calls, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cost_usd, unpriced_tokens)
		VALUES (`+values+`, $16, 1, $17, $18, $19, $20, $21::numeric, $22)
		ON CONFLICT ON CONSTRAINT model_usage_session_key DO UPDATE SET
			calls = m.calls + 1, input_tokens = m.input_tokens + EXCLUDED.input_tokens, output_tokens = m.output_tokens + EXCLUDED.output_tokens,
			cache_read_tokens = m.cache_read_tokens + EXCLUDED.cache_read_tokens, cache_write_tokens = m.cache_write_tokens + EXCLUDED.cache_write_tokens,
			cost_usd = CASE WHEN EXCLUDED.cost_usd IS NULL THEN m.cost_usd ELSE COALESCE(m.cost_usd, 0) + EXCLUDED.cost_usd END,
			unpriced_tokens = m.unpriced_tokens + EXCLUDED.unpriced_tokens,
			cost_status = CASE WHEN m.calls = 0 THEN EXCLUDED.cost_status
				WHEN 'unknown' IN (m.cost_status, EXCLUDED.cost_status) THEN 'unknown'
				WHEN 'estimated' IN (m.cost_status, EXCLUDED.cost_status) THEN 'estimated' ELSE 'actual' END,
			model = EXCLUDED.model, reserved_usd = 0, reserved_until = NULL, updated_at = EXCLUDED.updated_at`,
		append(s.row(by), status, u.Input, u.Output, u.CacheRead, u.CacheWrite, cost, unpriced)...); err != nil {
		return fmt.Errorf("recording a model call: %w", err)
	}
	return nil
}

// Close gives back what the session still has reserved, also when ctx has ended. It is safe to call more than once.
func (s *Session) Close(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTime)
	defer cancel()
	// A row that only ever held a reservation says nothing about usage.
	if _, err := s.ledger.db.Exec(ctx, `
		WITH unused AS (DELETE FROM model_usage WHERE session_id = $1 AND calls = 0)
		UPDATE model_usage SET reserved_usd = 0, reserved_until = NULL WHERE session_id = $1 AND calls > 0 AND reserved_until IS NOT NULL`, s.id); err != nil {
		return fmt.Errorf("giving back a reservation: %w", err)
	}
	return nil
}
