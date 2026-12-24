package mysql

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The queries are as MySQL 8.4 writes them in its optimizer trace.
func TestQueryTables(t *testing.T) {
	for query, want := range map[string][]tableRef{
		"/* select#1 */ select (/* select#2 */ select max(`q`.`k`) from `q`) AS `m`,`a`.`id` AS `id` from (`a`) where false":                {{table: "q"}, {table: "a"}},
		"/* select#1 */ select `x`.`id` AS `id` from `we``ird t` `x` join `other`.`a` `b` join `part` PARTITION (`p0`) USE INDEX ()":        {{table: "we`ird t"}, {"other", "a"}, {table: "part"}},
		"/* select#1 */ select ' from `zz`, it\\'s' AS ` from ``yy`` ` from (`a` left join `q` on((`q`.`k` = `a`.`id`)))":                   {{table: "a"}, {table: "q"}},
		"/* select#1 */ select `d`.`n` AS `n` from `c` `x` join (/* select#6 */ select count(0) AS `n` from `a`) `d`":                       {{table: "c"}, {table: "a"}},
		"/* select#1 */ select `vg`.`id` AS `id` from <constant table> join (`vg`) on((`vg`.`c` > 1))":                                      {{table: "vg"}},
		"/* select#1 */ select trim(both ' ' from `a`.`v`) AS `v` from `a` join json_table(`a`.`v`, '$[*]' columns (`x` int path '$')) `j`": {{table: "a"}},
		"/* select#1 */ select 1 AS `1` from DUAL  where false":                                                                             nil,
		`/* select#1 */ select "a"."id" AS "id" from "a"`:                                                                                   {{table: "a"}},
		"/* select#1 */ select `a`.`id` AS `id` from `a` semi join (`q`) where (true)":                                                      {{table: "a"}, {table: "q"}},
		"/* select#1 */ select 1 AS `1` from (`a` USE INDEX FOR ORDER BY (`k`) join `q`)":                                                   {{table: "a"}, {table: "q"}},
		"/* select#1 */ select 1 AS `1` from `a` `x` IGNORE INDEX FOR JOIN (`k`) USE INDEX FOR GROUP BY (`k`) join `q` on(true)":            {{table: "a"}, {table: "q"}},
		"/* select#1 */ select 1 AS `1` from `a` group by `a`.`k` with rollup":                                                              {{table: "a"}},
	} {
		got, sure := queryTables(query)
		assert.True(t, sure, query)
		assert.Equal(t, want, got, query)
	}
	for _, query := range []string{
		"/* select#1 */ select `a`.`id` AS `id`,`f`() AS `x` from `a`",
		"/* select#1 */ select `pr`.`f`(1) AS `x`",
		"/* select#1 */ select 1 AS `1` from something(1)",
		"/* select#1 */ select 1 AS `1` from",
		"/* select#1 */ select 1 AS `1` from (`a`",
		"/* select#1 */ select 'a from `a`",
		"/* select#1 */ select 1 AS `1` from `a` for something join `q`",
		"/* select#1 */ select 1 AS `1` from `a` tablesample bernoulli(10)",
		"/* select#1 */ select 1 AS `1` from `a` where true join `q`",
	} {
		_, sure := queryTables(query)
		assert.False(t, sure, query)
	}
}

func TestTracedReads(t *testing.T) {
	refs, sure := tracedReads(`{"steps":[{"join_preparation":{"steps":[{"derived":{"table":"` + "`t` `x`" + `"}},{"expanded_query":"/* select#1 */ select 1 AS ` + "`n` from `t` `x` join `a`" + `"}]}}]}`)
	assert.True(t, sure)
	assert.Equal(t, map[tableRef]bool{{table: "t"}: true, {table: "a"}: false}, refs)
	for _, trace := range []string{"", "{}", `{"steps":[]}`, `{"steps":[{"expanded_query":"select 1 from"}]}`, `{"steps":[{"expanded_query":"sel`} {
		_, sure := tracedReads(trace)
		assert.False(t, sure, trace)
	}
}
