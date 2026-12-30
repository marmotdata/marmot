package joinfinder

import (
	"context"
	"fmt"
	"runtime"
	"runtime/debug"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// uncounted is a source that has no answer to anything.
type uncounted struct{}

func (uncounted) Hold(context.Context, *Table, []string) (int64, []Held, error) {
	return 0, nil, ErrMayNot
}

func (uncounted) Match(context.Context, Join, Compare) (Match, error) { return Match{}, ErrMayNot }

// peak runs something and gives the most memory it held beside what there was before.
func peak(do func()) uint64 {
	defer debug.SetGCPercent(debug.SetGCPercent(20))
	var m runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m)
	before := m.HeapAlloc
	var most atomic.Uint64
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				most.Store(max(most.Load(), m.HeapAlloc))
			}
		}
	}()
	do()
	close(stop)
	<-stopped
	return most.Load() - min(most.Load(), before)
}

// The most that is looked through at once is 5,000 tables with 500,000 columns, see tablefacts.
func TestTheLargestSourcesTakeSoMuchMemoryAndTime(t *testing.T) {
	const tables = 5000
	alphabet := func(n int) string { return letters(n) + "q" }
	for what, table := range map[string]func(i int) *Table{
		"tables of one name in schemas of their own and columns that end in it": func(i int) *Table {
			t := &Table{Schema: "s" + alphabet(i), Name: "parts", Key: []string{"id"}, Columns: []Column{{Name: "id", Type: "bigint"}}}
			for c := range 20 {
				t.Columns = append(t.Columns, Column{Name: alphabet(i*20+c) + "_part_id", Type: "bigint"})
			}
			return t
		},
		"200 columns with names of their own": func(i int) *Table {
			if i >= 2500 {
				return nil
			}
			t := &Table{Schema: "public", Name: "thing" + alphabet(i), Key: []string{"id"}, Columns: []Column{{Name: "id", Type: "bigint"}}}
			for c := range 199 {
				t.Columns = append(t.Columns, Column{Name: fmt.Sprintf("thing%s_%s_id", alphabet((i+c*31)%2500), alphabet(c)), Type: "bigint"})
			}
			return t
		},
		"200 columns and tables of one name": func(i int) *Table {
			if i >= 2500 {
				return nil
			}
			t := &Table{Schema: "s" + alphabet(i), Name: "parts", Key: []string{"id"}, Columns: []Column{{Name: "id", Type: "uuid"}}}
			for c := range 199 {
				t.Columns = append(t.Columns, Column{Name: alphabet(i*200+c) + "_part_id", Type: "uuid"})
			}
			return t
		},
		"names that begin alike": func(i int) *Table {
			t := &Table{Schema: "public", Name: "customer_order_item_" + alphabet(i), Key: []string{"id"}, Columns: []Column{{Name: "id", Type: "bigint"}}}
			for c := range 20 {
				t.Columns = append(t.Columns, Column{Name: "cust_ord_" + alphabet(i + c)[:2] + "_id", Type: "bigint"})
			}
			return t
		},
	} {
		t.Run(what, func(t *testing.T) {
			var all []*Table
			for i := range tables {
				if one := table(i); one != nil {
					all = append(all, one)
				}
			}
			const limit = 5 * time.Second
			ctx, cancel := context.WithTimeout(context.Background(), limit)
			defer cancel()
			start := time.Now()
			most := peak(func() {
				Find(ctx, all, uncounted{}, Limits{Line: &diary{last: map[string]int{}, errs: map[string]error{}}})
			})
			took := time.Since(start)
			t.Logf("%d MB, %s", most>>20, took)
			require.Less(t, most, uint64(300<<20))
			require.Less(t, took, limit+10*time.Second, "it ends soon after the context does")
		})
	}
}

func TestPreparingEndsWithTheContext(t *testing.T) {
	m := &memory{}
	m.add("customers", "id", "id bigint", sparse)
	m.add("orders", "", "customer_id bigint", sparse)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := &finder{tables: []*table{read(m.tables[0]), read(m.tables[1])}, named: map[string][]hit{}}
	f.setUp(ctx)
	require.Empty(t, f.inLine(ctx))
}
