package assetlinks

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const hub = "big.example.com:443"

func (f fixture) number(sql string) (n int) {
	require.NoError(f.t, f.db.QueryRow(context.Background(), sql).Scan(&n))
	return n
}

func (f fixture) charts(n int, writers ...string) {
	f.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT 'c' || g, 'c' || g, 'mrn://asset/chart/grafana/c' || g, 'Chart', '{Grafana}', 't' FROM generate_series(1, $1::int) g`, n)
	for _, w := range writers {
		f.exec(`INSERT INTO asset_contributions (asset_id, writer, role) SELECT 'c' || g, $2::text, 'native' FROM generate_series(1, $1::int) g`, n, writerOf(w))
		f.exec(`INSERT INTO asset_identifiers (asset_id, writer, relation, evidence, kind, value, standing) SELECT 'c' || g, $2::text, 'served_by', 'address', 'host', '`+hub+`', 1 FROM generate_series(1, $1::int) g`, n, writerOf(w))
	}
}

// Another Loki answers to what very many charts name, so none of their links holds, while somebody sends one more pointer at it between any two steps.
func TestAStreamOfPointersHoldsNothingBack(t *testing.T) {
	t.Parallel()
	const n = pointersEach*changesAtOnce*2 + 5000
	ctx := context.Background()
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{hub}, ""))
	f.charts(n, "one")
	require.NoError(t, f.Join(ctx))
	require.Equal(t, n, f.number(`SELECT count(*) FROM asset_links`))
	last := "c" + strconv.Itoa(n)

	_, err := f.Record(ctx, Run{Writer: writerOf("lab"), Standing: RanHere, Here: true, Assets: []Said{f.asset("lab-loki", "lab", []string{hub}, "")}})
	require.NoError(t, err)
	for i := range 12 {
		_, _, err := f.joinSome(ctx, changesAtOnce)
		require.NoError(t, err)
		of := f.of(reader, last)
		t.Logf("step %d: %d links left, the last chart is told to be served by %v, the hub serves %d (more %v)", i+1, f.number(`SELECT count(*) FROM asset_links`), ends(of), f.of(reader, "loki").Total, f.of(reader, "loki").More)
		id := fmt.Sprintf("m%d", i)
		said := f.asset(id, id, nil, "")
		said.PointsAt = []pluginsdk.Pointer{host(t, hub).As(pluginsdk.RelationServedBy, pluginsdk.EvidenceAddress)}
		f.exec(`UPDATE asset_contributions SET writer = $2 WHERE asset_id = $1`, id, "run:"+id+"/test#user:mallory")
		_, err = f.Record(ctx, Run{Writer: "run:" + id + "/test#user:mallory", Standing: Pushed, Assets: []Said{said}})
		require.NoError(t, err)
	}
	assert.Zero(t, f.number(`SELECT count(*) FROM asset_links`), "links that don't hold are still told as facts")
	require.NoError(t, f.Join(ctx))
	assert.Zero(t, f.number(`SELECT count(*) FROM asset_links`))
	assert.Zero(t, f.number(`SELECT count(*) FROM asset_identifier_changes`))
}

// How long links that don't hold any more are told when 200,000 name one address.
func TestHowLongALinkOutlivesItsReason(t *testing.T) {
	if os.Getenv("MANY") == "" {
		t.Skip("slow")
	}
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{hub}, ""))
	at := time.Now()
	f.charts(100000, "one", "two")
	t.Logf("written in %v", time.Since(at))
	at = time.Now()
	require.NoError(t, f.Join(context.Background()))
	t.Logf("%d links in %v", f.number(`SELECT count(*) FROM asset_links`), time.Since(at))
	at = time.Now()
	of := f.of(manager, "loki")
	t.Logf("page %v total %d %v", time.Since(at), of.Total, of.More)
	at = time.Now()
	f.record("lab", RanHere, nil, f.asset("lab-loki", "lab", []string{hub}, ""))
	t.Logf("%d links left after %v", f.number(`SELECT count(*) FROM asset_links`), time.Since(at))
}

// One Grafana that two pipelines read: the page keys what isn't linked by its identifier.
func TestADoubtIsToldOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.record("a", RanHere, nil, f.asset("one", "a", []string{hub}, ""))
	f.record("b", RanHere, nil, f.asset("two", "b", []string{hub}, ""))
	f.record("g1", RanHere, nil, f.asset("ds", "g1", nil, "", hub))
	f.record("g2", RanHere, nil, f.asset("ds", "g2", nil, "", hub))
	assert.Len(t, f.of(manager, "ds").Doubts, 1)
}

// What somebody takes back goes from every one of them, however often another names the same address meanwhile.
func TestATakeBackReachesTheLast(t *testing.T) {
	t.Parallel()
	const n = pointersEach*changesAtOnce*2 + 5000
	ctx := context.Background()
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{lokiName}, homeCluster))
	f.charts(n, "grafana")
	f.exec(`UPDATE asset_identifiers SET value = '` + lokiName + `', unplaced = true WHERE relation <> ''`)
	require.NoError(t, f.Join(ctx))
	require.NoError(t, f.SayPlace(ctx, manager, "c1", homeCluster))
	require.NoError(t, f.Join(ctx))
	require.Equal(t, n, f.number(`SELECT count(*) FROM asset_links`))

	f.exec(`UPDATE source_places SET said_scope = ''`)
	tx, err := f.db.Begin(ctx)
	require.NoError(t, err)
	require.NoError(t, joinAgain(ctx, tx, writerOf("grafana")))
	require.NoError(t, tx.Commit(ctx))
	for i := range 8 {
		_, _, err := f.joinSome(ctx, changesAtOnce)
		require.NoError(t, err)
		id := fmt.Sprintf("m%d", i)
		said := f.asset(id, id, nil, "", lokiName)
		f.exec(`UPDATE asset_contributions SET writer = $2 WHERE asset_id = $1`, id, "run:"+id+"/test#user:mallory")
		_, err = f.Record(ctx, Run{Writer: "run:" + id + "/test#user:mallory", Standing: Pushed, Assets: []Said{said}})
		require.NoError(t, err)
	}
	t.Logf("%d links left", f.number(`SELECT count(*) FROM asset_links`))
	assert.Zero(t, f.number(`SELECT count(*) FROM asset_links`))
	require.NoError(t, f.Join(ctx))
	assert.Zero(t, f.number(`SELECT count(*) FROM asset_identifier_changes`))
}

// An address that answers in one cluster doesn't hold once another asset answers to it everywhere, nor does it wait for a step to go.
func TestAnAnswerEverywhereTakesAwayOneInAPlace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t, nil)
	loki := f.asset("loki", "home", nil, "")
	loki.AnswersTo = []pluginsdk.Identifier{host(t, hub).In(homeCluster)}
	f.record("home", RanHere, nil, loki)
	said := f.asset("ds", "grafana", nil, "")
	said.PointsAt = []pluginsdk.Pointer{host(t, hub).In(homeCluster).As(pluginsdk.RelationServedBy, pluginsdk.EvidenceAddress)}
	f.record("grafana", RanHere, nil, said)
	require.Equal(t, 1, f.number(`SELECT count(*) FROM asset_links`))
	_, err := f.db.Exec(ctx, unlink, []string{"host"}, []string{hub})
	require.NoError(t, err)
	require.Equal(t, 1, f.number(`SELECT count(*) FROM asset_links`))
	_, err = f.Record(ctx, Run{Writer: writerOf("lab"), Standing: RanHere, Here: true, Assets: []Said{f.asset("lab-loki", "lab", []string{hub}, "")}})
	require.NoError(t, err)
	_, err = f.db.Exec(ctx, unlink, []string{"host"}, []string{hub})
	require.NoError(t, err)
	assert.Zero(t, f.number(`SELECT count(*) FROM asset_links`))
}
