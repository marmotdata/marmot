package cockroachdb

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestOpaqueCalls(t *testing.T) {
	for expr, want := range map[string][]string{
		`order_count(id)`:                                     {"order_count"},
		`public.order_count(id)`:                              {"public.order_count"},
		`"Sneaky"(o.id)`:                                      {`"Sneaky"`},
		`pg_catalog.lower((name)::string)`:                    nil,
		`lower((name)::string)`:                               nil,
		`coalesce(total, '0'::decimal)`:                       nil,
		`count(*)`:                                            nil,
		`sum(total)`:                                          nil,
		`row_number() OVER (ORDER BY)`:                        nil,
		`(id = ANY ('{1,2}'::int[]))`:                         nil,
		`name NOT IN ('crdb_internal', 'information_schema')`: nil,
		`'order_count(x)'::string`:                            nil,
		`'unterminated`:                                       {"<unreadable expression>"},
		`count("it's")`:                                       nil,
		`(("it's" || "a ""quoted"" one") || lower("two'"))`:   nil,
		`"it's", read_payroll(id), "it's"`:                    {"read_payroll"},
		`"it's"(id)`:                                          {`"it's"`},
		`count("unterminated)`:                                {"<unreadable expression>"},
	} {
		assert.Equal(t, want, opaqueCalls(expr), expr)
	}
}

func TestOpaqueCallsPastEscapedStrings(t *testing.T) {
	assert.Equal(t, []string{"read_payroll"}, opaqueCalls(`(e'\'' || read_payroll(id)) || e'\''`))
	assert.Equal(t, []string{`shop."Read it"`}, opaqueCalls(`(b'\'' = x) AND shop."Read it"(id) IN (1, 2)`))
	assert.Empty(t, opaqueCalls(`lower(e'read_payroll(1) \' b') = ANY ('{a(1)}') AND pg_catalog.upper(a) = 'a\'`))
	assert.Equal(t, []string{`"Lower"`}, opaqueCalls(`"Lower"(a)`))
}
