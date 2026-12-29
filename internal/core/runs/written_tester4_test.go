package runs

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (e *wordsEnv) untags(tag string) func(string) error {
	return func(id string) error {
		_, err := e.assets.RemoveTag(context.Background(), id, tag)
		return err
	}
}

// ready is for atOnce: it puts tags on each asset before anything else happens to it.
func (e *wordsEnv) ready(tags ...string) {
	e.t.Helper()
	e.exec(`CREATE FUNCTION tagged() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		INSERT INTO asset_contributions (asset_id, writer, role, fields) VALUES (NEW.id, 'ui', 'manual', jsonb_build_object('tags', to_jsonb(TG_ARGV))) ON CONFLICT DO NOTHING; RETURN NEW; END $$`)
	args := ""
	for i, tag := range tags {
		if i > 0 {
			args += ", "
		}
		args += "'" + tag + "'"
	}
	e.exec(`CREATE TRIGGER tagged AFTER INSERT ON assets FOR EACH ROW EXECUTE FUNCTION tagged(` + args + `)`)
}

func TestTester4_TagsAddedAndRemovedAtOnce(t *testing.T) {
	t.Parallel()
	const n = 60
	t.Run("one added and another removed", func(t *testing.T) {
		e := newWordsEnv(t)
		e.ready("a", "b")
		// The row shows what the contributions hold once anything writes to it.
		assert.Equal(t, n, e.atOnce(n, `tags @> '{raw,b,c}' AND NOT 'a' = ANY(tags)`, func(id string) error {
			if err := e.tags("seen")(id); err != nil {
				return err
			}
			return e.pair(id, e.untags("a"), e.tags("c"))
		}))
	})
	t.Run("two removed", func(t *testing.T) {
		e := newWordsEnv(t)
		e.ready("a", "b")
		assert.Equal(t, n, e.atOnce(n, `NOT tags && '{a,b}'`, func(id string) error {
			if err := e.tags("seen")(id); err != nil {
				return err
			}
			return e.pair(id, e.untags("a"), e.untags("b"))
		}))
	})
	t.Run("the same tag added twice, then removed", func(t *testing.T) {
		e := newWordsEnv(t)
		assert.Equal(t, n, e.atOnce(n, `NOT 'a' = ANY(tags)`, func(id string) error {
			if err := e.pair(id, e.tags("a"), e.tags("a")); err != nil {
				return err
			}
			return e.untags("a")(id)
		}))
	})
}

// pair does both at the same moment.
func (e *wordsEnv) pair(id string, a, b func(string) error) error {
	start, second := make(chan struct{}), make(chan error, 1)
	go func() { <-start; second <- b(id) }()
	close(start)
	first := a(id)
	if err := <-second; err != nil {
		return err
	}
	return first
}

func TestTester4_AKeptAssetStillTakesTagsOffAndOn(t *testing.T) {
	t.Parallel()
	e := newWordsEnv(t)
	e.run(wordsRun{}, taggedTable("old", "raw"), whTable("new"))
	id := e.describe(*whTable("old").MRN)
	keptByWordsAlone(t, e.db, e.assets, *whTable("old").MRN)
	for _, step := range []struct {
		do   func(string) error
		want []string
	}{
		{e.tags("x"), []string{"raw", "x"}}, {e.untags("raw"), []string{"x"}}, {e.tags("raw"), []string{"x", "raw"}}, {e.untags("x"), []string{"raw"}}, {e.untags("raw"), nil},
	} {
		require.NoError(t, step.do(id))
		assert.ElementsMatch(t, step.want, e.find(*whTable("old").MRN).Tags)
	}
}
