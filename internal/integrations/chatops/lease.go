package chatops

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/fault"
)

const (
	// leaseFor is how long a replica may listen without extending its lease.
	leaseFor = 45 * time.Second
	// leaseExtend is how often the holder extends it.
	leaseExtend = 10 * time.Second
	// leaseGrace is how long before the lease lapses the holder stops, so that its connections are closed before another replica may open its own.
	leaseGrace = 15 * time.Second
	// leaseTry is how often a replica without the lease tries for it.
	leaseTry = 10 * time.Second
)

// lease is the right to listen to the bots, held by one replica at a time as the one row of chat_listener. The database's clock decides when it may be taken, and the holder gives it up by its own clock counted from before it asked, so the two never overlap however slow the answer or whatever became of the connection.
type lease struct {
	db     *pgxpool.Pool
	holder string
	length time.Duration
	grace  time.Duration
}

func newLease(db *pgxpool.Pool) *lease {
	return &lease{db: db, holder: uuid.NewString(), length: leaseFor, grace: leaseGrace}
}

// held is when a lease must be given up. It is kept on the wall clock as well as the steady one, because the steady one stands still while a machine sleeps.
type held struct{ until time.Time }

func (h held) lapsed(now time.Time) bool {
	return !now.Before(h.until) || !now.Round(0).Before(h.until.Round(0))
}

// take takes the lease when nobody holds it, or extends it. It returns false when another replica has it. connected are the connections listened to now, for other replicas to show.
func (l *lease) take(ctx context.Context, connected []string) (until held, mine bool, err error) {
	defer fault.Caught(nil, "Taking the lease to listen to chat failed", func() { mine, err = false, fault.Err })
	asked := time.Now()
	if connected == nil {
		connected = []string{}
	}
	tag, err := l.db.Exec(ctx, `
		INSERT INTO chat_listener (holder, connected, expires_at) VALUES ($1, $2, NOW() + make_interval(secs => $3))
		ON CONFLICT (id) DO UPDATE SET holder = EXCLUDED.holder, connected = EXCLUDED.connected, expires_at = EXCLUDED.expires_at
		 WHERE chat_listener.holder = EXCLUDED.holder OR chat_listener.expires_at <= NOW()`,
		l.holder, connected, l.length.Seconds())
	if err != nil {
		return held{}, false, fmt.Errorf("taking the chat listener's lease: %w", err)
	}
	return held{until: asked.Add(l.length - l.grace)}, tag.RowsAffected() == 1, nil
}

// giveUp lets another replica take the lease at once. Call it only when nothing listens any more.
func (l *lease) giveUp(ctx context.Context) error {
	if _, err := l.db.Exec(ctx, `UPDATE chat_listener SET expires_at = NOW(), connected = '{}' WHERE holder = $1`, l.holder); err != nil {
		return fmt.Errorf("giving up the chat listener's lease: %w", err)
	}
	return nil
}

// listening returns the connections some replica listens to now.
func (l *lease) listening(ctx context.Context) ([]string, error) {
	out := []string{}
	rows, err := l.db.Query(ctx, `SELECT unnest(connected) FROM chat_listener WHERE expires_at > NOW()`)
	if err != nil {
		return nil, fmt.Errorf("reading which chats are listened to: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("reading which chats are listened to: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
