package sqlite

import "strings"

// callOpcodes are the opcodes that call a function, with its name in P4.
var callOpcodes = map[string]bool{"Function": true, "PureFunc": true, "AggStep": true, "AggStep1": true, "AggInverse": true, "AggValue": true, "AggFinal": true}

// safeFunctions are the engine's functions that compute from their arguments alone. A database file can bring none of its own, so what is not here, such as rtreecheck, which reads the table it is told, is one a later engine brings.
var safeFunctions = toSet(
	// aggregates and window functions
	"avg", "count", "group_concat", "max", "min", "string_agg", "sum", "total", "median", "percentile", "percentile_cont", "percentile_disc",
	"cume_dist", "dense_rank", "first_value", "lag", "last_value", "lead", "nth_value", "ntile", "percent_rank", "rank", "row_number",
	// strings and choices
	"char", "coalesce", "concat", "concat_ws", "format", "glob", "hex", "if", "ifnull", "iif", "instr", "length", "like", "likelihood", "likely", "lower", "ltrim", "nullif", "octet_length", "printf", "quote", "replace", "rtrim", "soundex", "substr", "substring",
	"subtype", "trim", "typeof", "unhex", "unicode", "unistr", "unistr_quote", "unlikely", "upper", "zeroblob",
	// numbers
	"abs", "acos", "acosh", "asin", "asinh", "atan", "atan2", "atanh", "ceil", "ceiling", "cos", "cosh", "degrees", "exp", "floor", "ln", "log", "log10", "log2", "mod", "pi", "pow", "power", "radians", "random", "randomblob", "round", "sign", "sin", "sinh", "sqrt", "tan", "tanh", "trunc",
	// dates and times
	"current_date", "current_time", "current_timestamp", "date", "datetime", "julianday", "strftime", "time", "timediff", "unixepoch",
	// json
	"->", "->>", "json", "json_array", "json_array_insert", "json_array_length", "json_error_position", "json_extract", "json_group_array", "json_group_object", "json_insert", "json_object", "json_patch", "json_pretty", "json_quote", "json_remove", "json_replace", "json_set", "json_type", "json_valid",
	"jsonb", "jsonb_array", "jsonb_array_insert", "jsonb_extract", "jsonb_group_array", "jsonb_group_object", "jsonb_insert", "jsonb_object", "jsonb_patch", "jsonb_remove", "jsonb_replace", "jsonb_set",
	// shapes
	"geopoly_area", "geopoly_bbox", "geopoly_blob", "geopoly_ccw", "geopoly_contains_point", "geopoly_group_bbox", "geopoly_json", "geopoly_overlap", "geopoly_regular", "geopoly_svg", "geopoly_within", "geopoly_xform",
	// what the engine is and what this connection did, which is nothing
	"changes", "last_insert_rowid", "sqlite_compileoption_get", "sqlite_compileoption_used", "sqlite_source_id", "sqlite_version", "total_changes",
)

func toSet(names ...string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return set
}

// harmlessCall reports whether a call as the bytecode writes it, such as lower(1), is to one of the safeFunctions.
func harmlessCall(call string) bool {
	name, _, _ := strings.Cut(call, "(")
	return safeFunctions[strings.ToLower(name)]
}
