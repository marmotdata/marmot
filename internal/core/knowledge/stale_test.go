package knowledge

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
)

// columns writes a schema as a database plugin does, from "name type" pairs.
func columns(pairs ...string) map[string]string {
	var list []map[string]string
	for _, p := range pairs {
		name, kind, _ := strings.Cut(p, " ")
		list = append(list, map[string]string{"column_name": name, "data_type": kind})
	}
	raw, _ := json.Marshal(list)
	return map[string]string{"columns": string(raw)}
}

func TestAFactIsFlaggedOnlyForWhatItNames(t *testing.T) {
	before := columns("order_id integer", "total integer", "status varchar(10)", "created_at timestamp")
	for name, tc := range map[string]struct {
		text   string
		field  string
		after  map[string]string
		rename string
		stub   bool
		want   string
	}{
		"nothing changed":                  {text: "order_id is unique", after: before},
		"a new column":                     {text: "order_id is unique", after: columns("order_id integer", "total integer", "status varchar(10)", "created_at timestamp", "channel text")},
		"another order and case":           {text: "order_id is unique", after: columns("CREATED_AT timestamp", "STATUS varchar(10)", "TOTAL integer", "ORDER_ID integer")},
		"a column it does not name goes":   {text: "order_id is unique", after: columns("order_id integer")},
		"a word that is a column too goes": {text: "The status of an order is set by the shop, in total five", after: columns("order_id integer")},
		"a wider type":                     {text: "order_id is unique", after: columns("order_id bigint", "total integer")},
		"a longer text":                    {text: "`status` X means cancelled", after: columns("status text")},
		"a time with its zone":             {text: "created_at is in UTC", after: columns("created_at timestamptz")},
		"no columns at all":                {text: "order_id is unique", after: nil},
		"columns nobody can read":          {text: "order_id is unique", after: map[string]string{"columns": `[{"column_name":`}},
		"the schema in front of its name":  {text: "order_id is unique", after: before, rename: "public.Orders"},
		"a column it names goes":           {text: "order_id is unique", after: columns("total integer"), want: "orders no longer has the column order_id."},
		"a column named by the table goes": {text: "orders.total is in pence", after: columns("order_id integer"), want: "orders no longer has the column total."},
		"a column in quotes goes":          {text: "`status` X means cancelled", after: columns("order_id integer"), want: "orders no longer has the column status."},
		"a column called one goes":         {text: "The column status is set late", after: columns("order_id integer"), want: "orders no longer has the column status."},
		"its own column goes":              {text: "In pence", field: "total", after: columns("order_id integer"), want: "orders no longer has the column total."},
		"another column goes":              {text: "In pence, see order_id", field: "total", after: columns("total integer")},
		"another type":                     {text: "In pence", field: "total", after: columns("total numeric(10,2)"), want: "The column total of orders is now numeric(10,2) and was integer."},
		"another name":                     {text: "Loaded by hand", after: before, rename: "orders_v2", want: "orders is now called orders_v2."},
		"out of its source":                {text: "Loaded by hand", after: before, stub: true, want: "orders is no longer in its source."},
	} {
		t.Run(name, func(t *testing.T) {
			was, why := look(wordsOf(tc.text), seen{}, target{id: "t1", name: "orders", field: tc.field, schema: before})
			require.Empty(t, why, "the first look flags nothing")
			now := target{id: "t1", name: "orders", field: tc.field, schema: tc.after, stub: tc.stub}
			if tc.rename != "" {
				now.name = tc.rename
			}
			is, why := look(wordsOf(tc.text), was, now)
			assert.Equal(t, tc.want, why)
			if tc.want == "" {
				_, why = look(wordsOf(tc.text), is, target{id: "t1", name: now.name, field: tc.field, schema: columns("other integer")})
				assert.Equal(t, len(was.Columns) > 0, why != "", "what it names is still watched")
			}
		})
	}
}

func TestTypesOfOneFamily(t *testing.T) {
	for _, same := range [][2]string{
		{"int4", "bigint"}, {"INTEGER", "Int64"}, {"Nullable(Int32)", "Int32"}, {"LowCardinality(Nullable(String))", "String"}, {"varchar(20)", "character varying(255)"},
		{"int unsigned", "bigint"}, {"decimal(10,2)", "NUMBER(38,0)"}, {"double precision", "float8"}, {"timestamp(3) without time zone", "timestamp with time zone"},
		{"text[]", "varchar(10)[]"}, {"integer or string", "string"}, {"", "integer"}, {"geometry(Point,4326)", "geometry"}, {"text[]", "_text"}, {"numeric(10,2)", "double precision"},
	} {
		assert.True(t, sameType(same[0], same[1]), "%v", same)
	}
	for _, differ := range [][2]string{{"integer", "text"}, {"integer", "decimal"}, {"date", "timestamp"}, {"text", "text[]"}, {"geometry", "geography"}} {
		assert.False(t, sameType(differ[0], differ[1]), "%v", differ)
	}
}

func setColumns(t *testing.T, db *pgxpool.Pool, id string, pairs ...string) {
	t.Helper()
	raw, err := json.Marshal(columns(pairs...))
	require.NoError(t, err)
	exec(t, db, `UPDATE assets SET schema = $2 WHERE id = $1`, id, raw)
}

func reason(t *testing.T, db *pgxpool.Pool, id string) string {
	t.Helper()
	return text(t, db, `SELECT review_reason FROM knowledge_entries WHERE asset_id = $1`, id)
}

func TestAFlaggedFactIsHeldBackUntilAPersonLooks(t *testing.T) {
	svc, ctx, db := seed(t)
	setColumns(t, db, "t1", "order_id integer", "total integer")
	total := "total"
	fact(t, svc, db, "gone", "In pence", LinkInput{TargetID: "t1", Field: &total})
	fact(t, svc, db, "good", "order_id is unique", LinkInput{TargetID: "t1"})
	exec(t, db, `UPDATE knowledge_entries SET review_by = CURRENT_DATE + 100`)
	suggest(t, svc, db, "waits", "orders.total has no tax")
	fact(t, svc, db, "past", "orders.total was in euros", LinkInput{TargetID: "t1"})
	_, err := svc.Transition(ctx, "past", TransitionInput{To: "retired"}, key)
	require.NoError(t, err)

	setColumns(t, db, "t1", "order_id bigint", "amount integer")
	n, err := svc.FlagStale(ctx, "t1")
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	assert.Equal(t, "orders no longer has the column total. Noticed on "+time.Now().Format("2 January 2006")+".", reason(t, db, "gone"))
	assert.NotEmpty(t, reason(t, db, "waits"), "whoever decides on it is told")
	assert.Empty(t, reason(t, db, "good"))
	assert.Empty(t, reason(t, db, "past"))
	page, err := svc.About(ctx, "t1", AboutFilter{Readable: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"order_id is unique"}, names(page.Entries))

	e, err := svc.MarkReviewed(ctx, "gone", nil, person)
	require.NoError(t, err)
	assert.Empty(t, e.ReviewReason)
	assert.False(t, e.ReviewDue)
	assert.Equal(t, time.Now().AddDate(0, 0, 100).Format(dateLayout), *e.ReviewBy, "the date a person chose stays")
	_, err = svc.Transition(ctx, "waits", TransitionInput{To: "active"}, person)
	require.NoError(t, err)
	n, err = svc.FlagStale(ctx, "")
	require.NoError(t, err)
	assert.Zero(t, n, "whoever vouched for it saw the table as it is now")
}

func TestAFactRemembersAcrossManyQuietChanges(t *testing.T) {
	svc, ctx, db := seed(t)
	setColumns(t, db, "t1", "order_id integer")
	fact(t, svc, db, "f1", "order_id is unique", LinkInput{TargetID: "t1"})
	exec(t, db, `UPDATE knowledge_links SET seen = '{}' WHERE entry_id = 'f1'`)
	for _, step := range []string{"order_id integer", "", "order_id bigint"} {
		setColumns(t, db, "t1", step)
		if step == "" {
			exec(t, db, `UPDATE assets SET schema = '{}' WHERE id = 't1'`)
		}
		n, err := svc.FlagStale(ctx, "")
		require.NoError(t, err)
		require.Zero(t, n, step)
	}
	_, err := svc.Save(ctx, "f1", SaveInput{Status: "active", Links: &[]LinkInput{{TargetID: "t1"}}}, "Bob")
	require.NoError(t, err)
	setColumns(t, db, "t1", "id integer")
	_, err = svc.Save(ctx, "f1", SaveInput{Status: "active", Links: &[]LinkInput{{TargetID: "t1"}}}, "Bob")
	require.NoError(t, err)
	n, err := svc.FlagStale(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, 1, n, "saving it again says nothing about the table")
}

func TestAFactAboutSomethingRemovedIsFlagged(t *testing.T) {
	svc, ctx, db := seed(t)
	exec(t, db, `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('t2', 'refunds', 'mrn://asset/table/pg/refunds', 'Table', '{PostgreSQL}', 'test')`)
	fact(t, svc, db, "f1", "Loaded by hand", LinkInput{TargetID: "t1"})
	fact(t, svc, db, "f2", "Kept for a year", LinkInput{TargetID: "t2"})
	exec(t, db, `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('t3', 'refunds_new', 'mrn://asset/table/pg/refunds_new', 'Table', '{PostgreSQL}', 'test')`)
	exec(t, db, `SELECT marmot_merge_assets('t2', 't3')`)
	exec(t, db, `DELETE FROM lineage_edges`)
	exec(t, db, `DELETE FROM assets WHERE id = 't1'`)
	assert.Equal(t, "orders was removed on "+time.Now().UTC().Format("2 January 2006")+".", reason(t, db, "f1"))
	n, err := svc.FlagStale(ctx, "")
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.Empty(t, reason(t, db, "f2"), "two assets that turn out to be one are no change")
}

func TestManyFactsAreLookedAtInPages(t *testing.T) {
	svc, ctx, db := seed(t)
	setColumns(t, db, "t1", "order_id integer")
	const many = 2*stalePage + 3
	exec(t, db, `INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT 'm' || i, 'order_id is ' || i, 'mrn://asset/fact/marmot/m' || i, 'Fact', '{Marmot}', 'test' FROM generate_series(1, $1::int) i`, many)
	exec(t, db, `INSERT INTO knowledge_entries (asset_id, kind, status) SELECT 'm' || i, 'fact', 'active' FROM generate_series(1, $1::int) i`, many)
	exec(t, db, `INSERT INTO knowledge_links (entry_id, relation, target_id, kind, state_rank) SELECT 'm' || i, 'applies_to', 't1', 'fact', 0 FROM generate_series(1, $1::int) i`, many)
	n, err := svc.FlagStale(ctx, "")
	require.NoError(t, err)
	assert.Zero(t, n, "links the release before this one made are looked at first")
	setColumns(t, db, "t1", "id integer")
	n, err = svc.FlagStale(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, many, n)
}

func TestFlagKeepsTheFirstReason(t *testing.T) {
	svc, ctx, db := seed(t)
	fact(t, svc, db, "f1", "Loaded by hand", LinkInput{TargetID: "t1"})
	require.NoError(t, svc.Flag(ctx, "f1", " Alice said it is wrong "))
	require.NoError(t, svc.Flag(ctx, "f1", "again"))
	assert.Equal(t, "Alice said it is wrong", reason(t, db, "f1"))
	assert.ErrorIs(t, svc.Flag(ctx, "f1", " "), ErrInvalid)
}

type flagger struct {
	Service
	looked chan string
}

func (f *flagger) FlagStale(_ context.Context, id string) (int, error) {
	f.looked <- id
	return 0, nil
}

func (f *flagger) ExpireUnconfirmed(context.Context, time.Time) (int, error) { return 0, nil }

func TestUpkeepLooksOnceForManyChanges(t *testing.T) {
	_, _, db := seed(t)
	f := &flagger{looked: make(chan string, 100)}
	u := NewUpkeep(f, db)
	u.settle = 50 * time.Millisecond
	u.Start(t.Context())
	a := &asset.Asset{ID: "t1"}
	for range 20 {
		u.AssetUpdated(t.Context(), a, []string{asset.FieldTags, asset.FieldSchema})
	}
	u.AssetUpdated(t.Context(), &asset.Asset{ID: "t2"}, []string{asset.FieldTags, asset.FieldMetadata})
	select {
	case id := <-f.looked:
		assert.Equal(t, "t1", id)
	case <-time.After(10 * time.Second):
		t.Fatal("nobody looked at what changed")
	}
	u.AssetDeleted(t.Context(), &asset.Asset{ID: "t3"})
	assert.Equal(t, "t3", <-f.looked)
	u.Stop()
	assert.Empty(t, f.looked, "a change of tags is no reason to look")
	require.NoError(t, u.run(context.Background()))
	assert.Empty(t, <-f.looked, "the hourly run looks at all")
}

func TestAKeyThatReviewsDoesNotHideAChange(t *testing.T) {
	svc, ctx, db := seed(t)
	setColumns(t, db, "t1", "total integer")
	total := "total"
	fact(t, svc, db, "f1", "In pence", LinkInput{TargetID: "t1", Field: &total})
	setColumns(t, db, "t1", "amount integer")
	_, err := svc.MarkReviewed(ctx, "f1", nil, key)
	require.NoError(t, err)
	_, err = svc.FlagStale(ctx, "t1")
	require.NoError(t, err)
	assert.NotEmpty(t, reason(t, db, "f1"))
}

func TestAFactThatNoLongerNamesAColumnDoesNotRestOnIt(t *testing.T) {
	before := columns("order_id integer", "total integer")
	was, _ := look(wordsOf("order_id is unique"), seen{}, target{id: "t1", name: "orders", schema: before})
	_, why := look(wordsOf("Loaded by hand"), was, target{id: "t1", name: "orders", schema: columns("total integer")})
	assert.Empty(t, why)
}

func TestAChangedTypeIsToldWithoutTheValuesItLists(t *testing.T) {
	columns := func(kind string) map[string]string {
		return map[string]string{"columns": `[{"column_name":"kind","data_type":"` + kind + `"}]`}
	}
	was, _ := look(wordsOf("Set late"), seen{}, target{id: "t1", name: "orders", field: "kind", schema: columns("enum('ada','grace')")})
	_, why := look(wordsOf("Set late"), was, target{id: "t1", name: "orders", field: "kind", schema: columns("integer")})
	assert.Equal(t, "The column kind of orders is now integer and was enum.", why)
}
