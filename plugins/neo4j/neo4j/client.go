package neo4j

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j/db"
)

const systemDatabase = "system"

// connectTimeout is how long a server may take to answer the first time, which the driver itself does not limit. Tests shorten it.
var connectTimeout = 15 * time.Second

// conn is everything the plugin asks of a Neo4j server. Discovery, queries and tools take it rather than the driver, so tests replay recorded rows without a server.
type conn interface {
	// read runs one statement in a read transaction on a database and returns every record as a map.
	read(ctx context.Context, database, cypher string, params map[string]any) ([]map[string]any, error)
	// explain plans a statement without running it, in a read session.
	explain(ctx context.Context, database, cypher string) (*explained, error)
	// stream runs a statement in a read transaction and hands each record to fn until fn returns false. The first call carries the column names.
	stream(ctx context.Context, database, cypher string, params, txMeta map[string]any, fn func(keys []string, values []any) (bool, error)) error
	// write runs one schema statement in a write session, tagged with txMeta.
	write(ctx context.Context, database, cypher string, txMeta map[string]any) error
	// homeDatabase is the database the user lands in when a statement names none.
	homeDatabase(ctx context.Context) (string, error)
	close(ctx context.Context)
}

// explained is what EXPLAIN says about a statement.
type explained struct {
	readOnly bool
	plan     *planNode
}

// planNode is one operator of a query plan, with the Details argument Neo4j 5 gives every operator.
type planNode struct {
	Operator string
	Details  string
	Children []*planNode
}

// boltConn is a conn over the official Go driver.
type boltConn struct {
	driver neo4j.DriverWithContext
	config *Config
}

func dial(ctx context.Context, config *Config) (conn, error) {
	auth := neo4j.BasicAuth(config.Username, config.Password, "")
	if config.Token != "" {
		auth = neo4j.BearerAuth(config.Token)
	}
	driver, err := neo4j.NewDriverWithContext(config.URI, auth, func(c *neo4j.Config) {
		c.UserAgent = "marmot-plugin-neo4j"
	})
	if err != nil {
		return nil, fmt.Errorf("creating the Neo4j driver: %w", err)
	}
	verifyCtx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	if err := driver.VerifyConnectivity(verifyCtx); err != nil {
		_ = driver.Close(ctx)
		return nil, fmt.Errorf("connecting to Neo4j: %w", err)
	}
	return &boltConn{driver: driver, config: config}, nil
}

func (b *boltConn) close(ctx context.Context) { _ = b.driver.Close(ctx) }

func (b *boltConn) session(ctx context.Context, mode neo4j.AccessMode, database string) neo4j.SessionWithContext {
	return b.driver.NewSession(ctx, neo4j.SessionConfig{AccessMode: mode, DatabaseName: database})
}

func (b *boltConn) read(ctx context.Context, database, cypher string, params map[string]any) ([]map[string]any, error) {
	session := b.session(ctx, neo4j.AccessModeRead, database)
	defer session.Close(ctx)
	rows, err := session.ExecuteRead(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		result, err := tx.Run(ctx, cypher, params)
		if err != nil {
			return nil, err
		}
		records, err := result.Collect(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]map[string]any, 0, len(records))
		for _, r := range records {
			out = append(out, r.AsMap())
		}
		return out, nil
	}, neo4j.WithTxTimeout(b.config.timeout()))
	if err != nil {
		return nil, err
	}
	return rows.([]map[string]any), nil
}

func (b *boltConn) explain(ctx context.Context, database, cypher string) (*explained, error) {
	session := b.session(ctx, neo4j.AccessModeRead, database)
	defer session.Close(ctx)
	result, err := session.Run(ctx, "EXPLAIN "+cypher, nil, neo4j.WithTxTimeout(b.config.timeout()))
	if err != nil {
		return nil, err
	}
	summary, err := result.Consume(ctx)
	if err != nil {
		return nil, err
	}
	out := &explained{readOnly: summary.StatementType() == neo4j.StatementTypeReadOnly}
	if p := summary.Plan(); p != nil {
		out.plan = convertPlan(p)
	}
	return out, nil
}

// convertPlan reads the plan out of the driver's own value: compiled as Go 1.18, as its go.mod asks, the driver's Children gives the last child once for every child. Without a plan the statement counts as one that may read anything.
func convertPlan(p neo4j.Plan) *planNode {
	v := reflect.Indirect(reflect.ValueOf(p))
	if v.Kind() != reflect.Struct || v.NumField() == 0 || v.Field(0).Type() != reflect.TypeFor[*db.Plan]() {
		return nil
	}
	return planOf((*db.Plan)(v.Field(0).UnsafePointer()))
}

func planOf(p *db.Plan) *planNode {
	if p == nil {
		return nil
	}
	n := &planNode{Operator: p.Operator}
	n.Details, _ = p.Arguments["Details"].(string)
	for i := range p.Children {
		n.Children = append(n.Children, planOf(&p.Children[i]))
	}
	return n
}

// stream uses an explicit transaction rather than a managed one, which the driver retries: a retry would hand rows already sent to fn a second time.
func (b *boltConn) stream(ctx context.Context, database, cypher string, params, txMeta map[string]any, fn func(keys []string, values []any) (bool, error)) error {
	session := b.session(ctx, neo4j.AccessModeRead, database)
	defer session.Close(ctx)
	tx, err := session.BeginTransaction(ctx, neo4j.WithTxTimeout(b.config.timeout()), neo4j.WithTxMetadata(txMeta))
	if err != nil {
		return err
	}
	// The transaction only ever reads, so it is rolled back rather than committed.
	defer func() { _ = tx.Rollback(ctx) }()
	result, err := tx.Run(ctx, cypher, params)
	if err != nil {
		return err
	}
	keys, err := result.Keys()
	if err != nil {
		return err
	}
	for result.Next(ctx) {
		more, err := fn(keys, result.Record().Values)
		if err != nil {
			return err
		}
		if !more {
			return nil
		}
	}
	if err := result.Err(); err != nil {
		return err
	}
	// A result with no rows still tells the caller its columns.
	_, err = fn(keys, nil)
	return err
}

func (b *boltConn) write(ctx context.Context, database, cypher string, txMeta map[string]any) error {
	session := b.session(ctx, neo4j.AccessModeWrite, database)
	defer session.Close(ctx)
	result, err := session.Run(ctx, cypher, nil, neo4j.WithTxTimeout(b.config.timeout()), neo4j.WithTxMetadata(txMeta))
	if err != nil {
		return err
	}
	_, err = result.Consume(ctx)
	return err
}

func (b *boltConn) homeDatabase(ctx context.Context) (string, error) {
	rows, err := b.read(ctx, "", "CALL db.info() YIELD name RETURN name", nil)
	if err != nil {
		return "", fmt.Errorf("finding the home database: %w", err)
	}
	if len(rows) == 0 {
		return "", errors.New("finding the home database: the server named none")
	}
	return text(rows[0], "name"), nil
}

// Neo4j hands back int64, float64, bool, string, lists as []any and nil for a missing property, so rows are read through these helpers rather than type asserted at each call site.

func text(row map[string]any, key string) string {
	s, _ := row[key].(string)
	return s
}

func flag(row map[string]any, key string) bool {
	b, _ := row[key].(bool)
	return b
}

func texts(row map[string]any, key string) []string {
	list, _ := row[key].([]any)
	out := make([]string, 0, len(list))
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
