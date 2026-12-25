package asset

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var keysFrom = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

// lists is a writer that says these foreign keys, as they come back from the store.
func lists(t testing.TB, writer, role, provider string, changed int, keys ...any) Contribution {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"database": "shop", "schema": "public", keyList: keys})
	require.NoError(t, err)
	c := Contribution{Writer: writer, Role: role, ChangedAt: keysFrom.Add(time.Duration(changed) * time.Hour), LastSeenAt: keysFrom}
	c.Fields.Providers = []string{provider}
	require.NoError(t, json.Unmarshal(raw, &c.Fields.Metadata))
	return c
}

// pointing is "a,b -> table(x,y)", with "@day" after it for a test that passed, "@" for one without a result.
func pointing(s string) map[string]any {
	s, day, tested := strings.Cut(s, "@")
	from, to, _ := strings.Cut(s, " -> ")
	table, columns, _ := strings.Cut(strings.TrimSuffix(to, ")"), "(")
	k := map[string]any{"columns": strings.Split(from, ","), "referenced_table": table}
	if columns != "" {
		k["referenced_columns"] = strings.Split(columns, ",")
	}
	if tested {
		k["source"] = "dbt"
	}
	if day != "" {
		k["tested"] = day
	}
	return k
}

// joined are the foreign keys that the writers together say, each with who says so.
func joined(t testing.TB, contribs ...Contribution) []string {
	t.Helper()
	keys, all := ForeignKeys(MergeContributions(contribs).Metadata)
	require.True(t, all)
	var out []string
	for _, k := range keys {
		s := strings.Join(k.Columns, ",") + " -> " + k.ReferencedTable
		if len(k.ReferencedColumns) > 0 {
			s += "(" + strings.Join(k.ReferencedColumns, ",") + ")"
		}
		if k.DeclaredIn != "" {
			s += " declared in " + k.DeclaredIn
		}
		if k.TestedBy != "" {
			s += strings.TrimRight(" tested by "+k.TestedBy+" "+k.Tested, " ")
		}
		out = append(out, s)
	}
	return out
}

func TestForeignKeysOfEveryWriterStand(t *testing.T) {
	t.Parallel()
	const day = "@2026-12-03"
	for name, c := range map[string]struct {
		warehouse, dbt, person []string
		want                   []string
	}{
		"one writer is left as it is": {warehouse: []string{"a -> t(id)", "a -> t(id)"}, want: []string{"a -> t(id)", "a -> t(id)"}},
		"both, the warehouse's first": {warehouse: []string{"a -> public.t(id)"}, dbt: []string{"b -> public.u(id)" + day}, want: []string{"a -> public.t(id) declared in PostgreSQL", "b -> public.u(id) tested by dbt 2026-12-03"}},
		"the same once, as declared":  {warehouse: []string{"a -> public.t(id)"}, dbt: []string{"A -> PUBLIC.T(ID)" + day}, want: []string{"a -> public.t(id) declared in PostgreSQL"}},
		"one column two ways":         {warehouse: []string{"a -> public.t(id)"}, dbt: []string{"a -> public.u(id)" + day}, want: []string{"a -> public.t(id) declared in PostgreSQL", "a -> public.u(id) tested by dbt 2026-12-03"}},
		"several in another order":    {warehouse: []string{"a,b -> public.t(x,y)"}, dbt: []string{"b,a -> public.t(y,x)" + day, "a,b -> public.t(y,x)" + day}, want: []string{"a,b -> public.t(x,y) declared in PostgreSQL", "a,b -> public.t(y,x) tested by dbt 2026-12-03"}},
		"a name without its schema":   {warehouse: []string{"a -> t(id)"}, dbt: []string{"a -> shop.public.t(id)" + day}, want: []string{"a -> t(id) declared in PostgreSQL"}},
		"one that fits two":           {warehouse: []string{"a -> t(id)", "b -> x.other.t(id)"}, dbt: []string{"a -> y.other.t(id)" + day}, want: []string{"a -> t(id) declared in PostgreSQL", "b -> x.other.t(id) declared in PostgreSQL", "a -> y.other.t(id) tested by dbt 2026-12-03"}},
		"one of another schema":       {warehouse: []string{"a -> t(id)"}, dbt: []string{"a -> crm.t(id)" + day}, want: []string{"a -> t(id) declared in PostgreSQL", "a -> crm.t(id) tested by dbt 2026-12-03"}},
		"one that ends alike":         {warehouse: []string{"a -> t(id)"}, dbt: []string{"a -> public.mt(id)" + day}, want: []string{"a -> t(id) declared in PostgreSQL", "a -> public.mt(id) tested by dbt 2026-12-03"}},
		"a person's word":             {warehouse: []string{"a -> t(id)", "b -> u(id)"}, dbt: []string{"a -> v(id)" + day}, person: []string{"a -> w(id)", "a -> z(id)"}, want: []string{"a -> w(id)", "a -> z(id)"}},
		"a test without a result":     {warehouse: []string{"b -> u(id)"}, dbt: []string{"a -> v(id)@"}, want: []string{"b -> u(id) declared in PostgreSQL", "a -> v(id) tested by dbt"}},
	} {
		var all []Contribution
		add := func(writer, role, provider string, keys []string) {
			if keys == nil {
				return
			}
			var list []any
			for _, k := range keys {
				list = append(list, pointing(k))
			}
			all = append(all, lists(t, writer, role, provider, len(all), list...))
		}
		add("run:dbt/dbt", RoleFederated, "PostgreSQL", c.dbt)
		add("run:pg/postgresql", RoleNative, "PostgreSQL", c.warehouse)
		add("api:user:1", RoleManual, "", c.person)
		assert.Equal(t, c.want, joined(t, all...), name)
		slices.Reverse(all)
		assert.Equal(t, c.want, joined(t, all...), name)
	}
}

func TestADeclaredKeyStandsForATestOfABetterWriter(t *testing.T) {
	t.Parallel()
	dbt := lists(t, "run:dbt/dbt", RoleNative, "PostgreSQL", 5, pointing("a -> t(id)@2026-12-03"), pointing("b -> u(id)@"))
	pg := lists(t, "run:pg/postgresql", RoleNative, "PostgreSQL", 1, pointing("a -> t(id)"))
	assert.Equal(t, []string{"a -> t(id) declared in PostgreSQL", "b -> u(id) tested by dbt"}, joined(t, dbt, pg))
	other := lists(t, "run:dbt2/dbt", RoleNative, "PostgreSQL", 1, pointing("b -> u(id)@2026-12-04"))
	assert.Equal(t, []string{"a -> t(id) tested by dbt 2026-12-03", "b -> u(id) tested by dbt 2026-12-04"}, joined(t, dbt, other))
}

func TestAListNobodyCanReadIsLeftAsItIs(t *testing.T) {
	t.Parallel()
	good := func() Contribution {
		return lists(t, "run:dbt/dbt", RoleFederated, "PostgreSQL", 0, pointing("a -> t(id)@2026-12-03"))
	}
	for _, bad := range []any{"none", map[string]any{"a": "b"}, []any{"a -> t"}, 3.0} {
		c := good()
		c.Writer, c.Role, c.Fields.Metadata = "run:pg/postgresql", RoleNative, map[string]any{keyList: bad}
		assert.Equal(t, bad, MergeContributions([]Contribution{good(), c}).Metadata[keyList])
		c.Role = RoleCommunity
		assert.Equal(t, good().Fields.Metadata[keyList], MergeContributions([]Contribution{good(), c}).Metadata[keyList])
	}
	partly := lists(t, "run:pg/postgresql", RoleNative, "PostgreSQL", 0, map[string]any{"name": "half"}, pointing("b -> u(id)"))
	got := MergeContributions([]Contribution{good(), partly}).Metadata[keyList].([]any)
	assert.Len(t, got, 3)
	assert.Equal(t, map[string]any{"name": "half"}, got[0], "one entry nobody can read stays beside the others")
	empty := lists(t, "run:pg/postgresql", RoleNative, "PostgreSQL", 0)
	assert.Equal(t, []string{"a -> t(id) tested by dbt 2026-12-03"}, joined(t, good(), empty))
	empty.Fields.Metadata[keyList] = nil
	assert.Equal(t, []string{"a -> t(id) tested by dbt 2026-12-03"}, joined(t, good(), empty))
}

func TestKeysOfADeletedPipelineGoOnceAnotherListsAny(t *testing.T) {
	t.Parallel()
	gone := lists(t, "run:old/postgresql", RoleNative, "PostgreSQL", 9, pointing("a -> t(id)"))
	gone.Past = true
	assert.Equal(t, []string{"a -> t(id)"}, joined(t, gone))
	now := lists(t, "run:new/postgresql", RoleNative, "PostgreSQL", 1, pointing("b -> t(id)"))
	assert.Equal(t, []string{"b -> t(id)"}, joined(t, gone, now))
	lower := now
	lower.Role = RoleFederated
	assert.Equal(t, []string{"a -> t(id) declared in PostgreSQL", "b -> t(id) declared in PostgreSQL"}, joined(t, gone, lower))
}

func TestJoinedKeysAreBounded(t *testing.T) {
	t.Parallel()
	many := func(prefix string, n int) (out []any) {
		for i := range n {
			out = append(out, pointing(fmt.Sprintf("%s%d -> t(id)", prefix, i)))
		}
		return out
	}
	a, b := lists(t, "run:a/postgresql", RoleNative, "PostgreSQL", 2, many("a", 150)...), lists(t, "run:b/dbt", RoleFederated, "PostgreSQL", 1, many("b", 150)...)
	got := MergeContributions([]Contribution{a, b}).Metadata
	assert.Len(t, got[keyList], maxReferenceKeys)
	assert.InDelta(t, 300, got[keyCount], 0)
	a, b = lists(t, "run:a/postgresql", RoleNative, "PostgreSQL", 2, many("a", 50)...), lists(t, "run:b/dbt", RoleFederated, "PostgreSQL", 1, many("a", 3)...)
	b.Fields.Metadata[keyCount] = 53.0
	assert.InDelta(t, 53, MergeContributions([]Contribution{a, b}).Metadata[keyCount], 0)
	b.Fields.Metadata[keyCount] = 7.0
	assert.NotContains(t, MergeContributions([]Contribution{a, b}).Metadata, keyCount, "a number that says less than the list")
}

func TestJoiningChangesNoWriter(t *testing.T) {
	t.Parallel()
	a, b := lists(t, "run:a/postgresql", RoleNative, "PostgreSQL", 2, pointing("a -> t(id)")), lists(t, "run:b/dbt", RoleFederated, "PostgreSQL", 1, pointing("b -> t(id)@"))
	before, err := json.Marshal([]Contribution{a, b})
	require.NoError(t, err)
	MergeContributions([]Contribution{a, b})
	after, err := json.Marshal([]Contribution{a, b})
	require.NoError(t, err)
	assert.JSONEq(t, string(before), string(after))
}

// Writers come, go, come back and run again without a change, in any order. What is joined depends only on what they say and which changed last.
func TestJoinedKeysDoNotDependOnWhoRanLast(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(7, 11)) //nolint:gosec // a test
	pick := func(from ...string) string {
		s := from[r.IntN(len(from))]
		if r.IntN(3) == 0 {
			s = strings.ToUpper(s)
		}
		return s
	}
	key := func(test bool) map[string]any {
		s := pick("a", "b", "a,b", "b,a") + " -> " + pick("t", "public.t", "shop.public.t", "crm.t", "x.crm.t", "u", "public.u")
		if from, _, _ := strings.Cut(s, " "); strings.Contains(from, ",") {
			s += "(" + pick("id,no", "no,id") + ")"
		} else {
			s += "(" + pick("id", "no") + ")"
		}
		if test {
			s += pick("@", "@2026-12-03", "@2026-12-04")
		}
		return pointing(s)
	}
	for round := range 3000 {
		var all []Contribution
		for i, role := range []string{RoleNative, []string{RoleNative, RoleFederated}[r.IntN(2)], []string{RoleManual, RoleFederated, RoleCommunity}[r.IntN(3)]}[:2+r.IntN(2)] {
			var keys []any
			for range r.IntN(5) {
				keys = append(keys, key(i > 0 && role != RoleManual))
			}
			all = append(all, lists(t, fmt.Sprintf("run:w%d/x", i), role, "P", r.IntN(3), keys...))
		}
		want := MergeContributions(all).Metadata
		for range 4 {
			again := slices.Clone(all)
			r.Shuffle(len(again), reflect.Swapper(again))
			if i := r.IntN(len(again)); again[i].Role != RoleManual {
				// It ran and found nothing new
				again[i].LastSeenAt = again[i].LastSeenAt.Add(time.Duration(r.IntN(100)) * time.Hour)
			}
			// One withdraws and what is left is worked out anew, then it comes back
			MergeContributions(again[1:])
			require.Equal(t, want, MergeContributions(again).Metadata, "round %d", round)
		}
		if last := all[len(all)-1]; last.Role == RoleManual && last.Fields.Metadata[keyList] != nil {
			require.Equal(t, last.Fields.Metadata[keyList], want[keyList], "round %d: a person's list is the only one", round)
			continue
		}
		keys, whole := ForeignKeys(want)
		require.True(t, whole)
		once := map[string]bool{}
		for _, k := range keys {
			var pairs []string
			for i, c := range k.Columns {
				pairs = append(pairs, strings.ToLower(c+"="+k.ReferencedColumns[i]))
			}
			is := strings.Join(slices.Sorted(slices.Values(pairs)), ",") + " " + strings.ToLower(k.ReferencedTable)
			said := 0
			for _, c := range all {
				if list, _ := c.Fields.Metadata[keyList].([]any); len(list) > 0 {
					said++
				}
			}
			require.False(t, said > 1 && once[is], "round %d: %s twice", round, is)
			once[is] = true
		}
	}
}

func BenchmarkMergeContributions(b *testing.B) {
	keys := func(prefix string, n int) (out []any) {
		for i := range n {
			out = append(out, pointing(fmt.Sprintf("%s%d -> public.t%d(id)", prefix, i, i%7)))
		}
		return out
	}
	one := []Contribution{lists(b, "run:a/postgresql", RoleNative, "PostgreSQL", 2, keys("a", 5)...)}
	for name, all := range map[string][]Contribution{
		"one writer":           one,
		"two writers of 5":     append(slices.Clone(one), lists(b, "run:b/dbt", RoleFederated, "PostgreSQL", 1, keys("a", 5)...)),
		"two writers of 200":   {lists(b, "run:a/postgresql", RoleNative, "PostgreSQL", 2, keys("a", 200)...), lists(b, "run:b/dbt", RoleFederated, "PostgreSQL", 1, keys("b", 200)...)},
		"two, one lists a key": append(slices.Clone(one), Contribution{Writer: "run:b/dbt", Role: RoleFederated}),
	} {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				MergeContributions(all)
			}
		})
	}
}

func TestAShortNameIsTheOneLongerNameItFits(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		names, own []string
		want       map[string]string
	}{
		{names: []string{"t", "public.t", "shop.public.t"}, want: map[string]string{"t": "shop.public.t", "public.t": "shop.public.t", "shop.public.t": "shop.public.t"}},
		{names: []string{"t", "a.t", "b.t"}, want: map[string]string{"t": "t", "a.t": "a.t", "b.t": "b.t"}},
		{names: []string{"t", "a.t", "b.t"}, own: []string{"a"}, want: map[string]string{"t": "a.t", "a.t": "a.t", "b.t": "b.t"}},
		{names: []string{"public.t", "crm.public.t"}, own: []string{"shop", "sales"}, want: map[string]string{"public.t": "public.t", "crm.public.t": "crm.public.t"}},
		{names: []string{"t", "mt"}, want: map[string]string{"t": "t", "mt": "mt"}},
	} {
		assert.Equal(t, c.want, fullNames(c.names, c.own))
		slices.Reverse(c.names)
		assert.Equal(t, c.want, fullNames(c.names, c.own))
	}
}

func TestTheNumberOfForeignKeysIsThatOfTheListsThatCount(t *testing.T) {
	t.Parallel()
	now := lists(t, "run:new/postgresql", RoleNative, "PostgreSQL", 1, pointing("b -> t(id)"))
	gone := lists(t, "run:old/postgresql", RoleNative, "PostgreSQL", 9, pointing("a -> t(id)"))
	gone.Past, gone.Fields.Metadata[keyCount] = true, 60.0
	assert.NotContains(t, MergeContributions([]Contribution{gone, now}).Metadata, keyCount, "a deleted pipeline")
	gone.Past = false
	person := lists(t, "api:user:1", RoleManual, "", 1, pointing("c -> t(id)"))
	assert.NotContains(t, MergeContributions([]Contribution{gone, now, person}).Metadata, keyCount, "a person's list")
	assert.InDelta(t, 60, MergeContributions([]Contribution{gone}).Metadata[keyCount], 0)
}

func TestWhoSaysWhatAColumnPointsTo(t *testing.T) {
	t.Parallel()
	declared := map[string]any{"columns": []any{"customer_id"}, "referenced_table": "marts.customers", "referenced_columns": []any{"id"}, "declared_in": "PostgreSQL"}
	refs := func(keys ...any) map[string]string {
		out, _ := ColumnReferences(map[string]any{keyList: keys})
		return out
	}
	const from = "marts.customers.id (declared in PostgreSQL) or marts.clients.id "
	assert.Equal(t, map[string]string{"customer_id": from + "(tested by dbt on 3 December 2026)"}, refs(declared, pointing("customer_id -> marts.clients(id)@2026-12-03")))
	assert.Equal(t, map[string]string{"customer_id": from + "(dbt has a test: no result known)"}, refs(declared, pointing("customer_id -> marts.clients(id)@")))
	assert.Equal(t, map[string]string{"customer_id": "marts.clients.id (dbt has a test: no result known)"}, refs(pointing("customer_id -> marts.clients(id)@")))
	assert.Equal(t, map[string]string{"customer_id": "marts.clients.id"}, refs(pointing("customer_id -> marts.clients(id)@2026-12-03")))
	both := from + "(tested by dbt on 3 December 2026)"
	assert.Equal(t, map[string]string{"customer_id": both, "CUSTOMER_ID": both}, refs(declared, pointing("CUSTOMER_ID -> marts.clients(id)@2026-12-03")), "each source writes names in its own case")
	assert.Equal(t, map[string]string{"a": "t.id", "A": "u.id"}, refs(pointing("a -> t(id)"), pointing("A -> u(id)")), "one source means two columns")
}

func TestAKeyThatNamesNoReferencedColumnsIsTheOnlyOneThatDoes(t *testing.T) {
	t.Parallel()
	pg := func(keys ...any) Contribution {
		return lists(t, "run:pg/postgresql", RoleNative, "PostgreSQL", 1, keys...)
	}
	dbt := func(keys ...any) Contribution {
		return lists(t, "run:dbt/dbt", RoleFederated, "PostgreSQL", 1, keys...)
	}
	assert.Equal(t, []string{"a -> t(id) declared in PostgreSQL"}, joined(t, pg(pointing("a -> t")), dbt(pointing("a -> t(id)@2026-12-03"))))
	assert.Equal(t, []string{"a -> t(id) declared in PostgreSQL"}, joined(t, pg(pointing("a -> t(id)")), dbt(pointing("a -> t@2026-12-03"))))
	assert.Equal(t, []string{"b,a -> t(y,x) declared in PostgreSQL"}, joined(t, pg(pointing("b,a -> t")), dbt(pointing("a,b -> t(x,y)@2026-12-03"))))
	assert.Equal(t, []string{"a -> t declared in PostgreSQL", "a -> t(id) tested by dbt 2026-12-03", "a -> t(no) tested by dbt 2026-12-03"},
		joined(t, pg(pointing("a -> t")), dbt(pointing("a -> t(id)@2026-12-03"), pointing("a -> t(no)@2026-12-03"))), "it may be either")
	assert.Equal(t, []string{"a -> t declared in PostgreSQL", "a -> u(id) tested by dbt 2026-12-03"}, joined(t, pg(pointing("a -> t")), dbt(pointing("a -> u(id)@2026-12-03"))))
	parent := map[string]any{"columns": []any{"a"}, "parent_table": "t"}
	assert.Equal(t, []string{"a -> t(id) declared in PostgreSQL"}, joined(t, pg(parent), dbt(pointing("a -> t(id)@2026-12-03"))))
}
