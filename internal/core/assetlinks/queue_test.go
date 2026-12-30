package assetlinks

import (
	"context"
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (f fixture) waiting() int { return f.number(`SELECT count(*) FROM asset_identifier_changes`) }

// shares adds assets that several pipelines read.
func (f fixture) shares(n int, writers ...string) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("s%d", i)
	}
	f.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT i, i, 'mrn://asset/thing/test/' || i, 'Thing', '{Test}', 'test' FROM unnest($1::text[]) i`, ids)
	f.exec(`INSERT INTO asset_contributions (asset_id, writer, role) SELECT i, w, 'native' FROM unnest($1::text[]) i, unnest($2::text[]) w`, ids, writers)
	return ids
}

// Four pipelines that read the same assets change what they say in every round, while nothing is joined. No more waits than there is to look at.
func TestWhatWaitsIsNoMoreThanWhatThereIs(t *testing.T) {
	t.Parallel()
	assets, rounds := 200, 4
	if testing.Verbose() {
		assets, rounds = 10000, 10
	}
	ctx := context.Background()
	f := newFixture(t, nil)
	writers := []string{"run:one/test#user:a", "run:two/test#user:b", "run:three/test#user:c", "run:four/test#user:d"}
	ids := f.shares(assets, writers...)
	took := time.Duration(0)
	for round := range rounds {
		for w, writer := range writers {
			run := Run{Writer: writer, Standing: Pushed}
			for n, id := range ids {
				run.Assets = append(run.Assets, Said{AssetID: id,
					AnswersTo: []pluginsdk.Identifier{host(t, fmt.Sprintf("a%d.example.com:443", n)), host(t, fmt.Sprintf("a%d-%d.example.com:443", n, w)), host(t, fmt.Sprintf("a%d-%d-%d.example.com:443", n, w, round))},
					PointsAt:  []pluginsdk.Pointer{host(t, fmt.Sprintf("a%d.example.com:443", (n+1)%assets)).As(pluginsdk.RelationServedBy, pluginsdk.EvidenceAddress)}})
			}
			at := time.Now()
			_, err := f.Record(ctx, run)
			require.NoError(t, err)
			took += time.Since(at)
		}
		there := f.number(`SELECT count(*) FROM (SELECT DISTINCT kind, value FROM asset_identifiers) i`)
		assert.LessOrEqual(t, f.waiting(), there, "round %d", round+1)
		if round == 0 || round == rounds-1 {
			t.Logf("round %d: %d wait of %d", round+1, f.waiting(), there)
		}
	}
	at := time.Now()
	require.NoError(t, f.Join(ctx))
	t.Logf("%d runs written in %v, joined in %v", rounds*len(writers), took.Round(time.Millisecond), time.Since(at).Round(time.Millisecond))
	assert.Zero(t, f.waiting())
	assert.Equal(t, assets*len(writers), f.number(`SELECT count(*) FROM asset_links`))

	// From now on only one of the names changes, and only that is looked at.
	run := Run{Writer: writers[0], Standing: Pushed}
	for n, id := range ids {
		run.Assets = append(run.Assets, Said{AssetID: id, AnswersTo: []pluginsdk.Identifier{host(t, fmt.Sprintf("a%d.example.com:443", n)), host(t, fmt.Sprintf("a%d-0.example.com:443", n)), host(t, fmt.Sprintf("a%d-new.example.com:443", n))},
			PointsAt: []pluginsdk.Pointer{host(t, fmt.Sprintf("a%d.example.com:443", (n+1)%assets)).As(pluginsdk.RelationServedBy, pluginsdk.EvidenceAddress)}})
	}
	_, err := f.Record(ctx, run)
	require.NoError(t, err)
	assert.Equal(t, assets, f.waiting(), "what stays the same waits for nothing")
	_, err = f.Record(ctx, run)
	require.NoError(t, err)
	assert.Equal(t, assets, f.waiting())
}

// saying is a run that says something of a few names, chosen at random.
func saying(t *testing.T, r *rand.Rand, writer string, standing Standing, assets []string) Run {
	run := Run{Writer: writer, Standing: standing, Here: true}
	some := func() pluginsdk.Identifier {
		if r.IntN(4) == 0 {
			i := host(t, fmt.Sprintf("10.0.0.%d:80", r.IntN(3)))
			if r.IntN(3) > 0 {
				i = i.In(homeCluster)
			}
			return i
		}
		return host(t, fmt.Sprintf("n%d.example.com:443", r.IntN(8)))
	}
	for _, id := range assets {
		if r.IntN(3) == 0 {
			continue
		}
		said := Said{AssetID: id, Shared: r.IntN(12) == 0}
		for range r.IntN(3) {
			said.AnswersTo = append(said.AnswersTo, some())
		}
		for range r.IntN(3) {
			said.PointsAt = append(said.PointsAt, some().As(pluginsdk.RelationServedBy, pluginsdk.EvidenceAddress))
		}
		run.Assets = append(run.Assets, said)
	}
	return run
}

// links are all that are made, by what they are of and not by row.
func (f fixture) made() []string {
	rows, err := f.db.Query(context.Background(), `SELECT p.asset_id || ' ' || p.writer || ' ' || p.value || ' ' || p.scope || ' > ' || i.asset_id FROM asset_links l JOIN asset_identifiers p ON p.id = l.pointer_id JOIN asset_identifiers i ON i.id = l.answer_id ORDER BY 1`)
	require.NoError(f.t, err)
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		require.NoError(f.t, rows.Scan(&s))
		out = append(out, s)
	}
	return out
}

// asAnew checks that the links are those that looking at everything again makes.
func (f fixture) asAnew(when string) {
	f.t.Helper()
	// One that somebody was changing waits a few seconds more
	require.Eventually(f.t, func() bool { return assert.NoError(f.t, f.Join(context.Background())) && f.waiting() == 0 }, time.Minute, 200*time.Millisecond, when)
	got := f.made()
	f.exec(`INSERT INTO asset_identifier_changes (kind, value) SELECT DISTINCT kind, value FROM asset_identifiers`)
	require.NoError(f.t, f.Join(context.Background()))
	require.Zero(f.t, f.waiting(), when)
	require.Equal(f.t, f.made(), got, when)
}

var ofOneSource = []string{"run:one/test#user:a", "run:two/test#user:b", "run:three/test#schedule:c", "run:four/other#user:d"}

// Whatever pipelines say in whichever order, what was noted is enough: the links are those of a look at everything.
func TestWhatIsNotedIsEnough(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: the same order every time
	f := newFixture(t, nil)
	ids := f.shares(6, ofOneSource...)
	most := 0
	for i := range 400 {
		switch r.IntN(20) {
		case 0:
			f.exec(`DELETE FROM asset_contributions WHERE asset_id = $1 AND writer = $2`, ids[r.IntN(len(ids))], ofOneSource[r.IntN(4)])
		case 1:
			// An asset that is merged into another takes what is said of it along
			f.exec(`UPDATE asset_contributions c SET asset_id = $2 WHERE asset_id = $1 AND NOT EXISTS (SELECT 1 FROM asset_contributions o WHERE o.asset_id = $2 AND o.writer = c.writer)`, ids[r.IntN(len(ids))], ids[r.IntN(len(ids))])
		default:
			f.exec(`INSERT INTO asset_contributions (asset_id, writer, role) SELECT i, w, 'native' FROM unnest($1::text[]) i, unnest($2::text[]) w ON CONFLICT DO NOTHING`, ids, ofOneSource)
			_, err := f.Record(ctx, saying(t, r, ofOneSource[r.IntN(4)], Standing(1+r.IntN(2)), ids))
			require.NoError(t, err)
		}
		if r.IntN(2) == 0 {
			f.asAnew(fmt.Sprintf("step %d", i))
			most = max(most, len(f.made()))
		}
	}
	assert.Greater(t, most, 3, "something was linked at all")
}

// Pipelines that send at the same time, while links are made, leave nothing out and don't stop each other.
func TestWhatIsNotedAtTheSameTimeIsEnough(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t, nil)
	ids := f.shares(6, ofOneSource...)
	for round := range 15 {
		var sending, joining sync.WaitGroup
		over := make(chan struct{})
		joining.Go(func() {
			for {
				select {
				case <-over:
					return
				default:
					assert.NoError(t, f.Join(ctx))
				}
			}
		})
		for w, writer := range ofOneSource {
			sending.Go(func() {
				r := rand.New(rand.NewPCG(uint64(round), uint64(w))) //nolint:gosec // G404: the same order every time
				for range 12 {
					_, err := f.Record(ctx, saying(t, r, writer, Standing(1+r.IntN(2)), ids))
					assert.NoError(t, err)
				}
			})
		}
		sending.Wait()
		close(over)
		joining.Wait()
		f.asAnew(fmt.Sprintf("round %d", round))
	}
}

// What a transaction that isn't over noted as well isn't taken before that is seen, and those who come after don't hold it any longer.
func TestWhatIsHeldIsTakenOnceItIsLetGo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t, nil)
	look := `SELECT marmot_look_again('{host}', '{a.example.com:443}')`
	f.exec(look)
	first, err := f.db.Begin(ctx)
	require.NoError(t, err)
	_, err = first.Exec(ctx, look)
	require.NoError(t, err)
	require.Equal(t, 1, f.waiting())
	taken, _, err := f.joinSome(ctx, changesAtOnce)
	require.NoError(t, err)
	require.Zero(t, taken)
	second, err := f.db.Begin(ctx)
	require.NoError(t, err)
	_, err = second.Exec(ctx, look)
	require.NoError(t, err)
	require.NoError(t, first.Commit(ctx))
	taken, _, err = f.joinSome(ctx, changesAtOnce)
	require.NoError(t, err)
	assert.Equal(t, 1, taken)
	require.NoError(t, second.Commit(ctx))
	assert.Equal(t, 1, f.waiting())
	require.NoError(t, f.Join(ctx))
	assert.Zero(t, f.waiting())
}

// A connection that wrote to a table while it was small keeps the plans that were good for it. Very many written at once afterwards still take a second or so and not minutes.
func TestManyAtOnceAfterVeryFew(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t, nil)
	f.shares(20000, ofOneSource[:2]...)
	conn, err := f.db.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()
	_, err = conn.Exec(ctx, `SET statement_timeout = '40s'`)
	require.NoError(t, err)
	say := func(writer string, from, to int) {
		_, err := conn.Exec(ctx, `INSERT INTO asset_identifiers (asset_id, writer, relation, evidence, kind, value, standing) SELECT 's' || g, $1::text, 'served_by', 'address', 'host', 'one.example.com:443', 1 FROM generate_series($2::int, $3::int) g`, writer, from, to)
		require.NoError(t, err)
	}
	// Emptied, the table is small again and its indexes are not, which makes reading a whole one look cheap
	say(ofOneSource[0], 0, 19999)
	_, err = conn.Exec(ctx, `DELETE FROM asset_identifiers`)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `VACUUM ANALYZE asset_identifiers`)
	require.NoError(t, err)
	for n := range 8 {
		say(ofOneSource[0], n, n)
	}
	for _, writer := range ofOneSource[:2] {
		say(writer, 8, 19999)
	}
	_, err = conn.Exec(ctx, `DELETE FROM asset_identifiers`)
	require.NoError(t, err)
	assert.Zero(t, f.waiting())
}

// hold has another transaction hold what names or answers to an address, as a pipeline does while it stores, until it is let go.
func (f fixture) hold(value string) (letGo func()) {
	f.t.Helper()
	tx, err := f.db.Begin(context.Background())
	require.NoError(f.t, err)
	_, err = tx.Exec(context.Background(), `SELECT 1 FROM asset_identifiers WHERE value = $1 FOR UPDATE`, value)
	require.NoError(f.t, err)
	return func() { require.NoError(f.t, tx.Commit(context.Background())) }
}

// An address is being linked in steps when its answer changes, and then a pipeline holds it. Both the step that goes on and the one that begins again wait, and neither is forgotten.
func TestNothingIsForgottenWhileItIsPutOff(t *testing.T) {
	t.Parallel()
	goesOn := `INSERT INTO asset_identifier_changes (kind, value, after_pointer) SELECT 'host', '` + hub + `', percentile_disc(0.5) WITHIN GROUP (ORDER BY id) FROM asset_identifiers WHERE relation <> ''`
	begins := `INSERT INTO asset_identifier_changes (kind, value) VALUES ('host', '` + hub + `')`
	for name, waiting := range map[string][]string{"the step first": {goesOn, begins}, "the change first": {begins, goesOn}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := newFixture(t, nil)
			f.record("home", RanHere, nil, f.asset("loki", "home", []string{hub}, ""))
			f.charts(300, "one")
			f.exec(`DELETE FROM asset_identifier_changes`)
			for _, sql := range waiting {
				f.exec(sql)
			}
			letGo := f.hold(hub)
			require.NoError(t, f.Join(ctx))
			require.NotZero(t, f.waiting())
			letGo()
			require.Eventually(t, func() bool { return assert.NoError(t, f.Join(ctx)) && f.waiting() == 0 }, time.Minute, 200*time.Millisecond)
			assert.Equal(t, 300, f.number(`SELECT count(*) FROM asset_links`))
		})
	}
}

// What a pipeline noted that isn't done yet comes before an address that can't be linked just now. Only the address waits.
func TestOnlyWhatCouldNotBeLinkedIsPutOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{hub}, ""))
	f.record("grafana", RanHere, nil, f.asset("ds", "grafana", nil, "", hub))
	f.exec(`DELETE FROM asset_links`)
	f.exec(`INSERT INTO asset_identifier_changes (kind, value) VALUES ('host', 'other.example.com:443'), ('host', '` + hub + `')`)
	other, err := f.db.Begin(ctx)
	require.NoError(t, err)
	_, err = other.Exec(ctx, `SELECT marmot_look_again('{host}', '{other.example.com:443}')`)
	require.NoError(t, err)
	letGo := f.hold(hub)
	require.NoError(t, f.Join(ctx))
	assert.Equal(t, 1, f.number(`SELECT count(*) FROM asset_identifier_changes WHERE value = '`+hub+`' AND not_before > NOW()`))
	assert.Equal(t, 1, f.number(`SELECT count(*) FROM asset_identifier_changes WHERE value = 'other.example.com:443' AND not_before <= NOW()`))
	letGo()
	require.NoError(t, other.Commit(ctx))
}

// A pipeline and the one who links wait for each other, and Postgres ends the pipeline's transaction, as it began to wait first. What it says is stored all the same.
func TestAPipelineThatIsEndedStoresAnew(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.asset("one", "home", []string{"one.example.com:443"}, ""), f.asset("two", "home", []string{"two.example.com:443"}, ""))
	hold := `SELECT 1 FROM asset_identifiers WHERE value = $1 FOR KEY SHARE`
	links, err := f.db.Begin(ctx)
	require.NoError(t, err)
	_, err = links.Exec(ctx, `SET LOCAL lock_timeout = '`+lockTime+`'`)
	require.NoError(t, err)
	_, err = links.Exec(ctx, hold, "two.example.com:443")
	require.NoError(t, err)
	stored := make(chan error, 1)
	go func() {
		_, err := f.Record(ctx, Run{Writer: writerOf("home"), Standing: RanHere, Here: true, Assets: []Said{{AssetID: "one"}, {AssetID: "two"}}})
		stored <- err
	}()
	time.Sleep(700 * time.Millisecond)
	_, _ = links.Exec(ctx, hold, "one.example.com:443")
	_ = links.Rollback(ctx)
	require.NoError(t, <-stored)
	assert.Zero(t, f.number(`SELECT count(*) FROM asset_identifiers`))
}

// One account sends an asset as very many pipelines, which are all compared with each other. Those it has too many of say nothing of it, and other accounts still do.
func TestAnAccountSpeaksOfAnAssetAsSoManyPipelinesAtMost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t, nil)
	f.asset("shared", "home", nil, "")
	say := func(writer string, values ...string) int {
		f.exec(`INSERT INTO asset_contributions (asset_id, writer, role) VALUES ('shared', $1, 'native') ON CONFLICT DO NOTHING`, writer)
		said := Said{AssetID: "shared"}
		for _, v := range values {
			said.AnswersTo = append(said.AnswersTo, host(t, v))
		}
		dropped, err := f.Record(ctx, Run{Writer: writer, Standing: Pushed, Assets: []Said{said}})
		require.NoError(t, err)
		return dropped
	}
	writers := func() int { return f.number(`SELECT count(DISTINCT writer) FROM asset_identifiers`) }
	for i := range MaxPipelines {
		assert.Zero(t, say(fmt.Sprintf("run:p%d/test#user:mallory/zone%d", i, i), "a.example.com:443"))
	}
	assert.Equal(t, 2, say("run:more/test#user:mallory", "a.example.com:443", "b.example.com:443"))
	assert.Equal(t, 1, say("run:more#user:ana/test#user:mallory", "a.example.com:443"), "a name is not an account")
	assert.Equal(t, MaxPipelines, writers())
	assert.Zero(t, say("run:p0/test#user:mallory/zone0", "a.example.com:443", "c.example.com:443"), "one that is there already says what it likes")
	assert.Zero(t, say("run:theirs/test#user:ana", "a.example.com:443"))
	assert.Equal(t, MaxPipelines+1, writers())
	assert.Zero(t, say("run:p0/test#user:mallory/zone0"))
	assert.Zero(t, say("run:more/test#user:mallory", "a.example.com:443"), "there is room again")
}

// As many pipelines of one account as may say very much of one asset, each something else. What others say is linked within seconds and doesn't wait for minutes.
func TestManyPipelinesOfOneAssetHoldNobodyUp(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.asset("wide", "home", nil, "")
	for i := range MaxPipelines {
		writer := fmt.Sprintf("run:p%d/test#user:mallory", i)
		f.exec(`INSERT INTO asset_contributions (asset_id, writer, role) VALUES ('wide', $1, 'native')`, writer)
		said := Said{AssetID: "wide"}
		for n := range MaxPerAsset {
			said.AnswersTo = append(said.AnswersTo, host(t, fmt.Sprintf("h%d-%d.example.com:443", i, n)))
		}
		_, err := f.Record(context.Background(), Run{Writer: writer, Standing: Pushed, Assets: []Said{said}})
		require.NoError(t, err)
	}
	require.GreaterOrEqual(t, f.waiting(), MaxPipelines*MaxPerAsset)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	require.NoError(t, f.Join(ctx))
	assert.Zero(t, f.waiting())
}
