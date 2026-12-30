package search

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// someone may see everything.
type someone struct{ name string }

func (s someone) ID() string                        { return "u1" }
func (s someone) Type() auth.PrincipalType          { return auth.PrincipalTypeUser }
func (s someone) DisplayName() string               { return s.name }
func (s someone) AuditSubject() string              { return s.name }
func (s someone) Roles() []string                   { return nil }
func (s someone) Permissions() []string             { return nil }
func (s someone) HasPermission(string, string) bool { return true }
func (s someone) IsAdmin() bool                     { return true }
func (s someone) AsUser() *user.User                { return &user.User{Username: s.name} }

// notRead are the tables whose source counted no read of them.
type notRead struct {
	ids   map[string]bool
	err   error
	asked *[]string
	slow  bool
	// breaks has it panic.
	breaks bool
}

func (n notRead) NotRead(ctx context.Context, ids []string) (map[string]bool, error) {
	if n.asked != nil {
		*n.asked = append(*n.asked, ids...)
	}
	if n.breaks {
		panic("the row of Ada")
	}
	if n.slow {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	out := map[string]bool{}
	for _, id := range ids {
		if n.ids[id] {
			out[id] = true
		}
	}
	return out, n.err
}

// orderBench has tables whose ids are asked for by, the newest first.
type orderBench struct {
	*testing.T
	db  *pgxpool.Pool
	age int
}

func newOrderBench(t *testing.T) *orderBench {
	t.Helper()
	return &orderBench{T: t, db: pgtest.TempDB(t)}
}

func (b *orderBench) add(id, name string, tags ...string) {
	b.Helper()
	b.age++
	_, err := b.db.Exec(b.Context(), `INSERT INTO assets (id, name, mrn, type, providers, tags, created_by, updated_at) VALUES ($1, $2, $3, 'Table', '{PostgreSQL}', $4, 'test', $5)`,
		id, name, "mrn://asset/table/postgresql/shop."+id+"."+strings.ToLower(name), append([]string{}, tags...), time.Now().Add(-time.Duration(b.age)*time.Hour))
	require.NoError(b, err)
}

func (b *orderBench) exec(sql string, args ...any) {
	b.Helper()
	_, err := b.db.Exec(b.Context(), sql, args...)
	require.NoError(b, err)
}

func (b *orderBench) search(reads ReadCounts, f Filter) []string {
	b.Helper()
	var options []Option
	// A busy machine may take longer than a search waits
	if n, ok := reads.(notRead); !ok || !n.slow {
		options = append(options, WithOrderTime(time.Minute))
	}
	if reads != nil {
		options = append(options, WithReads(reads))
	}
	resp, err := NewService(NewPostgresRepository(b.db, quietRecorder{}), options...).Search(b.Context(), f)
	require.NoError(b, err)
	var out []string
	for _, r := range resp.Results {
		out = append(out, r.ID)
	}
	return out
}

func asked(q string) Filter { return Filter{Query: q, Viewer: someone{"ana"}} }

func gone(ids ...string) notRead {
	n := notRead{ids: map[string]bool{}}
	for _, id := range ids {
		n.ids[id] = true
	}
	return n
}

func TestTablesOfOneNameGoInThreeSteps(t *testing.T) {
	t.Parallel()
	b := newOrderBench(t)
	b.add("old", "orders", "Deprecated")
	b.add("unread", "orders")
	b.add("x", "orders_daily")
	b.add("one", "orders")
	b.add("unread2", "Orders")
	b.add("two", "orders")
	main := []string{"old", "unread", "one", "unread2", "two", "x"}
	reads := gone("unread", "unread2", "old", "x")
	assert.Equal(t, []string{"one", "two", "unread", "unread2", "old", "x"}, b.search(reads, asked("orders")), "none goes past a table of another name, and in a step they stay as they were")
	assert.Equal(t, []string{"unread", "one", "unread2", "two", "old", "x"}, b.search(gone(), asked("orders")), "what is not known moves nothing")
	assert.Equal(t, []string{"unread", "one", "unread2", "two", "old", "x"}, b.search(nil, asked("orders")))

	visitor, listing, named := asked("orders"), asked(""), asked("orders")
	visitor.Viewer, named.Sort = someone{"anonymous"}, SortUpdated
	assert.Equal(t, main, b.search(reads, visitor), "somebody without an account")
	assert.Equal(t, []string{"old", "unread", "x", "one", "unread2", "two"}, b.search(reads, listing), "a list without words")
	assert.Equal(t, []string{"old", "unread", "x", "one", "unread2", "two"}, b.search(reads, named), "an order somebody asked for")
}

// A page takes one more than it shows to know of another. Nothing may be on two pages or on none.
func TestPagesOfTablesOfOneNameJoinUp(t *testing.T) {
	t.Parallel()
	b := newOrderBench(t)
	all := map[string]bool{}
	for i := range 9 {
		id := fmt.Sprintf("t%d", i)
		b.add(id, "orders")
		all[id] = true
	}
	reads := gone("t0", "t2", "t3", "t5", "t7")
	for _, peek := range []bool{false, true} {
		seen := map[string]bool{}
		for from := 0; from < 9; from += 3 {
			f := asked("orders")
			f.Limit, f.Offset, f.Peek = 3, from, peek
			if peek {
				f.Limit++
			}
			page := b.search(reads, f)
			for _, id := range page[:3] {
				assert.False(t, seen[id], "%s is on two pages", id)
				seen[id] = true
			}
		}
		assert.Equal(t, all, seen, "peek: %t", peek)
	}
}

// Anybody who can log in at a source can have a planted copy look read, so that moves no table people have to do with.
func TestUseMovesNoTableThatPeopleSpeakFor(t *testing.T) {
	t.Parallel()
	for name, claim := range map[string]string{
		"an owner":           `INSERT INTO asset_owners (asset_id, user_id) SELECT 'right', id FROM users LIMIT 1`,
		"a term":             `WITH t AS (INSERT INTO glossary_terms (name, definition) VALUES ('Order', 'One order') RETURNING id) INSERT INTO asset_terms (asset_id, glossary_term_id) SELECT 'right', id FROM t`,
		"a term of a column": `WITH t AS (INSERT INTO glossary_terms (name, definition) VALUES ('Order', 'One order') RETURNING id), f AS (INSERT INTO asset_field_annotations (asset_id, schema_name, field_path) VALUES ('right', 'columns', 'id')) INSERT INTO asset_field_terms (asset_id, schema_name, field_path, glossary_term_id) SELECT 'right', 'columns', 'id', id FROM t`,
		"an entry in force":  `INSERT INTO knowledge_links (entry_id, relation, target_id, kind, state_rank) VALUES ('entry', 'applies_to', 'right', 'fact', 0)`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newOrderBench(t)
			b.add("right", "orders")
			b.add("planted", "orders")
			b.add("entry", "a note")
			require.Equal(t, []string{"planted", "right"}, b.search(gone("right"), asked("orders"))[:2])
			b.exec(claim)
			assert.Equal(t, []string{"right", "planted"}, b.search(gone("right"), asked("orders"))[:2])
		})
	}
	t.Run("an entry nobody confirmed", func(t *testing.T) {
		t.Parallel()
		b := newOrderBench(t)
		b.add("right", "orders")
		b.add("planted", "orders")
		b.add("entry", "a note")
		b.exec(`INSERT INTO knowledge_links (entry_id, relation, target_id, kind, state_rank) VALUES ('entry', 'applies_to', 'right', 'fact', 4)`)
		assert.Equal(t, []string{"planted", "right"}, b.search(gone("right"), asked("orders"))[:2])
	})
}

func TestASearchDoesNotWaitForReads(t *testing.T) {
	t.Parallel()
	b := newOrderBench(t)
	b.add("old", "orders", "deprecated")
	b.add("unread", "orders")
	b.add("one", "orders")
	want := []string{"unread", "one", "old"}
	assert.Equal(t, want, b.search(notRead{ids: map[string]bool{"unread": true}, err: errors.New("gone")}, asked("orders")))
	start := time.Now()
	assert.Equal(t, want, b.search(notRead{slow: true}, asked("orders")))
	assert.Less(t, time.Since(start), 10*time.Second)

	assert.Equal(t, want, b.search(notRead{breaks: true}, asked("orders")))

	var ids []string
	b.search(notRead{asked: &ids}, asked("old"))
	assert.Empty(t, ids, "nothing is asked where no two tables have one name")
}
