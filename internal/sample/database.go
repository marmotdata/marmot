package sample

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/marmotdata/marmot/internal/crypto"
)

// madeByMarmot is the comment on the sample's role, without which neither the role nor the database of its name is ever touched.
const madeByMarmot = "Made by Marmot for its sample company"

var (
	// errShared is a sample server that is also Marmot's own. One read can use up a Postgres server's locks or memory and stop everything else on it, whatever its role may do, so the two never share one.
	errShared = errors.New("the sample needs a Postgres server of its own, and this one holds Marmot's database")
	// errTaken is a server where the names the sample needs belong to something else.
	errTaken = errors.New("the sample's Postgres server already has a database or a role of the same name that Marmot did not make")
)

// Server is the Postgres server that holds the sample's database and nothing else. User is its superuser.
type Server struct {
	Host     string
	Port     int
	User     string
	Password string

	// name is the sample's database, and with _reader after it the role that may only read it.
	name string
	// shares is set by tests, which have one server for everything.
	shares bool
}

func (s Server) database() string {
	if s.name != "" {
		return s.name
	}
	return "tinderlight"
}

func (s Server) reader() string { return s.database() + "_reader" }

func (s Server) address() string {
	return strings.ToLower(net.JoinHostPort(s.Host, strconv.Itoa(s.Port)))
}

func (s Server) connect(ctx context.Context, database string) (*pgx.Conn, error) {
	u := url.URL{Scheme: "postgres", User: url.UserPassword(s.User, s.Password), Host: net.JoinHostPort(s.Host, strconv.Itoa(s.Port)), Path: "/" + database, RawQuery: "sslmode=disable&connect_timeout=5"}
	cfg, err := pgx.ParseConfig(u.String())
	if err != nil {
		return nil, errors.New("the address of the sample's Postgres server is not valid")
	}
	// A statement that fails is not written to the server's log, since one of them holds the reader's password.
	cfg.RuntimeParams["log_min_error_statement"] = "panic"
	cfg.RuntimeParams["log_statement"] = "none"
	return pgx.ConnectConfig(ctx, cfg)
}

// make creates the database, fills it with six weeks that end the day before day, and returns the password of the role that can read it. What an earlier attempt left is replaced. marmot is a connection to Marmot's own database.
func (s Server) make(ctx context.Context, marmot rower, day time.Time) (password string, err error) {
	admin, err := s.connect(ctx, "postgres")
	if err != nil {
		return "", err
	}
	defer closeConn(admin)
	if err := s.isApart(ctx, marmot, admin); err != nil {
		return "", err
	}
	if err := s.drop(ctx, admin); err != nil {
		return "", err
	}
	secret, err := crypto.GenerateKey()
	if err != nil {
		return "", err
	}
	password = hex.EncodeToString(secret)
	db, role := pgx.Identifier{s.database()}.Sanitize(), pgx.Identifier{s.reader()}.Sanitize()
	defer func() {
		if err != nil {
			undo, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			err = errors.Join(err, s.Drop(undo))
		}
	}()
	// The role comes first and with its comment, so whatever stops this half way, the next attempt knows that both are Marmot's.
	err = pgx.BeginFunc(ctx, admin, func(tx pgx.Tx) error {
		return each(ctx, tx,
			"CREATE ROLE "+role+" LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS CONNECTION LIMIT 20 PASSWORD '"+password+"'",
			"COMMENT ON ROLE "+role+" IS '"+madeByMarmot+"'",
			"ALTER ROLE "+role+" SET default_transaction_read_only = on",
			"ALTER ROLE "+role+" SET temp_file_limit = '256MB'",
			"ALTER ROLE "+role+" SET statement_timeout = '60s'",
		)
	})
	if err != nil {
		return "", err
	}
	if err := each(ctx, admin,
		"CREATE DATABASE "+db,
		"REVOKE ALL ON DATABASE "+db+" FROM PUBLIC",
		"GRANT CONNECT ON DATABASE "+db+" TO "+role,
	); err != nil {
		return "", err
	}
	if !s.shares {
		// The plugin signs in to postgres first to list the databases, so there the role keeps CONNECT and nothing else.
		if err := each(ctx, admin, "REVOKE TEMPORARY ON DATABASE postgres FROM PUBLIC", "REVOKE ALL ON DATABASE template1 FROM PUBLIC"); err != nil {
			return "", err
		}
	}
	conn, err := s.connect(ctx, s.database())
	if err != nil {
		return "", err
	}
	defer closeConn(conn)
	if err := fill(ctx, conn, day); err != nil {
		return "", err
	}
	return password, each(ctx, conn,
		"REVOKE ALL ON SCHEMA public FROM PUBLIC",
		"GRANT USAGE ON SCHEMA public TO "+role,
		"GRANT SELECT ON ALL TABLES IN SCHEMA public TO "+role,
		// Anyone may make large objects, which would fill the disk.
		`DO $$ DECLARE f regprocedure; BEGIN
			FOR f IN SELECT oid FROM pg_proc WHERE pronamespace = 'pg_catalog'::regnamespace AND (proname LIKE 'lo\_%' OR proname IN ('loread', 'lowrite')) LOOP
				EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC', f);
			END LOOP;
		END $$`,
	)
}

// Drop removes the database and the role. It does nothing when they are not there.
func (s Server) Drop(ctx context.Context) error {
	admin, err := s.connect(ctx, "postgres")
	if err != nil {
		return err
	}
	defer closeConn(admin)
	return s.drop(ctx, admin)
}

func (s Server) drop(ctx context.Context, admin *pgx.Conn) error {
	var role, ours, db bool
	if err := admin.QueryRow(ctx, `SELECT r.oid IS NOT NULL, coalesce(shobj_description(r.oid, 'pg_authid') = $2, false), EXISTS (SELECT 1 FROM pg_database WHERE datname = $3)
		FROM (SELECT 1) one LEFT JOIN pg_roles r ON r.rolname = $1`, s.reader(), madeByMarmot, s.database()).Scan(&role, &ours, &db); err != nil {
		return err
	}
	if !role && !db {
		return nil
	}
	if !ours {
		return errTaken
	}
	return each(ctx, admin,
		"DROP DATABASE IF EXISTS "+pgx.Identifier{s.database()}.Sanitize()+" WITH (FORCE)",
		"DROP ROLE "+pgx.Identifier{s.reader()}.Sanitize(),
	)
}

// isApart returns errShared when the server also holds Marmot's database, whatever address each is reached at.
func (s Server) isApart(ctx context.Context, marmot rower, admin *pgx.Conn) error {
	if s.shares {
		return nil
	}
	const id = "SELECT system_identifier::text FROM pg_control_system()"
	var here, there string
	if err := admin.QueryRow(ctx, id).Scan(&there); err != nil {
		return err
	}
	if err := marmot.QueryRow(ctx, id).Scan(&here); err != nil {
		return fmt.Errorf("checking that the sample's server is not Marmot's own: %w", err)
	}
	if here == there {
		return errShared
	}
	return nil
}

type rower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// each runs the statements in turn and stops at the first that fails.
func each(ctx context.Context, on interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}, statements ...string) error {
	for _, s := range statements {
		if _, err := on.Exec(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

func closeConn(c *pgx.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = c.Close(ctx)
}
