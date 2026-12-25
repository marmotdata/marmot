package risingwave

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// safeFunctions are built-ins that compute from their arguments alone, or tell who asks. None of them reads a table, a file or another session. A statement that calls anything else, every function somebody made included, may read what its plan doesn't show.
var safeFunctions = toSet(
	// aggregates and window functions
	"count", "sum", "avg", "min", "max", "array_agg", "string_agg", "bool_and", "bool_or", "bit_and", "bit_or", "bit_xor", "stddev_pop", "stddev_samp", "var_pop", "var_samp", "jsonb_agg", "jsonb_object_agg",
	"percentile_cont", "percentile_disc", "mode", "approx_count_distinct", "approx_percentile", "arg_min", "arg_max", "first_value", "last_value", "grouping", "row_number", "rank", "dense_rank", "lag", "lead",
	// strings
	"lower", "upper", "length", "char_length", "character_length", "octet_length", "bit_length", "substr", "substring", "trim", "btrim", "ltrim", "rtrim", "replace", "concat", "concat_ws", "left", "right", "lpad", "rpad", "position", "strpos", "split_part",
	"initcap", "md5", "repeat", "reverse", "translate", "starts_with", "regexp_match", "regexp_matches", "regexp_replace", "regexp_count", "regexp_split_to_array", "ascii", "chr", "to_ascii", "to_hex", "format", "overlay",
	"quote_ident", "quote_literal", "quote_nullable", "encode", "decode", "sha1", "sha224", "sha256", "sha384", "sha512", "hmac", "secure_compare", "encrypt", "decrypt", "convert_from", "convert_to", "crc32", "crc32c", "inet_aton", "inet_ntoa",
	"get_bit", "get_byte", "set_bit", "set_byte", "bit_count",
	// numbers
	"abs", "ceil", "ceiling", "floor", "round", "trunc", "mod", "power", "pow", "sqrt", "cbrt", "exp", "ln", "log", "log10", "sign", "pi", "degrees", "radians", "scale", "min_scale", "trim_scale", "gamma", "lgamma", "random", "gen_random_uuid", "hex_to_int256",
	"sin", "cos", "tan", "cot", "asin", "acos", "atan", "atan2", "sind", "cosd", "cotd", "tand", "asind", "acosd", "atand", "atan2d", "sinh", "cosh", "tanh", "coth", "asinh", "acosh", "atanh", "greatest", "least",
	// dates and times
	"now", "proctime", "clock_timestamp", "date_trunc", "date_part", "date_bin", "extract", "to_char", "to_date", "to_timestamp", "make_date", "make_time", "make_timestamp", "make_timestamptz", "timezone",
	// json, maps
	"to_jsonb", "jsonb_build_object", "jsonb_build_array", "jsonb_object", "jsonb_extract_path", "jsonb_extract_path_text", "jsonb_typeof", "jsonb_array_length", "jsonb_array_elements", "jsonb_array_elements_text", "jsonb_each", "jsonb_each_text", "jsonb_object_keys",
	"jsonb_set", "jsonb_strip_nulls", "jsonb_pretty", "jsonb_path_exists", "jsonb_path_match", "jsonb_path_query", "jsonb_path_query_array", "jsonb_path_query_first", "jsonb_populate_record", "jsonb_populate_recordset", "jsonb_to_record", "jsonb_to_recordset", "jsonb_populate_map", "jsonb_to_array",
	"map_from_entries", "map_from_key_values", "map_access", "map_keys", "map_values", "map_entries", "map_length", "map_contains", "map_cat", "map_insert", "map_delete", "map_filter",
	// arrays, series and vectors
	"array_length", "array_ndims", "array_lower", "array_upper", "array_dims", "cardinality", "array_position", "array_positions", "array_remove", "array_replace", "array_append", "array_prepend", "array_cat", "array_to_string", "string_to_array", "array_distinct",
	"array_min", "array_max", "array_sum", "array_sort", "array_contains", "array_flatten", "array_reverse", "array_transform", "trim_array", "unnest", "generate_series", "generate_subscripts", "range", "l2_distance", "cosine_distance", "l1_distance", "inner_product", "l2_norm", "l2_normalize", "subvector",
	// time windows over a table that the plan names
	"tumble", "hop",
	// choices and who asks
	"coalesce", "nullif", "row", "cast", "version", "current_user", "session_user", "current_database", "current_schema", "current_schemas", "pg_typeof",
)

// refusedFunctions wait, act on the server or on other sessions, or read files and other databases. Neither the read-only transaction nor a grant on tables is about any of that, so nobody runs them. RisingWave calls some of them while it plans.
var refusedFunctions = toSet(
	"pg_sleep", "pg_sleep_for", "pg_sleep_until", "pg_cancel_backend", "pg_terminate_backend", "rw_warmup",
	"file_scan", "postgres_query", "mysql_query", "mssql_query", "openai_embedding", "ai_decide",
)

// beforeBrackets are words that an opening bracket can follow without a call.
var beforeBrackets = toSet(
	"select", "all", "distinct", "from", "join", "where", "having", "by", "on", "using", "as", "over", "values", "in", "and", "or", "not", "exists", "any", "some", "when", "then", "else", "case", "between", "like", "ilike", "to", "escape", "is", "union", "except", "intersect",
	"with", "materialized", "group", "filter", "sets", "rollup", "cube", "limit", "offset", "lateral", "interval", "array", "operator", "exclude",
	// types that take a length
	"varchar", "char", "character", "varying", "numeric", "decimal", "dec", "float", "timestamp", "timestamptz", "time", "vector",
)

func toSet(names ...string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return set
}

// errRefusedFunction is errReadOnly for one of the refusedFunctions.
var errRefusedFunction = fmt.Errorf("%w: a function in it waits, reads a file or reaches outside the database", errReadOnly)

// callsRefused reports whether a statement can call one of the refusedFunctions, whatever stands before its name.
func (words sqlWords) callsRefused() bool {
	for i := range words {
		if words[i].sign("(") && !words.namesColumns(i) && words[max(i-1, 0):i+1].called(func(name string) bool { return refusedFunctions[name] }) {
			return true
		}
	}
	return false
}

// calledNames gives the functions a statement calls, and those of them that are not known to be harmless.
func (words sqlWords) calledNames() (names, unknown []string) {
	for i := range words {
		name, after := words.at(i-1), words.at(i-2)
		if !words[i].sign("(") || name.kind != kindWord && name.kind != kindName || words.namesColumns(i) || name.kind == kindWord && !after.sign(".") && beforeBrackets[name.text] {
			continue
		}
		called := name.text
		if !name.exact || name.glued {
			called = "<unreadable name>"
		}
		names = append(names, called)
		if !safeFunctions[called] || after.sign(".") && !words.at(i-3).is("pg_catalog") {
			unknown = append(unknown, called)
		}
	}
	return names, unknown
}

// planTells reports whether the plan shows all that a statement's functions read. It does for a function somebody made in SQL, which RisingWave writes out in the plan. One in another language may read anything, and RisingWave calls it in place of its own of the same name.
func planTells(ctx context.Context, tx pgx.Tx, statement string, words sqlWords, planned string) (bool, error) {
	if words.callsMade(statement, planned) {
		return false, nil
	}
	planned = strings.ToLower(planned)
	names, unknown := words.calledNames()
	rows, err := tx.Query(ctx, "SELECT name, language FROM rw_catalog.rw_functions")
	if err != nil {
		return false, fmt.Errorf("listing functions: %w", err)
	}
	inSQL, other := map[string]bool{}, map[string]bool{}
	var name, language string
	if _, err := pgx.ForEachRow(rows, []any{&name, &language}, func() error {
		if strings.EqualFold(language, "sql") {
			inSQL[strings.ToLower(name)] = true
		} else {
			other[strings.ToLower(name)] = true
		}
		return nil
	}); err != nil {
		return false, fmt.Errorf("listing functions: %w", err)
	}
	// A view or a function in SQL can call one that the statement doesn't name. The plan has another word for those that give a table, those among VALUES and aggregates
	if strings.Contains(planned, "userdefined") || callsName(planned, "udaf") {
		return false, nil
	}
	for n := range other {
		if callsName(planned, n) {
			return false, nil
		}
	}
	return !slices.ContainsFunc(names, func(n string) bool { return other[n] }) && !slices.ContainsFunc(unknown, func(n string) bool { return !inSQL[n] }), nil
}

// smallInPlans are the aggregates and window functions, which a plan writes in small letters. It writes RisingWave's other functions as in DateTrunc(.
var smallInPlans = toSet(
	"count", "sum", "sum0", "avg", "min", "max", "array_agg", "string_agg", "bool_and", "bool_or", "bit_and", "bit_or", "bit_xor", "stddev_pop", "stddev_samp", "var_pop", "var_samp", "jsonb_agg", "jsonb_object_agg",
	"percentile_cont", "percentile_disc", "mode", "approx_count_distinct", "approx_percentile", "arg_min", "arg_max", "first_value", "last_value", "grouping", "row_number", "rank", "dense_rank", "lag", "lead",
	// what a plan has for columns that a primary key in GROUP BY settles
	"internal_last_seen_value",
)

var (
	plannedCall = regexp.MustCompile(`([\p{L}\p{N}_$]+)\(`)
	// plannedClause is what follows an aggregate, as in sum(o.id) filter( or string_agg(o.a order_by(
	plannedClause = regexp.MustCompile(`([\p{Ll}\p{N}_)] )(?:filter|order_by)\(`)
	plannedType   = regexp.MustCompile(`:\p{Lu}`)
)

// callsMade reports whether a plan has the name of a function that somebody made, which rw_functions keeps from a user who may only read. One whose name has a capital in front looks like RisingWave's own.
func (words sqlWords) callsMade(statement, planned string) bool {
	// Plans don't escape the quotes in a text, so only the statement's own texts are left out, and none that could reach from one text of the plan to the next, past the type that ends each
	if !slices.ContainsFunc(words, func(w sqlWord) bool { return w.kind == kindName && strings.Contains(w.text, "'") }) {
		for _, w := range words {
			if w.kind != kindText {
				continue
			}
			text, plain := strings.CutPrefix(strings.TrimSuffix(statement[w.from:w.to], "'"), "'")
			if plain && strings.Contains(text, "(") && !strings.ContainsAny(text, `'"`) && !plannedType.MatchString(text) {
				planned = strings.NewReplacer("'"+text+"':", "'':", `Utf8("`+text+`")`, "").Replace(planned)
			}
		}
	}
	planned = plannedClause.ReplaceAllString(planned, "$1(")
	return slices.ContainsFunc(plannedCall.FindAllStringSubmatch(planned, -1), func(call []string) bool {
		first, _ := utf8.DecodeRuneInString(call[1])
		return !unicode.IsUpper(first) && !smallInPlans[call[1]]
	})
}

// callsName reports whether a plan in small letters holds the name before a bracket, and not as the end of a longer one.
func callsName(planned, name string) bool {
	for {
		i := strings.Index(planned, name+"(")
		if i < 0 {
			return false
		}
		if before, _ := utf8.DecodeLastRuneInString(planned[:i]); i == 0 || before != '_' && !unicode.IsLetter(before) && !unicode.IsDigit(before) {
			return true
		}
		planned = planned[i+1:]
	}
}

// namesColumns reports whether the brackets that open at i belong to a type or to a name that is being given, so that nothing is called.
func (words sqlWords) namesColumns(i int) bool {
	before := words.at(i - 2)
	if before.is("as") {
		return true
	}
	if before.sign(")") {
		// A call can follow DISTINCT ON (a) and OPERATOR(pg_catalog.+)
		return !words.at(words.opens(i-2)-1).is("on", "operator")
	}
	if !before.sign(",") && !before.is("with", "recursive") {
		return false
	}
	for i++; i < len(words) && !words[i].sign("("); i++ {
		if words[i].sign(")") {
			// AS (, AS MATERIALIZED ( or AS NOT MATERIALIZED (, with a query in the brackets. Without one it is an alias after a call
			j := i + 2
			if words.at(j).is("not") {
				j++
			}
			if words.at(j).is("materialized") {
				j++
			}
			// Columns can be called select, values and with
			if after := words.at(j + 2); after.sign(")") || after.sign(",") {
				return false
			}
			return words.at(i+1).is("as") && words.at(j).sign("(") && (words.at(j+1).is("select", "with", "values", "table") || words.at(j+1).sign("("))
		}
	}
	return false
}

// opens is where the bracket that closes at i was opened.
func (words sqlWords) opens(i int) int {
	depth := 0
	for ; i >= 0; i-- {
		if words[i].sign(")") {
			depth++
		}
		if words[i].sign("(") {
			depth--
		}
		if depth == 0 {
			return i
		}
	}
	return -1
}
