package runs

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
)

// The fifth round, by the same tester: a tag is taken off in one statement over every writer that has it.

func TestTester5_TakingATagOff(t *testing.T) {
	t.Parallel()
	odd := []string{`say "hi"`, `back\slash`, `{a,b}`, `42`, `null`, `prix élevé ✓`, `a:b/c`, ` padded `, `UPPER`}
	hand := asset.ContributionFields{Name: ptr("old"), Type: "Table", Tags: append([]string{"all", "hand"}, odd...), Metadata: map[string]any{"contact": "ana"}, ExternalLinks: []asset.ExternalLink{{Name: "Wiki", URL: "https://example.com"}}}
	setup := func(t *testing.T) (*wordsEnv, string) {
		e := newWordsEnv(t)
		e.run(wordsRun{}, taggedTable("old", "all", "raw"), whTable("new"))
		e.run(wordsRun{pipeline: "bare"}, whTable("old"), whTable("new"))
		id := e.find(*whTable("old").MRN).ID
		_, err := e.assets.AddTag(t.Context(), id, "ui")
		require.NoError(t, err)
		_, err = e.assets.Contribute(t.Context(), id, anaWrites, asset.RoleManual, hand, true)
		require.NoError(t, err)
		return e, id
	}
	for _, tag := range append([]string{"all", "raw", "ui", "hand", "not there"}, odd...) {
		t.Run(tag, func(t *testing.T) {
			e, id := setup(t)
			before, err := e.assets.Contributions(t.Context(), id)
			require.NoError(t, err)
			want := slices.DeleteFunc(slices.Clone(e.find(*whTable("old").MRN).Tags), func(s string) bool { return s == tag })
			_, err = e.assets.RemoveTag(t.Context(), id, tag)
			require.NoError(t, err)
			a := e.find(*whTable("old").MRN)
			assert.ElementsMatch(t, want, a.Tags)
			assert.Equal(t, "ana", a.Metadata["contact"])
			assert.Equal(t, "7", a.Metadata["rows"])
			assert.Len(t, a.ExternalLinks, 1)

			// Nothing else any writer said has changed.
			after, err := e.assets.Contributions(t.Context(), id)
			require.NoError(t, err)
			said := func(cs []asset.Contribution, without string) map[string]string {
				out := map[string]string{}
				for _, c := range cs {
					c.Fields.Tags = slices.DeleteFunc(slices.Clone(c.Fields.Tags), func(s string) bool { return s == without })
					if len(c.Fields.Tags) == 0 {
						c.Fields.Tags = nil
					}
					raw, err := json.Marshal(c.Fields)
					require.NoError(t, err)
					out[c.Writer+" "+c.Role] = string(raw)
				}
				return out
			}
			assert.Equal(t, said(before, tag), said(after, ""))

			// A source that still sends it puts it back once it has something new to say, and no other tag comes back.
			changed := taggedTable("old", "all", "raw")
			changed.Description = ptr("changed")
			e.run(wordsRun{}, changed, whTable("new"))
			if tag == "all" || tag == "raw" {
				want = append(want, tag)
			}
			assert.ElementsMatch(t, want, e.find(*whTable("old").MRN).Tags)
		})
	}
}

// Each tag is on several writers' contributions, so each removal locks several rows.
func TestTester5_ManyTagsOffAtOnce(t *testing.T) {
	const n = 100
	e := newWordsEnv(t)
	tags := []string{"a", "b", "c", "d", "e"}
	var off []func(string) error
	for _, tag := range tags {
		off = append(off, e.untags(tag))
	}
	writers := []string{"api:user:1", "api:user:2", "api:service_account:3", "openlineage", "ui"}
	e.exec(`CREATE FUNCTION tagged() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		INSERT INTO asset_contributions (asset_id, writer, role, fields) SELECT NEW.id, w, 'manual', '{"tags": ["a", "b", "c", "d", "e", "stays"]}' FROM unnest(TG_ARGV) w; RETURN NEW; END $$`)
	args := ""
	for _, w := range writers {
		args += ", '" + w + "'"
	}
	e.exec(`CREATE TRIGGER tagged AFTER INSERT ON assets FOR EACH ROW EXECUTE FUNCTION tagged(` + args[2:] + `)`)
	first := e.tags("seen")
	assert.Equal(t, n, e.atOnce(n, `NOT tags && '{a,b,c,d,e}' AND tags @> '{raw,stays,seen}'`, func(id string) error {
		if err := first(id); err != nil {
			return err
		}
		errs := make(chan error, len(off))
		for _, f := range off {
			go func() { errs <- f(id) }()
		}
		var failed error
		for range off {
			if err := <-errs; err != nil {
				failed = err
			}
		}
		return failed
	}))
}

// A pipeline that writes while a tag comes off keeps what it sent, and so does the person.
func TestTester5_ATagOffWhileThePipelineWrites(t *testing.T) {
	const n = 100
	e := newWordsEnv(t)
	sent := asset.ContributionFields{Name: ptr("new name"), Type: "Table", Tags: []string{"staged"}, Metadata: map[string]any{"rows": "8"}}
	assert.Equal(t, n, e.atOnce(n, `metadata->>'rows' = '8' AND tags = '{staged}'`, e.untags("raw"), func(id string) error {
		_, err := e.assets.Contribute(context.Background(), id, WriterKey("p", "postgresql", ""), asset.RoleNative, sent, true)
		return err
	}))
}
