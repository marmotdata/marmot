package localrunner

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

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
type pgLocker struct {
	dsn string
	// main is Marmot's own pool, which every lock is looked up through. A lock in another database than the one Marmot works in would keep nobody out.
	main *pgxpool.Pool
}

// errOtherDatabase is returned when Marmot's own connections do not see the lock just taken.
var errOtherDatabase = shownError{errors.New("database.direct_host is not the database Marmot uses, so the lock that keeps two local runners from running at once would hold nobody back")}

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
	held := &pgLease{conn: conn, pid: pid, main: l.main, id: background.GenerateLockID(lockName)}
	// A second lock nobody else can have taken, so what Marmot's own connections see is this very connection and not one like it in another database.
	if err = binary.Read(rand.Reader, binary.BigEndian, &held.mark); err == nil {
		_, err = conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, held.mark)
	}
	if err != nil {
		closeConn(conn)
		return nil, fmt.Errorf("marking the local runner's lock: %w", err)
	}
	if err := held.seen(ctx); err != nil {
		closeConn(conn)
		return nil, err
	}
	return held, nil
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
	main *pgxpool.Pool
	id   int64
	mark int64
}

// seen asks through Marmot's own pool whether this lease's connection holds the lock in the database Marmot uses.
func (l *pgLease) seen(ctx context.Context) error {
	var n int
	if err := l.main.QueryRow(ctx, `
		SELECT count(*) FROM pg_locks
		WHERE locktype = 'advisory' AND granted AND pid = $1 AND objsubid = 1
		  AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
		  AND ((classid::bigint << 32) | objid::bigint) IN ($2, $3)`, int64(l.pid), l.id, l.mark).Scan(&n); err != nil {
		return fmt.Errorf("looking up the local runner's lock: %w", err)
	}
	if n != 2 {
		return errOtherDatabase
	}
	return nil
}

func (l *pgLease) Check(ctx context.Context) error {
	var pid uint32
	if err := l.conn.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		return err
	}
	if pid != l.pid {
		return errPooler
	}
	// A lookup that fails stops the runner like a lock that is gone: not knowing is not holding it.
	return l.seen(ctx)
}

// Release closes the connection, which frees the lock.
func (l *pgLease) Release() { closeConn(l.conn) }

func closeConn(conn *pgx.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = conn.Close(ctx)
}
