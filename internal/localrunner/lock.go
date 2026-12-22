package localrunner

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/background"
)

// lockName is hashed into the advisory lock every replica competes for.
const lockName = "local-runner"

var (
	// errPooler is returned when the database is reached through something that shares its connections, where a lock could be held by a connection nobody has.
	errPooler = errors.New("the database is behind a connection pooler, which cannot hold the lock that keeps two local runners from running at once; set database.direct_host to the database itself")
	errHeld   = errors.New("another Marmot holds the lock")
)

// lease is the lock while it is held.
type lease interface {
	// Check fails when the lock may no longer be held.
	Check(ctx context.Context) error
	// Release gives the lock up.
	Release()
}

// locker takes the lock. It returns errHeld when another replica has it and errPooler when it could not be relied on.
type locker interface {
	TryLock(ctx context.Context) (lease, error)
}

// pgLocker holds the lock on a connection of its own, never one from the pool: the lock lives and dies with that connection, so nothing else may close it, reuse it or hand it on.
type pgLocker struct{ dsn string }

func (l pgLocker) TryLock(ctx context.Context) (lease, error) {
	cfg, err := pgx.ParseConfig(l.dsn)
	if err != nil {
		return nil, errors.New("the database settings for the local runner's lock do not parse")
	}
	// Nothing prepared, so a pooler is found out by the checks below rather than by an unrelated error.
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	cfg.RuntimeParams["application_name"] = "marmot-local-runner"
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connecting to the database for the local runner's lock: %w", err)
	}
	pid, err := backendPID(ctx, conn)
	if err != nil {
		closeConn(conn)
		return nil, err
	}
	// If this machine vanishes, Postgres must notice and free the lock without waiting for its usual two hours. Set after connecting because poolers refuse them at the start, and best effort because a socket without TCP has none.
	for _, set := range []string{`SET tcp_keepalives_idle = 2`, `SET tcp_keepalives_interval = 2`, `SET tcp_keepalives_count = 2`, `SET tcp_user_timeout = 5000`} {
		if _, err := conn.Exec(ctx, set); err != nil && conn.IsClosed() {
			return nil, fmt.Errorf("preparing the local runner's lock: %w", err)
		}
	}
	var got bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, background.GenerateLockID(lockName)).Scan(&got); err != nil {
		closeConn(conn)
		return nil, fmt.Errorf("taking the local runner's lock: %w", err)
	}
	if !got {
		closeConn(conn)
		return nil, errHeld
	}
	return &pgLease{conn: conn, pid: pid}, nil
}

// backendPID returns the process serving conn, or errPooler unless it is the same one for each transaction and the one the connection was opened to. Transactions alone do not show a pooler with little to do, which hands the same connection out again; the process named when the connection opened does, since a pooler makes that up.
func backendPID(ctx context.Context, conn *pgx.Conn) (uint32, error) {
	opened := conn.PgConn().PID()
	for range 2 {
		var pid uint32
		if err := conn.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			return 0, fmt.Errorf("checking the connection for the local runner's lock: %w", err)
		}
		if pid != opened {
			return 0, errPooler
		}
	}
	return opened, nil
}

type pgLease struct {
	conn *pgx.Conn
	pid  uint32
}

func (l *pgLease) Check(ctx context.Context) error {
	var pid uint32
	if err := l.conn.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		return err
	}
	if pid != l.pid {
		return errPooler
	}
	return nil
}

// Release closes the connection, which frees the lock.
func (l *pgLease) Release() { closeConn(l.conn) }

func closeConn(conn *pgx.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = conn.Close(ctx)
}
