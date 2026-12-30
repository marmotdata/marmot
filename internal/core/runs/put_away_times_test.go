package runs

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// MARMOT_TEST_PUT_AWAY_TIMES prints how long runs take to remove and bring back many assets, with and without words.
func timed(t *testing.T, what string, do func()) {
	t.Helper()
	start := time.Now()
	do()
	t.Logf("%s: %s", what, time.Since(start).Round(time.Millisecond))
}

func timesOnly(t *testing.T) {
	t.Helper()
	if os.Getenv("MARMOT_TEST_PUT_AWAY_TIMES") == "" {
		t.Skip("MARMOT_TEST_PUT_AWAY_TIMES not set")
	}
}

func manyTables(n int) []CreateAssetInput {
	all := append(make([]CreateAssetInput, 0, n+1), tableAt(newTable))
	for i := range n {
		all = append(all, tableAt(fmt.Sprintf("mrn://asset/table/postgresql/wh.raw.t%06d", i)))
	}
	return all
}

// Nobody wrote on any of 100,000 assets and 1,000 of them go.
func TestTimesWithoutWords(t *testing.T) {
	timesOnly(t)
	const many = 100000
	all := manyTables(many)
	env, db := newWrittenEnv(t)
	env.run(t, "p", all, nil)
	_, err := db.Exec(t.Context(), `ANALYZE`)
	require.NoError(t, err)
	for range 3 {
		timed(t, "1,000 of 100,000 leave", func() { env.run(t, "p", all[:many-999], nil) })
		timed(t, "they return", func() { env.run(t, "p", all, nil) })
	}
}

func TestTimesOfPuttingAway(t *testing.T) {
	timesOnly(t)
	all := manyTables(10000)
	for _, words := range []bool{false, true, false, true} {
		env, db := newWrittenEnv(t)
		_, err := db.Exec(t.Context(), writtenFixture)
		require.NoError(t, err)
		env.run(t, "p", all, nil)
		if words {
			wordsOnEverything(t, db)
			_, err := db.Exec(t.Context(), `ANALYZE`)
			require.NoError(t, err)
		}
		before := aboutAssets(t, db)
		timed(t, fmt.Sprintf("leave, words %v", words), func() { env.run(t, "p", all[:1], nil) })
		timed(t, fmt.Sprintf("return, words %v", words), func() { env.run(t, "p", all, nil) })
		if words {
			requireSameWords(t, before, aboutAssets(t, db))
		}
		timed(t, fmt.Sprintf("the run after, words %v", words), func() { env.run(t, "p", all, nil) })
	}
}
