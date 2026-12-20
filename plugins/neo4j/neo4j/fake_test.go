package neo4j

import (
	"context"
	"fmt"
	"strings"
	"sync"
)

// fakeConn answers statements from canned rows keyed by database and the statement's first line, and records every write.
type fakeConn struct {
	mu      sync.Mutex
	rows    map[string][]map[string]any
	fail    map[string]error
	plan    *explained
	home    string
	writes  []string
	metas   []map[string]any
	streams []string
	// onWrite lets a test change the canned rows when a write lands.
	onWrite func(f *fakeConn, cypher string)
}

func newFake() *fakeConn {
	return &fakeConn{rows: map[string][]map[string]any{}, fail: map[string]error{}, home: "neo4j"}
}

func key(database, cypher string) string {
	return database + "|" + strings.SplitN(cypher, "\n", 2)[0]
}

func (f *fakeConn) set(database, cypher string, rows ...map[string]any) {
	if rows == nil {
		rows = []map[string]any{}
	}
	f.rows[key(database, cypher)] = rows
}

func (f *fakeConn) read(_ context.Context, database, cypher string, _ map[string]any) ([]map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail[key(database, cypher)]; err != nil {
		return nil, err
	}
	rows, ok := f.rows[key(database, cypher)]
	if !ok {
		return nil, fmt.Errorf("fake: no rows for %q on %q", strings.SplitN(cypher, "\n", 2)[0], database)
	}
	return rows, nil
}

func (f *fakeConn) explain(_ context.Context, _, _ string) (*explained, error) {
	if f.plan == nil {
		return &explained{readOnly: true, plan: &planNode{Operator: "ProduceResults@neo4j"}}, nil
	}
	return f.plan, nil
}

func (f *fakeConn) stream(_ context.Context, database, cypher string, _, meta map[string]any, fn func([]string, []any) (bool, error)) error {
	f.mu.Lock()
	f.streams = append(f.streams, database+"|"+cypher)
	f.metas = append(f.metas, meta)
	rows := f.rows[key(database, cypher)]
	f.mu.Unlock()
	var keys []string
	if len(rows) > 0 {
		for k := range rows[0] {
			keys = append(keys, k)
		}
	}
	for _, r := range rows {
		values := make([]any, len(keys))
		for i, k := range keys {
			values[i] = r[k]
		}
		more, err := fn(keys, values)
		if err != nil || !more {
			return err
		}
	}
	_, err := fn(keys, nil)
	return err
}

func (f *fakeConn) write(_ context.Context, database, cypher string, meta map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, database+"|"+cypher)
	f.metas = append(f.metas, meta)
	if f.onWrite != nil {
		f.onWrite(f, cypher)
	}
	return nil
}

func (f *fakeConn) homeDatabase(context.Context) (string, error) { return f.home, nil }

func (f *fakeConn) close(context.Context) {}

func sourceWith(f *fakeConn) *Source {
	return &Source{connect: func(context.Context, *Config) (conn, error) { return f, nil }}
}

func list(s ...string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}
