package mssql

import (
	"fmt"
	"strings"
)

// safeFunctions are built-ins that compute from their arguments, or tell who asks and what a name or a number stands for. None of them reads a table or a file. A statement that calls any other built-in may read what its plan doesn't show, such as the statements of other sessions.
var safeFunctions = toSet(
	// aggregates and window functions
	"any_value", "approx_count_distinct", "approx_percentile_cont", "approx_percentile_disc", "avg", "checksum_agg", "count", "count_big", "grouping", "grouping_id", "max", "min", "product", "stdev", "stdevp", "string_agg", "sum", "var", "varp",
	"cume_dist", "first_value", "lag", "last_value", "lead", "percentile_cont", "percentile_disc", "percent_rank", "dense_rank", "ntile", "rank", "row_number",
	// strings
	"ascii", "base64_decode", "base64_encode", "char", "charindex", "concat", "concat_ws", "difference", "format", "left", "len", "lower", "ltrim", "nchar", "patindex", "quotename", "replace", "replicate", "reverse", "right", "rtrim",
	"soundex", "space", "str", "string_escape", "string_split", "stuff", "substring", "translate", "trim", "unicode", "unistr", "upper", "parsename", "formatmessage", "datalength",
	"edit_distance", "edit_distance_similarity", "jaro_winkler_distance", "jaro_winkler_similarity",
	"regexp_count", "regexp_instr", "regexp_like", "regexp_matches", "regexp_replace", "regexp_split_to_table", "regexp_substr",
	// numbers
	"abs", "acos", "asin", "atan", "atn2", "ceiling", "cos", "cot", "degrees", "exp", "floor", "log", "log10", "pi", "power", "radians", "rand", "round", "sign", "sin", "sqrt", "square", "tan",
	"greatest", "least", "generate_series", "bit_count", "get_bit", "left_shift", "right_shift", "set_bit",
	// dates and times
	"current_timezone", "current_timezone_id", "dateadd", "date_bucket", "datediff", "datediff_big", "datefromparts", "datename", "datepart", "datetime2fromparts", "datetimefromparts", "datetimeoffsetfromparts", "datetrunc", "day", "eomonth", "getdate",
	"getutcdate", "isdate", "month", "smalldatetimefromparts", "switchoffset", "sysdatetime", "sysdatetimeoffset", "sysutcdatetime", "timefromparts", "todatetimeoffset", "year",
	// json, vectors
	"isjson", "json_array", "json_arrayagg", "json_contains", "json_modify", "json_object", "json_objectagg", "json_path_exists", "json_query", "json_value", "openjson", "vector_distance", "vector_norm", "vector_normalize", "vectorproperty",
	// conversions and choices
	"cast", "convert", "parse", "try_cast", "try_convert", "try_parse", "choose", "coalesce", "iif", "isnull", "isnumeric", "nullif", "collationproperty", "tertiary_weights", "sql_variant_property",
	"binary_checksum", "checksum", "compress", "decompress", "hashbytes", "decryptbypassphrase", "encryptbypassphrase", "crypt_gen_random", "rowcount_big", "newid",
	// who asks, and what a name or a number stands for
	"app_name", "db_id", "db_name", "host_id", "host_name", "object_id", "object_name", "object_schema_name", "original_db_name", "original_login", "schema_id", "schema_name", "serverproperty", "suser_id", "suser_name", "suser_sid", "suser_sname",
	"col_length", "col_name", "session_context", "type_id", "type_name", "user_id", "user_name", "has_dbaccess", "has_perms_by_name", "is_member", "is_rolemember", "is_srvrolemember",
	// the names of ODBC, as in {fn NOW()}
	"atan2", "bit_length", "char_length", "character_length", "curdate", "curtime", "database", "dayname", "dayofmonth", "dayofweek", "dayofyear", "extract", "hour", "ifnull", "insert", "lcase", "length", "locate", "minute", "mod", "monthname", "now", "octet_length", "position", "quarter", "repeat", "second",
	"timestampadd", "timestampdiff", "truncate", "ucase", "user", "week",
	// search conditions, whose table is in the plan
	"contains", "freetext",
)

// refusedFunctions read files on the server's disks or in storage. A grant on tables is not about any of that, so nobody runs them.
var refusedFunctions = toSet(
	"fn_get_audit_file", "fn_get_audit_file_v2", "fn_trace_gettable", "fn_xe_file_target_read_file", "fn_msxe_read_event_stream", "fn_dump_dblog", "dm_os_file_exists", "dm_os_enumerate_filesystem",
)

// beforeBrackets are words that an opening bracket can follow without a call.
var beforeBrackets = toSet(
	"select", "all", "distinct", "top", "from", "join", "apply", "where", "having", "by", "on", "as", "over", "values", "in", "and", "or", "not", "exists", "any", "some", "when", "then", "else", "case", "between", "like", "escape", "is", "union", "except", "intersect",
	"with", "group", "within", "pivot", "unpivot", "sets", "rollup", "cube", "option", "offset", "next", "first", "for", "tablesample", "repeatable", "xmlnamespaces", "match", "zone", "percent", "ties", "using", "if", "end",
	// what FOR XML and FOR JSON take
	"path", "raw", "root", "xmlschema",
	// the hint that names an index
	"index",
	// types that take a length
	"varchar", "nvarchar", "varbinary", "binary", "decimal", "dec", "numeric", "float", "datetime2", "datetimeoffset", "time", "vector",
)

// tableHints can stand in brackets right after a table's name, without WITH.
var tableHints = toSet("nolock", "readuncommitted", "readcommitted", "readcommittedlock", "readpast", "nowait", "rowlock", "snapshot", "noexpand", "forcescan", "forceseek")

func toSet(names ...string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return set
}

// narrow writes the wide letters that a collation can take for the plain ones as those.
func narrow(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 0xff01 && r <= 0xff5e {
			return r - 0xfee0
		}
		return r
	}, name)
}

// errRefusedFunction is errReadOnly for one of the refusedFunctions.
var errRefusedFunction = fmt.Errorf("%w: a function in it reads a file", errReadOnly)

// callsRefused reports whether a statement can call one of the refusedFunctions, whatever stands before its name.
func (words sqlWords) callsRefused() bool {
	for i := range words {
		if words[i].sign("(") && !words.namesColumns(i) && words[max(i-1, 0):i+1].called(func(name string) bool { return refusedFunctions[narrow(name)] }) {
			return true
		}
	}
	return false
}

// withoutModels leaves out the USE of AI_GENERATE_EMBEDDINGS(a USE MODEL b), which changes no database.
func (words sqlWords) withoutModels() sqlWords {
	var kept sqlWords
	for i := range words {
		if words[i].is("use") && words.at(i+1).is("model") && words.inBracketsOf(i, "ai_generate_embeddings") {
			continue
		}
		kept = append(kept, words[i])
	}
	return kept
}

// inBracketsOf reports whether the innermost brackets around i are those of a call of the function.
func (words sqlWords) inBracketsOf(i int, function string) bool {
	for i--; i >= 0; i-- {
		if words[i].sign(")") {
			i = words.opens(i)
		} else if words[i].sign("(") {
			return words.at(i - 1).is(function)
		}
	}
	return false
}

// opaqueCalls gives the built-ins a statement calls that are not known to be harmless. Functions that people made have a schema before their name, and the plan tells of those.
func (words sqlWords) opaqueCalls() []string {
	var calls []string
	for i := range words {
		name, after := words.at(i-1), words.at(i-2)
		if !words[i].sign("(") || name.kind != kindWord && name.kind != kindName || words.namesColumns(i) || words.hintsAt(i) || words.seeksAt(i) {
			continue
		}
		// A method, as in (…).value('.', 'int') and geography::Point(1, 2, 3)
		if after.sign(".") && words.at(i-3).sign(")") || after.sign(":") && words.at(i-4).is("geography", "geometry", "hierarchyid") {
			continue
		}
		if schema := words.at(i - 3); after.sign(".") && (schema.kind == kindWord || schema.kind == kindName) && schema.exact && !schema.glued && narrow(schema.text) != "sys" {
			continue
		}
		plain := name.exact && !name.glued && !after.sign(".")
		if !plain || !safeFunctions[name.text] && !beforeBrackets[name.text] {
			calls = append(calls, name.text)
		}
	}
	return calls
}

// hintsAt reports whether the brackets that open at i hold hints for the table named before them, as in orders (NOLOCK).
func (words sqlWords) hintsAt(i int) bool {
	name, schema := words.at(i-1), words.at(i-3)
	if !words.inFrom(i-1) || strings.HasPrefix(name.text, "fn_") || !name.exact || words.at(i-2).sign(".") && (!schema.exact || narrow(schema.text) == "sys") {
		return false
	}
	for i++; words.at(i).kind == kindWord && tableHints[words.at(i).text]; i += 2 {
		if words.at(i + 1).sign(")") {
			return true
		}
		if !words.at(i + 1).sign(",") {
			return false
		}
	}
	return false
}

// seeksAt reports whether the brackets that open at i are those of the hint WITH (FORCESEEK (index (column))).
func (words sqlWords) seeksAt(i int) bool {
	hint := func(j int) bool { return words.at(j).is("forceseek") && words.inBracketsOf(j, "with") }
	return hint(i-1) || words.at(i-2).sign("(") && hint(i-3)
}

// inFrom reports whether the word at i stands in a FROM clause, where a table can and a function that gives one value can't.
func (words sqlWords) inFrom(i int) bool {
	from := false
	for ; i >= 0; i-- {
		switch w := words[i]; {
		case w.sign(")"):
			i = words.opens(i)
		case w.sign("("):
			return false
		case w.is("select"):
			return from
		case from:
		case w.is("from", "join"):
			// IS DISTINCT FROM compares
			if words.at(i - 1).is("distinct") {
				return false
			}
			from = true
		case w.is("where", "on", "group", "having", "order", "by", "option", "for", "like", "in"):
			return false
		}
	}
	return false
}

// namesColumns reports whether the brackets that open at i belong to a type or to a name that is being given, so that nothing is called.
func (words sqlWords) namesColumns(i int) bool {
	before := words.at(i - 2)
	if before.is("as") {
		return true
	}
	if before.sign(")") {
		// A call can follow TOP (5)
		return !words.at(words.opens(i-2) - 1).is("top")
	}
	if !before.sign(",") && !before.is("with") {
		return false
	}
	for i++; i < len(words) && !words[i].sign("("); i++ {
		if words[i].sign(")") {
			return words.at(i+1).is("as") && words.at(i+2).sign("(")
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
