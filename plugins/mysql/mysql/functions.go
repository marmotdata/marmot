package mysql

import (
	"fmt"
	"slices"
)

// safeFunctions are built-ins that compute from their arguments alone. None
// of them reads a table or a file, so a statement calling only these reads
// nothing beyond the tables in its plan. Anything not listed, including
// every stored function, is treated as able to read data the plan cannot
// see, because a stored function's body can run a query of its own.
var safeFunctions = toSet(
	// aggregates and window functions
	"count", "sum", "avg", "min", "max", "group_concat", "std", "stddev", "stddev_pop", "stddev_samp",
	"variance", "var_pop", "var_samp", "bit_and", "bit_or", "bit_xor", "json_arrayagg", "json_objectagg",
	"row_number", "rank", "dense_rank", "percent_rank", "cume_dist", "ntile", "lag", "lead",
	"first_value", "last_value", "nth_value", "grouping",
	// strings
	"lower", "upper", "length", "char_length", "character_length", "octet_length", "bit_length",
	"substring", "substr", "mid", "trim", "ltrim", "rtrim", "replace", "concat", "concat_ws",
	"left", "right", "lpad", "rpad", "locate", "position", "instr", "strcmp", "format", "reverse",
	"repeat", "space", "ascii", "ord", "char", "hex", "unhex", "md5", "sha1", "sha2", "soundex",
	"elt", "field", "insert", "quote", "to_base64", "from_base64",
	"lcase", "ucase", "bin", "oct", "find_in_set", "substring_index", "export_set", "make_set", "weight_string",
	"regexp_instr", "regexp_like", "regexp_replace", "regexp_substr", "extractvalue", "updatexml",
	// numbers
	"abs", "ceil", "ceiling", "floor", "round", "truncate", "mod", "pow", "power", "sqrt", "exp",
	"ln", "log", "log2", "log10", "sign", "pi", "degrees", "radians", "rand", "greatest", "least", "conv",
	"sin", "cos", "tan", "cot", "asin", "acos", "atan", "atan2", "bit_count", "format_bytes", "format_pico_time",
	// dates and times
	"now", "curdate", "current_date", "curtime", "current_time", "current_timestamp", "sysdate",
	"date", "time", "year", "month", "day", "dayofweek", "dayofyear", "dayofmonth", "dayname",
	"monthname", "week", "weekday", "weekofyear", "quarter", "hour", "minute", "second", "microsecond",
	"date_add", "date_sub", "adddate", "subdate", "datediff", "timediff", "timestampdiff", "timestampadd",
	"date_format", "time_format", "str_to_date", "from_unixtime", "unix_timestamp", "last_day", "extract",
	"period_add", "period_diff", "to_days", "from_days", "makedate", "maketime", "sec_to_time", "time_to_sec",
	"utc_date", "utc_time", "utc_timestamp", "timestamp", "yearweek", "to_seconds", "addtime", "subtime", "get_format", "localtime", "localtimestamp",
	// CONVERT_TZ looks the names of time zones up in the server's own tables
	"convert_tz",
	// json
	"json_extract", "json_unquote", "json_object", "json_array", "json_array_append", "json_array_insert",
	"json_insert", "json_replace", "json_set", "json_remove", "json_merge", "json_merge_patch",
	"json_merge_preserve", "json_type", "json_valid", "json_depth", "json_length", "json_keys",
	"json_contains", "json_contains_path", "json_search", "json_quote", "json_pretty", "json_overlaps",
	"json_schema_valid", "json_schema_validation_report", "json_storage_free", "json_storage_size", "json_value",
	// places and shapes
	"geomcollection", "geometrycollection", "linestring", "multilinestring", "multipoint", "multipolygon", "point", "polygon",
	"st_dimension", "st_envelope", "st_geometrytype", "st_isempty", "st_issimple", "st_srid", "st_contains", "st_crosses", "st_disjoint", "st_distance", "st_equals", "st_frechetdistance", "st_hausdorffdistance",
	"st_intersects", "st_overlaps", "st_touches", "st_within", "st_buffer", "st_buffer_strategy", "st_convexhull", "st_difference", "st_geometryn", "st_intersection", "st_lineinterpolatepoint", "st_lineinterpolatepoints",
	"st_numgeometries", "st_pointatdistance", "st_symdifference", "st_transform", "st_union", "st_endpoint", "st_isclosed", "st_length", "st_numpoints", "st_pointn", "st_startpoint",
	"mbrcontains", "mbrcoveredby", "mbrcovers", "mbrdisjoint", "mbrequals", "mbrintersects", "mbroverlaps", "mbrtouches", "mbrwithin",
	"st_asgeojson", "st_collect", "st_distance_sphere", "st_geohash", "st_geomfromgeojson", "st_isvalid", "st_latfromgeohash", "st_longfromgeohash", "st_makeenvelope", "st_pointfromgeohash", "st_simplify", "st_validate",
	"st_latitude", "st_longitude", "st_x", "st_y", "st_area", "st_centroid", "st_exteriorring", "st_interiorringn", "st_numinteriorrings",
	"st_asbinary", "st_astext", "st_geomcollfromwkb", "st_geomfromwkb", "st_linefromwkb", "st_mlinefromwkb", "st_mpointfromwkb", "st_mpolyfromwkb", "st_pointfromwkb", "st_polyfromwkb", "st_swapxy",
	"st_geomcollfromtext", "st_geomfromtext", "st_linefromtext", "st_mlinefromtext", "st_mpointfromtext", "st_mpolyfromtext", "st_pointfromtext", "st_polyfromtext",
	// their other names
	"st_aswkt", "st_aswkb", "st_geometryfromtext", "st_geomcollfromtxt", "st_geometrycollectionfromtext", "st_linestringfromtext", "st_multilinestringfromtext", "st_multipointfromtext", "st_multipolygonfromtext", "st_polygonfromtext", "st_geometryfromwkb", "st_geometrycollectionfromwkb", "st_linestringfromwkb", "st_multilinestringfromwkb",
	"st_multipointfromwkb", "st_multipolygonfromwkb", "st_polygonfromwkb",
	// what the connection and the server are called
	"charset", "coercibility", "collation", "connection_id", "current_role", "current_user", "database", "icu_version", "schema", "session_user", "system_user", "user", "version",
	// keywords and type conversions that deparse like calls
	"if", "ifnull", "nullif", "coalesce", "isnull", "cast", "convert", "binary", "row", "uuid",
	"crc32", "compress", "uncompress", "inet_aton", "inet_ntoa", "inet6_aton", "inet6_ntoa", "is_ipv4", "is_ipv6",
	"any_value", "name_const", "is_ipv4_compat", "is_ipv4_mapped", "is_uuid", "bin_to_uuid", "uuid_to_bin", "aes_decrypt", "aes_encrypt", "sha", "random_bytes", "uncompressed_length",
	"statement_digest", "statement_digest_text",
)

func toSet(names ...string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return set
}

// refusedFunctions read or write files, wait, lock, or reach another server or the machine. Neither the read-only transaction nor a grant on tables is about any of that, so nobody runs them. The later ones are loadable, from the SPIDER, CONNECT and Mroonga engines and from lib_mysqludf_sys, and Aurora's call Lambda.
var refusedFunctions = toSet(
	"load_file", "sleep", "benchmark", "get_lock", "release_lock", "release_all_locks",
	"master_pos_wait", "source_pos_wait", "master_gtid_wait", "wait_for_executed_gtid_set", "wait_until_sql_thread_after_gtids", "wsrep_sync_wait_upto_gtid",
	"spider_direct_sql", "spider_bg_direct_sql", "spider_copy_tables", "spider_flush_table_mon_cache", "spider_ping_table",
	"json_file", "jbin_file", "jfile_make", "jfile_convert", "jfile_bjson", "bson_file", "bbin_file", "bfile_make", "mroonga_command",
	"sys_exec", "sys_eval", "sys_get", "sys_set", "lambda_sync", "lambda_async",
)

// errRefusedFunction is errReadOnly for one of the refusedFunctions.
var errRefusedFunction = fmt.Errorf("%w: a function in it reads a file, waits, locks or reaches outside the database", errReadOnly)

// callsRefused reports whether a statement can call one of the refusedFunctions, whatever stands before its name.
func (words sqlWords) callsRefused() bool {
	for i := range words {
		// After AS or a closing bracket stands an alias
		if after := words.at(i - 2); !words[i].sign("(") || after.is("as") || after.sign(")") || words.namesQuery(i) {
			continue
		}
		if words[max(i-1, 0) : i+1].called(func(name string) bool { return refusedFunctions[name] }) {
			return true
		}
	}
	return false
}

// needBracket are the built-ins that are called only with the bracket right after their name. With a blank between them a stored function of that name is. Measured on MySQL 8.4 for every name in safeFunctions.
var needBracket = toSet(
	"adddate", "bit_and", "bit_or", "bit_xor", "cast", "count", "curdate", "curtime", "date_add", "date_sub", "extract", "group_concat", "json_arrayagg", "json_objectagg", "max", "mid", "min", "now",
	"position", "session_user", "st_collect", "std", "stddev", "stddev_pop", "stddev_samp", "subdate", "substr", "substring", "sum", "sysdate", "system_user", "trim", "var_pop", "var_samp", "variance",
)

// beforeBrackets are reserved words that an opening bracket can follow without a call. MySQL lets no function have such a name outside quotes.
var beforeBrackets = toSet(
	"select", "all", "distinct", "from", "join", "straight_join", "partition", "match", "where", "having", "by", "on", "using", "as", "over", "values", "in", "and", "or", "xor", "not", "exists",
	"when", "then", "else", "case", "between", "like", "regexp", "rlike", "is", "div", "mod", "union", "except", "intersect", "with", "limit", "interval", "index", "key", "lateral",
	"if", "left", "right", "replace", "insert", "repeat", "char", "convert", "binary",
	// types that take a length
	"decimal", "dec", "numeric", "float", "double", "int", "integer", "bigint", "smallint", "tinyint", "mediumint", "varchar", "varbinary",
)

// opaqueCalls returns the statement's calls to functions that are not known
// to be safe, scanning the statement text itself rather than the plan,
// because MySQL's EXPLAIN FORMAT=JSON does not surface a function used only
// in the select list the way it surfaces one used in a condition. A name in
// stored is that of a stored function, which MySQL calls once a release has
// dropped the built-in, as 26.10 did with md5 and sha1.
func opaqueCalls(statement string, stored map[string]bool) []string {
	words, err := syntax.read(statement)
	if err != nil {
		return []string{"<unreadable statement>"}
	}
	var calls []string
	for i := range words {
		// After AS or a closing bracket stands an alias or a type, and after ANY or SOME a query
		name, after := words.at(i-1), words.at(i-2)
		if !words[i].sign("(") || after.is("as") || after.sign(")") || name.is("any", "some") && words.at(i+1).is("select", "with", "values", "table") {
			continue
		}
		if words.startsEarlier(i) {
			calls = append(calls, "<unreadable name>")
			continue
		}
		if name.kind != kindWord && name.kind != kindName && (name.kind != kindText || name.text == "") {
			continue
		}
		if words.namesQuery(i) {
			continue
		}
		schema := ""
		if words.at(i - 2).sign(".") {
			schema = words.at(i-3).text + "."
		}
		// A built-in is called by its plain name. In quotes or in a schema the name can be that of a stored function
		safe := schema == "" && name.kind == kindWord && name.exact && (safeFunctions[name.text] && !stored[name.text] && (name.to == words[i].from || !needBracket[name.text]) || beforeBrackets[name.text])
		if called := schema + name.text; !safe && !slices.Contains(calls, called) {
			calls = append(calls, called)
		}
	}
	return calls
}

// startsEarlier reports whether the name before the bracket at i can begin further left, with a number or a dollar sign, which makes it another name, such as 7month or $abs.
func (words sqlWords) startsEarlier(i int) bool {
	name, before := words.at(i-1), words.at(i-2)
	return name.kind == kindNumber || name.sign("$") || name.glued || before.sign("$") && before.to == name.from
}

// namesQuery reports whether the brackets that open at i are the columns of a query that WITH names.
func (words sqlWords) namesQuery(i int) bool {
	before := words.at(i - 2)
	if !before.sign(",") && !before.is("with", "recursive") {
		return false
	}
	for i++; i < len(words) && !words[i].sign("("); i++ {
		if words[i].sign(")") {
			return words.at(i+1).is("as") && words.at(i+2).sign("(")
		}
	}
	return false
}
