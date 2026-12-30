package lineage

import (
	"context"
	"sort"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shop is a catalog where payment is split by month, its keys are on its partitions only, a job writes one of them, a view reads another and the last is partitioned again.
type shop struct {
	t    *testing.T
	pool *pgxpool.Pool
	svc  Service
}

func newShop(t *testing.T) *shop {
	pool := pgtest.TempDB(t)
	s := &shop{t: t, pool: pool, svc: NewService(NewPostgresRepository(pool), nil)}
	for _, name := range []string{"customer", "rental", "payment", "p1", "p2", "p3", "p3a", "p3b", "orders", "orders_copy"} {
		metadata := `{}`
		if name == "payment" || name == "p3" {
			metadata = `{"partition_key": "RANGE (payment_date)"}`
		}
		s.asset(name, "Table", metadata)
	}
	s.asset("shop", "Database", `{}`)
	s.asset("january", "View", `{}`)
	s.asset("sales", "View", `{}`)
	s.asset("load", "Job", `{}`)
	for _, table := range []string{"customer", "rental", "payment", "p1", "p2", "p3", "p3a", "p3b"} {
		s.link("shop", table, "CONTAINS")
	}
	for _, p := range []string{"p1", "p2", "p3"} {
		s.link("payment", p, "CONTAINS")
	}
	s.link("p3", "p3a", "CONTAINS")
	s.link("p3", "p3b", "CONTAINS")
	for _, p := range []string{"p1", "p2", "p3a", "p3b"} {
		s.link(p, "customer", "FOREIGN_KEY")
		s.link(p, "rental", "FOREIGN_KEY")
	}
	s.link("rental", "customer", "FOREIGN_KEY")
	s.link("payment", "sales", "VIEW_OF")
	s.link("p1", "january", "VIEW_OF")
	s.link("load", "p2", "FEEDS")
	// Tables that say nothing of being partitioned stay two tables, whatever contains what.
	s.link("orders", "orders_copy", "CONTAINS")
	s.link("orders_copy", "rental", "FOREIGN_KEY")
	return s
}

func shopMRN(name string) string { return "mrn://asset/table/postgresql/shop." + name }

func (s *shop) asset(name, kind, metadata string) {
	s.t.Helper()
	_, err := s.pool.Exec(context.Background(), `INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by) VALUES ($1::text, $1::text, $2, $3, '{PostgreSQL}', $4, 'test')`, name, shopMRN(name), kind, metadata)
	require.NoError(s.t, err)
}

func (s *shop) link(from, to, kind string) {
	s.t.Helper()
	_, err := s.svc.CreateDirectLineage(context.Background(), shopMRN(from), shopMRN(to), kind, "")
	require.NoError(s.t, err)
}

// around returns the depth of every asset near one and its links as "from KIND to".
func (s *shop) around(name string, depth int, direction string) (map[string]int, []string, *LineageResponse) {
	s.t.Helper()
	resp, err := s.svc.GetAssetLineage(context.Background(), name, depth, direction)
	require.NoError(s.t, err)
	names, nodes := map[string]string{}, map[string]int{}
	for _, n := range resp.Nodes {
		names[n.ID] = *n.Asset.Name
		_, twice := nodes[*n.Asset.Name]
		assert.False(s.t, twice, "%s is there twice", *n.Asset.Name)
		nodes[*n.Asset.Name] = n.Depth
	}
	var links []string
	for _, e := range resp.Edges {
		require.Contains(s.t, names, e.Source)
		require.Contains(s.t, names, e.Target)
		links = append(links, names[e.Source]+" "+e.Type+" "+names[e.Target])
	}
	sort.Strings(links)
	return nodes, links, resp
}

func TestAPartitionedTableIsOneNeighbour(t *testing.T) {
	s := newShop(t)
	nodes, links, resp := s.around("customer", 1, "both")
	assert.Equal(t, map[string]int{"customer": 0, "payment": -1, "rental": -1, "shop": -1}, nodes)
	assert.Equal(t, []string{
		"payment FOREIGN_KEY customer", "payment FOREIGN_KEY rental", "rental FOREIGN_KEY customer",
		"shop CONTAINS customer", "shop CONTAINS payment", "shop CONTAINS rental",
	}, links)
	for _, n := range resp.Nodes {
		want := 0
		if *n.Asset.Name == "payment" {
			want = 3
		}
		assert.Equal(t, want, n.Partitions, *n.Asset.Name)
	}
}

func TestLinksOfAPartitionLeadOnThroughItsTable(t *testing.T) {
	s := newShop(t)
	nodes, _, _ := s.around("load", 5, "downstream")
	assert.Equal(t, map[string]int{"load": 0, "payment": 1, "sales": 2, "january": 2, "customer": 2, "rental": 2}, nodes, "what is written to one partition is in the table")
	nodes, links, _ := s.around("january", 2, "upstream")
	assert.Equal(t, map[string]int{"january": 0, "payment": -1, "load": -2, "shop": -2}, nodes)
	assert.Equal(t, []string{"load FEEDS payment", "payment VIEW_OF january", "shop CONTAINS payment"}, links)
}

func TestAPartitionedTableListsItsOwnPartitions(t *testing.T) {
	s := newShop(t)
	nodes, links, _ := s.around("payment", 1, "both")
	assert.Equal(t, map[string]int{"payment": 0, "load": -1, "shop": -1, "customer": 1, "rental": 1, "sales": 1, "january": 1, "p1": 1, "p2": 1, "p3": 1}, nodes)
	assert.Contains(t, links, "payment CONTAINS p3")
	assert.Contains(t, links, "payment FOREIGN_KEY customer")
	assert.NotContains(t, links, "p1 FOREIGN_KEY customer")
	assert.NotContains(t, links, "shop CONTAINS p1")
	nodes, _, _ = s.around("payment", 1, "upstream")
	assert.Equal(t, map[string]int{"payment": 0, "load": -1, "shop": -1}, nodes)
}

func TestAPartitionKeepsItsOwnLineageAndNamesItsTable(t *testing.T) {
	s := newShop(t)
	nodes, links, _ := s.around("p1", 1, "both")
	assert.Equal(t, map[string]int{"p1": 0, "payment": -1, "shop": -1, "customer": 1, "rental": 1, "january": 1}, nodes)
	assert.Contains(t, links, "payment CONTAINS p1")
	assert.Contains(t, links, "p1 VIEW_OF january")

	nodes, links, _ = s.around("p3", 1, "both")
	assert.Equal(t, map[string]int{"p3": 0, "payment": -1, "shop": -1, "p3a": 1, "p3b": 1, "customer": 1, "rental": 1}, nodes, "a partition that is partitioned again")
	assert.Contains(t, links, "p3 FOREIGN_KEY customer")
	assert.Contains(t, links, "payment CONTAINS p3")
}

func TestATableThatIsNotPartitionedFoldsNothing(t *testing.T) {
	s := newShop(t)
	nodes, _, _ := s.around("rental", 1, "upstream")
	assert.Contains(t, nodes, "orders_copy")
}

func TestStoredLinksOfPartitionsStay(t *testing.T) {
	s := newShop(t)
	edge, err := s.svc.FindEdge(context.Background(), shopMRN("p1"), shopMRN("customer"), "foreign_key")
	require.NoError(t, err)
	require.NotNil(t, edge)
	assert.Equal(t, shopMRN("p1"), edge.Source)
	edge, err = s.svc.FindEdge(context.Background(), shopMRN("payment"), shopMRN("customer"), "FOREIGN_KEY")
	require.NoError(t, err)
	assert.Nil(t, edge, "only its partitions declare it")
}

func TestTablesOfPartitions(t *testing.T) {
	s := newShop(t)
	found, err := TablesOfPartitions(context.Background(), s.pool, []string{shopMRN("p1"), shopMRN("p3a"), shopMRN("customer"), shopMRN("payment"), shopMRN("nowhere")})
	require.NoError(t, err)
	assert.Equal(t, []PartitionedTable{{MRN: shopMRN("payment"), Partitions: []string{shopMRN("p1"), shopMRN("p3a")}, Total: 5}}, found)
}

// Two jobs that each fill another partition from the same table both stay visible, with the columns they write.
func TestJobsAndColumnsOfPartitionsAreNotDropped(t *testing.T) {
	s := newShop(t)
	ctx := context.Background()
	s.asset("load_b", "Job", `{}`)
	for partition, load := range map[string][2]string{"p1": {"load", "amount"}, "p2": {"load_b", "rental_id"}} {
		_, err := s.svc.CreateDeclaredLineage(ctx, shopMRN("orders"), shopMRN(partition), "FEEDS", shopMRN(load[0]), "etl", []ColumnEdge{{ToColumn: load[1], FromColumns: []string{load[1]}}})
		require.NoError(t, err)
	}
	_, _, resp := s.around("orders", 1, "downstream")
	jobs, columns := map[string]bool{}, map[string]bool{}
	for _, e := range resp.Edges {
		if e.Type == "FEEDS" {
			jobs[e.JobMRN] = true
			for _, c := range e.ColumnLineage {
				columns[c.ToColumn] = true
			}
		}
	}
	assert.Equal(t, map[string]bool{shopMRN("load"): true, shopMRN("load_b"): true}, jobs)
	assert.Equal(t, map[string]bool{"amount": true, "rental_id": true}, columns)
}

func TestALinkOfPartitionsSaysHowManyAndWhichWhenItIsOne(t *testing.T) {
	s := newShop(t)
	for near, want := range map[string]struct {
		partition string
		links     int
	}{"january": {shopMRN("p1"), 1}, "customer": {"", 4}, "sales": {"", 0}} {
		_, _, resp := s.around(near, 1, "upstream")
		found := false
		for _, e := range resp.Edges {
			if e.Source == shopMRN("payment") && e.Target == shopMRN(near) {
				found = true
				assert.Equal(t, want.partition, e.Partition, near)
				assert.Equal(t, want.links, e.PartitionLinks, near)
				assert.Equal(t, want.links, e.LinkedPartitions, near)
			}
		}
		for _, n := range resp.Nodes {
			if n.ID == shopMRN("payment") {
				assert.Equal(t, 3, n.Partitions)
				assert.Equal(t, 4, n.LowestPartitions, "p1, p2, p3a and p3b")
			}
		}
		assert.True(t, found, near)
	}
}

func TestALinkOfAPartitionThatIsPartitionedAgainCountsWhatIsInIt(t *testing.T) {
	s := newShop(t)
	ctx := context.Background()
	for report, from := range map[string][]string{"p3_and_p1": {"p3", "p1"}, "p3_alone": {"p3"}, "p3_and_in_it": {"p3", "p3a"}, "all": {"p1", "p2", "p3"}, "table_and_p1": {"payment", "p1"}} {
		s.asset(report, "View", `{}`)
		for _, p := range from {
			s.link(p, report, "VIEW_OF")
		}
	}
	s.asset("two_jobs", "View", `{}`)
	for job, p := range map[string]string{"load": "p3", "load_b": "p1"} {
		if job != "load" {
			s.asset(job, "Job", `{}`)
		}
		_, err := s.svc.CreateDeclaredLineage(ctx, shopMRN(p), shopMRN("two_jobs"), "FEEDS", shopMRN(job), "etl", nil)
		require.NoError(t, err)
	}
	named := map[string][]string{
		"p3_and_p1": {shopMRN("p1"), shopMRN("p3")}, "p3_alone": {shopMRN("p3")}, "p3_and_in_it": {shopMRN("p3")}, "two_jobs": {shopMRN("p1"), shopMRN("p3")},
	}
	for report, want := range map[string]int{"p3_and_p1": 3, "p3_alone": 2, "p3_and_in_it": 2, "all": 4, "table_and_p1": 0, "two_jobs": 3} {
		_, _, resp := s.around(report, 1, "upstream")
		found := 0
		for _, e := range resp.Edges {
			if e.Source == shopMRN("payment") && e.Target == shopMRN(report) {
				found++
				assert.Equal(t, want, e.LinkedPartitions, report)
				assert.Equal(t, named[report], e.LinkedPartitionMRNs, report)
			}
		}
		assert.NotZero(t, found, report)
	}
}
