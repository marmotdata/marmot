package mysql

import "slices"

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
	// numbers
	"abs", "ceil", "ceiling", "floor", "round", "truncate", "mod", "pow", "power", "sqrt", "exp",
	"ln", "log", "log2", "log10", "sign", "pi", "degrees", "radians", "rand", "greatest", "least", "conv",
	// dates and times
	"now", "curdate", "current_date", "curtime", "current_time", "current_timestamp", "sysdate",
	"date", "time", "year", "month", "day", "dayofweek", "dayofyear", "dayofmonth", "dayname",
	"monthname", "week", "weekday", "weekofyear", "quarter", "hour", "minute", "second", "microsecond",
	"date_add", "date_sub", "adddate", "subdate", "datediff", "timediff", "timestampdiff", "timestampadd",
	"date_format", "time_format", "str_to_date", "from_unixtime", "unix_timestamp", "last_day", "extract",
	"period_add", "period_diff", "to_days", "from_days", "makedate", "maketime", "sec_to_time", "time_to_sec",
	"utc_date", "utc_time", "utc_timestamp",
	// json
	"json_extract", "json_unquote", "json_object", "json_array", "json_array_append", "json_array_insert",
	"json_insert", "json_replace", "json_set", "json_remove", "json_merge", "json_merge_patch",
	"json_merge_preserve", "json_type", "json_valid", "json_depth", "json_length", "json_keys",
	"json_contains", "json_contains_path", "json_search", "json_quote", "json_pretty", "json_overlaps",
	"json_schema_valid",
	// keywords and type conversions that deparse like calls
	"if", "ifnull", "nullif", "coalesce", "isnull", "cast", "convert", "binary", "row", "uuid",
	"crc32", "compress", "uncompress", "inet_aton", "inet_ntoa", "inet6_aton", "inet6_ntoa", "is_ipv4", "is_ipv6",
)

func toSet(names ...string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return set
}

// needBracket are the built-ins that are called only with the bracket right after their name. With a blank between them a stored function of that name is. Measured on MySQL 8.4 for every name in safeFunctions.
var needBracket = toSet(
	"adddate", "bit_and", "bit_or", "bit_xor", "cast", "count", "curdate", "curtime", "date_add", "date_sub", "extract", "group_concat", "json_arrayagg", "json_objectagg", "max", "mid", "min", "now",
	"position", "std", "stddev", "stddev_pop", "stddev_samp", "subdate", "substr", "substring", "sum", "sysdate", "trim", "var_pop", "var_samp", "variance",
)

// beforeBrackets are reserved words that an opening bracket can follow without a call. MySQL lets no function have such a name outside quotes.
var beforeBrackets = toSet(
	"select", "all", "distinct", "from", "join", "straight_join", "partition", "match", "where", "having", "by", "on", "using", "as", "over", "values", "in", "and", "or", "xor", "not", "exists",
	"when", "then", "else", "case", "between", "like", "regexp", "rlike", "is", "div", "mod", "union", "except", "intersect", "with", "limit", "interval", "index", "key", "lateral",
	"if", "left", "right", "replace", "insert", "repeat", "char", "convert", "binary",
)

// opaqueCalls returns the statement's calls to functions that are not known
// to be safe, scanning the statement text itself rather than the plan,
// because MySQL's EXPLAIN FORMAT=JSON does not surface a function used only
// in the select list the way it surfaces one used in a condition.
func opaqueCalls(statement string) []string {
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
		safe := schema == "" && name.kind == kindWord && name.exact && (safeFunctions[name.text] && (name.to == words[i].from || !needBracket[name.text]) || beforeBrackets[name.text])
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
