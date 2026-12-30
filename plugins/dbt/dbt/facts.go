package dbt

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/rs/zerolog/log"
)

// Bounds on what one table's metadata lists, past what a person would write down for one.
const (
	maxListed      = 50
	maxValueLength = 40
	maxLineLength  = 300
)

// uniqueKey is a set of columns dbt tests to hold one row for each value. Tested is the day the test last passed, and empty when no result says it ran.
type uniqueKey struct {
	Columns []string `json:"columns"`
	Source  string   `json:"source"`
	Tested  string   `json:"tested,omitempty"`
}

// foreignKey is a relationships test in the shape every plugin that reads foreign keys uses, so what reads those reads this.
type foreignKey struct {
	Name              string   `json:"name"`
	Columns           []string `json:"columns"`
	ReferencedTable   string   `json:"referenced_table"`
	ReferencedColumns []string `json:"referenced_columns"`
	Source            string   `json:"source"`
	Tested            string   `json:"tested,omitempty"`
}

// acceptedValues is the list a column's accepted_values test allows. An empty value passes that test, so the list does not say the column is always filled.
type acceptedValues struct {
	Column string `json:"column"`
	Values []any  `json:"values"`
	Source string `json:"source"`
	Tested string `json:"tested,omitempty"`
}

// factSource is what each fact names as its source.
const factSource = "dbt"

// tableFacts gathers what a project says of one warehouse table.
type tableFacts struct {
	// unique and filled hold the day each column's unique and not_null test last passed.
	unique, filled map[string]string
	// broken are the tests of a key that failed, by what they test: a column can carry one test twice.
	broken map[string]bool
	// meant are the columns written down as unique in all rows, by how well that stands, and pointing the joins written down, whether or not a test shows them to be so. A contract's foreign key is declared as well, which leaves no doubt of its direction.
	meant      map[string]int
	declared   map[join]bool
	pointing   map[join]bool
	keys       []uniqueKey
	references []reference
	values     []acceptedValues
	metrics    []string
	usedBy     []string
	owners     []string
	ownersFrom string
	// history is whether a snapshot builds the table, which keeps the earlier rows of each thing beside the current one.
	history bool
}

// reference is a foreignKey with the join it is, to tell its direction once every test is read.
type reference struct {
	foreignKey
	join
}

// join is one column pointing to a column of the table with this MRN.
type join struct{ column, table, other string }

// facts is what the project's tests, metrics, exposures and owners say of each warehouse table, as metadata by the table's MRN.
func (s *Source) facts() map[string]map[string]any {
	s.columnNames, s.tables = nil, nil
	tables := map[string]*tableFacts{}
	at := func(mrn string) *tableFacts {
		if tables[mrn] == nil {
			tables[mrn] = &tableFacts{unique: map[string]string{}, filled: map[string]string{}, broken: map[string]bool{}, meant: map[string]int{}, pointing: map[join]bool{}, declared: map[join]bool{}}
		}
		return tables[mrn]
	}

	for id, node := range s.manifest.Nodes {
		if mrn, ok := s.tableMRN(id); ok && node.ResourceType == "snapshot" {
			at(mrn).history = true
		}
	}
	replaced := s.replacedTests()
	for _, id := range slices.Sorted(maps.Keys(s.manifest.Nodes)) {
		node := s.manifest.Nodes[id]
		if node.ResourceType == "test" && node.TestMetadata.V != nil {
			s.readTest(node, at, replaced)
		} else if mrn, ok := s.tableMRN(id); ok {
			for _, c := range contractKeys(node) {
				if column, ok := s.column(id, c); ok {
					at(mrn).mean(s.same(id, column), stands)
				}
			}
			s.readContractReferences(id, mrn, node, at)
		}
	}
	s.disabled = parseEach[[]ManifestNode]("disabled node", s.manifest.Disabled.V)
	for _, versions := range s.disabled {
		for _, node := range versions {
			if node.ResourceType == "test" && node.TestMetadata.V != nil {
				s.readMeant(node, at, doubted)
			}
		}
	}
	s.readOwners(at)
	s.readMetrics(at)
	s.readExposures(at)

	out := make(map[string]map[string]any, len(tables))
	for mrn, t := range tables {
		out[mrn] = t.metadata(mrn, tables)
	}
	return out
}

// contractKeys are the columns a model's contract makes a key each on its own.
func contractKeys(node ManifestNode) []string {
	var out []string
	single := func(c constraint) bool { return c.Type == "primary_key" || c.Type == "unique" }
	for _, c := range node.Constraints.V {
		if single(c) && len(c.Columns) == 1 {
			out = append(out, c.Columns[0])
		}
	}
	for name, column := range node.Columns {
		if slices.ContainsFunc(column.Constraints.V, single) {
			out = append(out, columnName(name, column))
		}
	}
	return out
}

func columnName(key string, column NodeColumn) string {
	name := cmp.Or(column.Name, key)
	if column.Quote.V {
		name = `"` + strings.Trim(name, `"`) + `"`
	}
	return name
}

// constraintTarget is a foreign key written as an expression, such as marts.customers (id), or without the columns, which means the table's key.
var constraintTarget = regexp.MustCompile(`(?i)^\s*(?:references\s+)?((?:"[^"]*"|\x60[^\x60]*\x60|\[[^\]]*\]|[^()\s"\x60])+)\s*(?:\(([^()]*)\))?`)

// readContractReferences adds the joins a model's contract writes down, and the keys they point to.
func (s *Source) readContractReferences(id, mrn string, node ManifestNode, at func(string) *tableFacts) {
	read := func(c constraint, columns []string) {
		if c.Type != "foreign_key" {
			return
		}
		// dbt writes the expression when the other form is not whole.
		to, toColumns := c.To.V, c.ToColumns.V
		if m := constraintTarget.FindStringSubmatch(c.Expression.V); m != nil && (to == "" || len(toColumns) == 0) {
			to, toColumns = m[1], strings.FieldsFunc(m[2], func(r rune) bool { return r == ',' })
		}
		if to == "" {
			return
		}
		target := s.namedTable(to)
		targetMRN, ok := s.tableMRN(target)
		if !ok {
			return
		}
		for i, name := range columns {
			column, known := s.column(id, name)
			if !known {
				continue
			}
			other := ""
			if len(toColumns) == len(columns) {
				if other, known = s.column(target, toColumns[i]); !known {
					continue
				}
				other = s.same(target, other)
			}
			at(mrn).declared[join{s.same(id, column), targetMRN, other}] = true
			if other != "" && len(columns) == 1 {
				at(targetMRN).mean(other, stands)
			}
		}
	}
	for _, c := range node.Constraints.V {
		read(c, c.Columns)
	}
	for key, column := range node.Columns {
		for _, c := range column.Constraints.V {
			read(c, []string{columnName(key, column)})
		}
	}
}

// namedTable is the node a ref, a source call or a table's name in the warehouse means, or empty when none or several tables could be meant.
func (s *Source) namedTable(name string) string {
	if call := refCall.FindStringSubmatch(name); call != nil {
		args := quotedArg.FindAllStringSubmatch(call[2], -1)
		if len(args) == 0 {
			return ""
		}
		last := args[len(args)-1]
		return s.resolveRef(name, s.tablesNamed(cmp.Or(last[1], last[2])))
	}
	parts := strings.Split(strings.ToLower(strings.NewReplacer(`"`, "", "`", "", "[", "", "]", "").Replace(name)), ".")
	slices.Reverse(parts)
	found, foundMRN := "", ""
	for _, id := range s.tablesNamed(parts[0]) {
		node, _ := s.lookupNode(id)
		place := []string{relationTable(node), node.Schema, node.Database}
		if len(parts) > len(place) || !slices.EqualFunc(parts, place[:len(parts)], strings.EqualFold) {
			continue
		}
		mrn, ok := s.tableMRN(id)
		if !ok || mrn == foundMRN {
			continue
		}
		if found != "" {
			return ""
		}
		found, foundMRN = id, mrn
	}
	return found
}

// tablesNamed are the ids of the models, seeds, snapshots and sources with a name, in dbt or in the warehouse.
func (s *Source) tablesNamed(name string) []string {
	if s.tables == nil {
		s.tables = map[string][]string{}
		for _, nodes := range []map[string]ManifestNode{s.manifest.Nodes, s.manifest.Sources} {
			for _, id := range slices.Sorted(maps.Keys(nodes)) {
				node := nodes[id]
				if !slices.Contains([]string{"model", "seed", "snapshot", "source"}, node.ResourceType) {
					continue
				}
				names := []string{strings.ToLower(node.Name), strings.ToLower(relationTable(node))}
				for _, n := range slices.Compact(names) {
					s.tables[n] = append(s.tables[n], id)
				}
			}
		}
	}
	return s.tables[strings.ToLower(name)]
}

// same is a column as it is compared with others of its table: as the warehouse spells it where catalog.json tells, else in lower case, as people write one column in two ways.
func (s *Source) same(id, column string) string {
	if len(s.builtColumns(id)) > 0 {
		return column
	}
	return strings.ToLower(column)
}

// How well a column written down as unique stands: a test of it that fails, only warns or is switched off still tells what was meant, and less than one that can be believed.
const (
	doubted = 1
	stands  = 2
)

// declares reports whether a contract holds this foreign key. One that leaves out the column means the other table's key, which may be any of its columns while none is known to be one.
func (t *tableFacts) declares(j join, target *tableFacts) bool {
	return t.declared[j] || t.declared[join{j.column, j.table, ""}] && (target == nil || len(target.meant) == 0 || target.meant[j.other] > 0)
}

func (t *tableFacts) mean(column string, how int) {
	t.meant[column] = max(how, t.meant[column])
}

// readMeant adds what a test tells its author holds to be a key or to point to one, whoever's test it is and however it ends.
func (s *Source) readMeant(test ManifestNode, at func(string) *tableFacts, how int) {
	kind, args := test.TestMetadata.V.Name, test.TestMetadata.V.Kwargs
	own := s.testedNode(test)
	if own == "" {
		model, _ := args["model"].(string)
		own = s.namedTable(model)
		// A package's test is of its own table, and one of the same name in the project is another.
		if node, _ := s.lookupNode(own); node.PackageName != test.PackageName {
			return
		}
	}
	mrn, ok := s.tableMRN(own)
	if !ok {
		return
	}
	text := func(key string) string { v, _ := args[key].(string); return v }
	columns := []string{cmp.Or(test.ColumnName.V, text("column_name"))}
	for _, key := range []string{"combination_of_columns", "column_names"} {
		if names, ok := args[key].([]any); ok {
			columns = nil
			for _, n := range names {
				name, _ := n.(string)
				columns = append(columns, name)
			}
		}
	}
	if len(columns) != 1 {
		return
	}
	column, ok := s.column(own, columns[0])
	if !ok {
		return
	}

	switch kind {
	case "unique", "expect_column_values_to_be_unique", "unique_combination_of_columns", "primary_key", "unique_key":
		if wholeTable(test, column) && (args["row_condition"] == nil || onlyFilled(text("row_condition"), column)) {
			at(mrn).mean(s.same(own, column), how)
		}
	case "relationships", "relationships_where", "foreign_key":
		to := cmp.Or(text("to"), text("pk_table_name"))
		target := s.pointedTo(test, own, to)
		if target == "" {
			target = s.namedTable(to)
		}
		targetMRN, ok := s.tableMRN(target)
		if other, known := s.column(target, cmp.Or(text("field"), text("pk_column_name"))); ok && known {
			at(mrn).pointing[join{s.same(own, column), targetMRN, s.same(target, other)}] = true
		}
	}
}

// dbtPackages are those that hold dbt's own tests, among them the adapters'. One left out here costs the facts of the tests it replaces.
var dbtPackages = []string{"dbt", "dbt_utils", "dbt_postgres", "dbt_redshift", "dbt_snowflake", "dbt_bigquery", "dbt_spark", "dbt_databricks", "dbt_duckdb", "dbt_athena", "dbt_trino", "dbt_clickhouse", "dbt_sqlserver", "dbt_fabric", "dbt_oracle", "dbt_mysql"}

// replacedTests are the kinds of test for which the project or a package has a macro that dbt's own test calls in place of its own. The test still names dbt's macro.
func (s *Source) replacedTests() map[string]bool {
	out := map[string]bool{}
	for id := range s.manifest.Macros {
		parts := strings.SplitN(id, ".", 3)
		if len(parts) != 3 || slices.Contains(dbtPackages, parts[1]) {
			continue
		}
		if _, kind, ok := strings.Cut(parts[2], "__test_"); ok {
			out[kind] = true
		}
	}
	return out
}

// readTest adds what one generic test says of its table. A test that fails, is switched off or looks at only some of the rows says nothing.
func (s *Source) readTest(test ManifestNode, at func(string) *tableFacts, replaced map[string]bool) {
	kind, args := test.TestMetadata.V.Name, test.TestMetadata.V.Kwargs
	own := s.testedNode(test)
	mrn, ok := s.tableMRN(own)
	tested, believed := s.standing(test)
	// What is unique now seldom stays so in a snapshot, so a test of its key counts only once it has passed.
	if ok && tested == "" && !slices.Contains([]string{"accepted_values", "relationships"}, kind) && at(mrn).history {
		believed = false
	}
	how := doubted
	if believed {
		how = stands
	}
	s.readMeant(test, at, how)
	if !ok {
		return
	}
	named, _ := args["column_name"].(string)
	column, known := s.column(own, cmp.Or(test.ColumnName.V, named))

	to, _ := args["to"].(string)
	field, _ := args["field"].(string)
	target := s.pointedTo(test, own, to)
	targetMRN, _ := s.tableMRN(target)
	other, otherKnown := s.column(target, field)

	switch namespace := test.TestMetadata.V.Namespace; {
	case namespace == "" || namespace == "dbt":
	case namespace == "dbt_utils" && kind == "unique_combination_of_columns":
	default:
		return
	}
	// A project's own test of a built-in name runs in its place, and only its macro tells.
	if replaced[kind] || slices.ContainsFunc(test.DependsOn.Macros, func(macro string) bool {
		return strings.HasSuffix(macro, ".test_"+kind) && !strings.HasPrefix(macro, "macro.dbt.") && !strings.HasPrefix(macro, "macro.dbt_utils.")
	}) {
		return
	}
	columns := s.combination(own, args)
	if s.failed(test) {
		switch {
		case kind == "unique_combination_of_columns":
			at(mrn).broken[testOf("unique", columns...)] = true
		case known:
			at(mrn).broken[testOf(kind, column)] = true
		}
	}
	if !believed || !wholeTable(test, column) {
		return
	}

	switch kind {
	case "unique_combination_of_columns":
		if len(columns) > 0 {
			at(mrn).keys = append(at(mrn).keys, uniqueKey{Columns: columns, Source: factSource, Tested: tested})
		}
	case "unique":
		if known {
			at(mrn).unique[column] = max(tested, at(mrn).unique[column])
		}
	case "not_null":
		if known {
			at(mrn).filled[column] = max(tested, at(mrn).filled[column])
		}
	case "accepted_values":
		if values, ok := shortValues(args["values"], args["quote"] == false); ok && known {
			at(mrn).values = append(at(mrn).values, acceptedValues{Column: column, Values: values, Source: factSource, Tested: tested})
		}
	case "relationships":
		if target == "" || !known || !otherKnown || s.isEphemeral(target) || own == target && column == other {
			return
		}
		at(mrn).references = append(at(mrn).references, reference{join: join{s.same(own, column), targetMRN, s.same(target, other)}, foreignKey: foreignKey{
			Name: test.Name, Columns: []string{column}, ReferencedTable: s.relationName(target, own), ReferencedColumns: []string{other}, Source: factSource, Tested: tested,
		}})
	}
}

// combination is the columns a unique_combination_of_columns test names, or none when one of them isn't known.
func (s *Source) combination(own string, args map[string]any) []string {
	names, _ := args["combination_of_columns"].([]any)
	var columns []string
	for _, n := range names {
		name, _ := n.(string)
		c, ok := s.column(own, name)
		if !ok {
			return nil
		}
		columns = append(columns, c)
	}
	return columns
}

// testOf names a test of columns, in whichever order it lists them.
func testOf(kind string, columns ...string) string {
	return kind + "\x00" + strings.Join(slices.Sorted(slices.Values(columns)), "\x00")
}

// failed reports whether a test ran and found rows that break it.
func (s *Source) failed(test ManifestNode) bool {
	result, ran := s.testResults[test.UniqueID]
	return ran && (result.Failures > 0 || slices.Contains([]string{"fail", "warn"}, strings.ToLower(result.Status)))
}

// metadata is the facts in the form an asset carries them.
func (t *tableFacts) metadata(mrn string, tables map[string]*tableFacts) map[string]any {
	out := map[string]any{}

	keys := t.keys
	for _, c := range slices.Sorted(maps.Keys(t.unique)) {
		// A unique test passes over empty values, so only a column that is never empty has one row for each.
		if filled, ok := t.filled[c]; ok && !t.broken[testOf("not_null", c)] {
			keys = append(keys, uniqueKey{Columns: []string{c}, Source: factSource, Tested: earlier(t.unique[c], filled)})
		}
	}
	keys = slices.DeleteFunc(keys, func(k uniqueKey) bool { return t.broken[testOf("unique", k.Columns...)] })
	keys = distinct(keys, func(k uniqueKey) string { return testOf("unique", k.Columns...) })
	slices.SortStableFunc(keys, func(a, b uniqueKey) int { return cmp.Compare(len(a.Columns), len(b.Columns)) })
	if len(keys) > 0 {
		// Never primary_key, which the warehouse alone can declare: readers would say the warehouse enforces it, or doubt its own key where the two differ.
		out["unique_keys"] = keys[:min(len(keys), maxListed)]
	}

	var references []foreignKey
	for _, r := range t.references {
		if t.reversed(mrn, r, tables[r.table]) {
			continue
		}
		references = append(references, r.foreignKey)
	}
	references = distinct(references, func(k foreignKey) string {
		return k.Columns[0] + "\x00" + k.ReferencedTable + "\x00" + k.ReferencedColumns[0]
	})
	if len(references) > maxListed {
		out["foreign_key_count"] = len(references)
		references = references[:maxListed]
	}
	if len(references) > 0 {
		out["foreign_keys"] = references
	}

	if len(t.values) > 0 {
		slices.SortStableFunc(t.values, func(a, b acceptedValues) int { return strings.Compare(a.Column, b.Column) })
		out["accepted_values"] = t.values[:min(len(t.values), maxListed)]
	}
	// These two are text and not lists, since readers of an asset show a long text whole and cut a long list.
	if len(t.metrics) > 0 {
		out["dbt_metrics"] = strings.Join(t.metrics[:min(len(t.metrics), maxListed)], "\n")
		if more := len(t.metrics) - maxListed; more > 0 {
			out["dbt_metrics"] = fmt.Sprintf("%s\n%d more metrics are left out here", out["dbt_metrics"], more)
		}
	}
	if len(t.usedBy) > 0 {
		out["used_by"] = strings.Join(t.usedBy[:min(len(t.usedBy), maxListed)], "\n")
	}
	if len(t.owners) > 0 {
		out["owners"], out["owners_from"] = t.owners, t.ownersFrom
	}
	return out
}

// reversed reports whether a test may run from a key to the column that points to it, such as one that every customer has an order, which makes no customer point to an order. It does when a contract declares the other way, or when its own side is written down as a key and the other is not or stands less well, and it may when tests run both ways and the other side is not.
func (t *tableFacts) reversed(mrn string, r reference, target *tableFacts) bool {
	column, other := r.column, r.other
	if target == nil {
		return !t.declares(r.join, nil) && t.meant[column] > 0
	}
	back := join{other, mrn, column}
	if t.declares(r.join, target) != target.declares(back, t) {
		return target.declares(back, t)
	}
	return target.meant[other] < t.meant[column] || target.meant[other] == 0 && target.pointing[back]
}

// earlier is the earlier of two days, or none when either is unknown.
func earlier(a, b string) string {
	if a == "" || b == "" {
		return ""
	}
	return min(a, b)
}

// distinct keeps the first item of each key.
func distinct[T any](items []T, key func(T) string) []T {
	seen := map[string]bool{}
	var out []T
	for _, item := range items {
		if k := key(item); !seen[k] {
			seen[k] = true
			out = append(out, item)
		}
	}
	return out
}

// standing is the day a test last passed and whether it may be believed. One without a result is believed as something its author holds true, unless it is set only to warn or to allow some failures.
func (s *Source) standing(test ManifestNode) (day string, ok bool) {
	if enabled, said := test.Config["enabled"].(bool); said && !enabled {
		return "", false
	}
	// With a count of its own a test can pass over failures.
	if calc, _ := test.Config["fail_calc"].(string); calc != "" && strings.ReplaceAll(strings.ToLower(calc), " ", "") != "count(*)" || s.testsUnknown {
		return "", false
	}
	if result, ran := s.testResults[test.UniqueID]; ran {
		switch status := strings.ToLower(result.Status); {
		case status == "pass" && !s.testsPartial:
			return s.testDay(result), result.Failures == 0
		case slices.Contains([]string{"pass", "success", "skipped", "no-op"}, status):
			// dbt docs generate and dbt compile write success for every test and run none.
		default:
			return "", false
		}
	}
	severity, _ := test.Config["severity"].(string)
	for _, threshold := range []string{"warn_if", "error_if"} {
		if limit, _ := test.Config[threshold].(string); limit != "" && strings.ReplaceAll(limit, " ", "") != "!=0" {
			return "", false
		}
	}
	return "", !strings.EqualFold(severity, "warn")
}

// testDay is the day a test's result is of.
func (s *Source) testDay(result RunResult) string {
	for _, t := range slices.Backward(result.Timing.V) {
		if day, _, ok := strings.Cut(t.CompletedAt, "T"); ok {
			return day
		}
	}
	if at := s.testsAt; !at.IsZero() {
		return at.UTC().Format("2006-01-02")
	}
	return ""
}

// wholeTable reports whether a test looks at every row that has a value in its column. One narrowed by where may hold for those rows alone.
func wholeTable(test ManifestNode, column string) bool {
	where, _ := test.Config["where"].(string)
	// not_null over the filled rows alone can never fail.
	return strings.TrimSpace(where) == "" || test.TestMetadata.V.Name != "not_null" && onlyFilled(where, column)
}

// onlyFilled reports whether a condition leaves out no row but those empty in the column.
func onlyFilled(condition, column string) bool {
	words := strings.Fields(strings.ToLower(condition))
	return column != "" && len(words) == 4 && strings.Trim(words[0], "\"`[]") == strings.ToLower(column) && slices.Equal(words[1:], []string{"is", "not", "null"})
}

// shortValues is a list of values that names categories, or false when it is no list or too long to be one. As sql, its texts are expressions, of which only a plain literal is a value.
func shortValues(v any, sql bool) ([]any, bool) {
	values, ok := v.([]any)
	if !ok || len(values) == 0 || len(values) > maxListed {
		return nil, false
	}
	values = slices.Clone(values)
	for i, value := range values {
		switch x := value.(type) {
		case string:
			if literal := sqlLiteral.FindStringSubmatch(x); sql && literal == nil {
				return nil, false
			} else if sql {
				values[i] = literal[1] + literal[2]
			}
			if utf8.RuneCountInString(x) > maxValueLength || strings.Contains(x, "{{") {
				return nil, false
			}
		case json.Number:
			values[i] = exactly(x)
		case bool:
		default:
			return nil, false
		}
	}
	return values, true
}

// exactly is a number as such when it stays the same read as floating point, and its own text when it doesn't, such as an account number past 2^53.
func exactly(n json.Number) any {
	number, err := n.Float64()
	if err != nil {
		return n.String()
	}
	if strings.ContainsAny(n.String(), "eE") {
		return number
	}
	said, _ := new(big.Rat).SetString(n.String())
	read, _ := new(big.Rat).SetString(strconv.FormatFloat(number, 'g', -1, 64))
	if said == nil || read == nil || said.Cmp(read) != 0 {
		return n.String()
	}
	return number
}

var (
	refCall     = regexp.MustCompile(`\b(ref|source)\s*\(([^)]*)\)`)
	quotedArg   = regexp.MustCompile(`(?:^|,)\s*(?:'([^']*)'|"([^"]*)")`)
	versionArg  = regexp.MustCompile(`\b(?:v|version)\s*=\s*['"]?([\w.-]+)`)
	sqlLiteral  = regexp.MustCompile(`^\s*(?:'([^'\\]*)'|(-?[0-9]+(?:\.[0-9]+)?))\s*$`)
	plainColumn = regexp.MustCompile(`^[\pL_][\pL\pN_$]*$`)
)

// testedNode is the node a generic test is written on. Manifests name it for a model, and for a source only in the test's model argument.
func (s *Source) testedNode(test ManifestNode) string {
	if _, ok := s.lookupNode(test.AttachedNode.V); ok {
		return test.AttachedNode.V
	}
	if model, _ := test.TestMetadata.V.Kwargs["model"].(string); model != "" {
		if id := s.resolveRef(model, test.DependsOn.Nodes); id != "" {
			return id
		}
	}
	if len(test.DependsOn.Nodes) == 1 {
		return test.DependsOn.Nodes[0]
	}
	return ""
}

// pointedTo is the node a relationships test points to, or empty when it can't be told.
func (s *Source) pointedTo(test ManifestNode, own, to string) string {
	if id := s.resolveRef(to, test.DependsOn.Nodes); id != "" || refCall.MatchString(to) {
		return id
	}
	// A target written as a variable or a macro call is still the only other table the test reads.
	if others := slices.DeleteFunc(slices.Clone(test.DependsOn.Nodes), func(id string) bool { return id == own }); len(others) == 1 && len(test.DependsOn.Nodes) == 2 {
		return others[0]
	}
	return ""
}

// resolveRef finds which of the nodes a ref or source call names, or empty when none or several could be meant.
func (s *Source) resolveRef(call string, among []string) string {
	m := refCall.FindStringSubmatch(call)
	if m == nil {
		return ""
	}
	var args []string
	for _, a := range quotedArg.FindAllStringSubmatch(m[2], -1) {
		args = append(args, cmp.Or(a[1], a[2]))
	}
	if len(args) == 0 || m[1] == "source" && len(args) != 2 {
		return ""
	}
	version := ""
	if v := versionArg.FindStringSubmatch(m[2]); v != nil {
		version = v[1]
	}
	var found, latest []string
	for _, id := range among {
		node, ok := s.lookupNode(id)
		name := args[len(args)-1]
		if !ok || node.Name != name {
			continue
		}
		if m[1] == "source" {
			if node.SourceName.V == args[0] {
				found = append(found, id)
			}
			continue
		}
		if node.ResourceType == "source" || len(args) == 2 && node.PackageName != args[0] || version != "" && fmt.Sprint(node.Version) != version {
			continue
		}
		found = append(found, id)
		if node.Version != nil && fmt.Sprint(node.Version) == fmt.Sprint(node.LatestVersion) {
			latest = append(latest, id)
		}
	}
	switch {
	case len(found) == 1:
		return found[0]
	case len(latest) == 1:
		return latest[0]
	}
	return ""
}

// column is a column of a node as the warehouse spells it, or false when the name is an expression or the built table does not have it.
func (s *Source) column(id, name string) (string, bool) {
	name = strings.TrimSpace(name)
	quoted := false
	for _, q := range []string{`""`, "``", "[]"} {
		if len(name) > 2 && name[0] == q[0] && name[len(name)-1] == q[1] {
			name, quoted = name[1:len(name)-1], true
			break
		}
	}
	if name == "" || strings.ContainsAny(name, "\"`") {
		return "", false
	}
	if columns := s.builtColumns(id); len(columns) > 0 {
		spelt := columns[strings.ToLower(name)]
		switch {
		case len(spelt) == 1:
			return spelt[0], true
		case quoted && slices.Contains(spelt, name):
			return name, true
		}
		// Which of two that differ only in case a bare name means depends on the warehouse.
		return "", false
	}
	if !quoted && slices.Contains([]string{"Snowflake", "Oracle"}, s.getProviderName()) {
		// These read a bare name in capitals, where a quoted one keeps its spelling.
		return strings.ToUpper(name), plainColumn.MatchString(name)
	}
	return name, quoted || plainColumn.MatchString(name)
}

// builtColumns maps the lower-cased columns catalog.json has for a node to their spellings in the warehouse, and is empty when it has none.
func (s *Source) builtColumns(id string) map[string][]string {
	if s.catalog == nil {
		return nil
	}
	if columns, ok := s.columnNames[id]; ok {
		return columns
	}
	node, built := s.catalogNode(id)
	if !built {
		// A table can be a source and a model at once, with only one of them in the catalogue.
		of, _ := s.lookupNode(id)
		for _, twin := range s.tablesNamed(relationTable(of)) {
			other, _ := s.lookupNode(twin)
			if n, ok := s.catalogNode(twin); ok && strings.EqualFold(relationTable(other), relationTable(of)) && strings.EqualFold(other.Schema, of.Schema) && strings.EqualFold(other.Database, of.Database) {
				node = n
				break
			}
		}
	}
	columns := make(map[string][]string, len(node.Columns))
	for key, c := range node.Columns {
		name := cmp.Or(c.Name, key)
		columns[strings.ToLower(name)] = append(columns[strings.ToLower(name)], name)
	}
	if s.columnNames == nil {
		s.columnNames = map[string]map[string][]string{}
	}
	s.columnNames[id] = columns
	return columns
}

// relationName is a table's name as the warehouse's own plugins write one a key points to: schema and table, with the database before them when it is not the pointing table's.
func (s *Source) relationName(id, from string) string {
	place := func(id string) (database, schema, table string) {
		node, _ := s.lookupNode(id)
		database, schema, table = node.Database, node.Schema, relationTable(node)
		if built, ok := s.catalogNode(id); ok {
			database, schema, table = cmp.Or(built.Metadata.Database, database), cmp.Or(built.Metadata.Schema, schema), cmp.Or(built.Metadata.Name, table)
		}
		return database, schema, table
	}
	database, schema, table := place(id)
	other, _, _ := place(from)
	if strings.EqualFold(database, other) {
		database = ""
	}
	return strings.Join(warehousePath(s.getAdapter(), database, schema, table), ".")
}

func (s *Source) isEphemeral(id string) bool {
	node, _ := s.lookupNode(id)
	return s.getMaterialization(node) == "ephemeral"
}

// tableMRN is the MRN of the warehouse table a node stands for, or false for one that is no asset of its own, such as an ephemeral model.
func (s *Source) tableMRN(id string) (string, bool) {
	node, ok := s.lookupNode(id)
	if !ok || !slices.Contains([]string{"model", "source", "seed", "snapshot"}, node.ResourceType) || s.isEphemeral(id) || node.ResourceType == "snapshot" && !namesItsTable(node) {
		return "", false
	}
	return s.warehouseMRN(s.getAdapter(), s.relationType(node), node.Database, node.Schema, relationTable(node)), true
}

// tablesBehind is the MRNs of the tables these nodes are or are made of, through the metrics and semantic models between.
func (s *Source) tablesBehind(ids []string) []string {
	seen := map[string]bool{}
	var out []string
	for queue := slices.Clone(ids); len(queue) > 0; queue = queue[1:] {
		id := queue[0]
		if seen[id] {
			continue
		}
		seen[id] = true
		if mrn, ok := s.tableMRN(id); ok {
			if !slices.Contains(out, mrn) {
				out = append(out, mrn)
			}
		} else if m, ok := s.metrics[id]; ok {
			queue = append(queue, m.DependsOn.Nodes...)
		} else if m, ok := s.semanticModels[id]; ok {
			queue = append(queue, m.DependsOn.Nodes...)
		}
	}
	return out
}

type exposure struct {
	Name      string         `json:"name"`
	Label     string         `json:"label"`
	Type      string         `json:"type"`
	Owner     any            `json:"owner"`
	Config    map[string]any `json:"config"`
	DependsOn NodeDependency `json:"depends_on"`
}

// readExposures adds to each table the dashboards, applications and models that people declared as using it.
func (s *Source) readExposures(at func(string) *tableFacts) {
	exposures := parseEach[exposure]("exposure", s.manifest.Exposures)
	for _, id := range slices.Sorted(maps.Keys(exposures)) {
		e := exposures[id]
		if enabled, said := e.Config["enabled"].(bool); said && !enabled {
			continue
		}
		about := []string{oneLine(e.Type)}
		if owners := ownerNames(e.Owner); len(owners) > 0 {
			about = append(about, "owner "+strings.Join(owners, " and "))
		}
		about = slices.DeleteFunc(about, func(a string) bool { return a == "" })
		line := cmp.Or(oneLine(e.Label), oneLine(e.Name))
		if len(about) > 0 {
			line += " (" + strings.Join(about, ", ") + ")"
		}
		for _, mrn := range s.tablesBehind(e.DependsOn.Nodes) {
			at(mrn).usedBy = append(at(mrn).usedBy, cut(line))
		}
	}
}

type group struct {
	Name        string `json:"name"`
	PackageName string `json:"package_name"`
	Owner       any    `json:"owner"`
}

// readOwners adds who answers for each table: the owner in its own meta, else in its source's, else its group's.
func (s *Source) readOwners(at func(string) *tableFacts) {
	groups := parseEach[group]("group", s.manifest.Groups.V)
	read := func(nodes map[string]ManifestNode) {
		for _, id := range slices.Sorted(maps.Keys(nodes)) {
			mrn, ok := s.tableMRN(id)
			if !ok {
				continue
			}
			owners, from := nodeOwners(nodes[id], groups)
			if len(owners) == 0 {
				continue
			}
			if len(at(mrn).owners) == 0 {
				at(mrn).owners, at(mrn).ownersFrom = owners, from
			}
			if node := nodes[id]; node.ResourceType == "model" {
				model := at(s.modelMRN(node.Database, node.Schema, relationTable(node)))
				model.owners, model.ownersFrom = owners, from
			}
		}
	}
	read(s.manifest.Nodes)
	read(s.manifest.Sources)
}

func nodeOwners(node ManifestNode, groups map[string]group) (owners []string, from string) {
	configured, _ := node.Config["meta"].(map[string]any)
	for i, meta := range []map[string]any{node.Meta, configured, node.SourceMeta.V} {
		for _, key := range []string{"owner", "owners"} {
			// dbt copies a source's meta into each of its tables, whose own word comes first.
			if i < 2 && meta[key] != nil && reflect.DeepEqual(meta[key], node.SourceMeta.V[key]) {
				continue
			}
			if owners := ownerNames(meta[key]); len(owners) > 0 {
				return owners, "dbt meta"
			}
		}
	}
	name, _ := node.Config["group"].(string)
	if name = cmp.Or(node.Group.V, name); name == "" {
		return nil, ""
	}
	return ownerNames(groups["group."+node.PackageName+"."+name].Owner), "dbt group " + name
}

// ownerNames reads the forms people write an owner in: a name, a list of them or a name with an address.
func ownerNames(v any) []string {
	var out []string
	switch x := v.(type) {
	case string:
		if name := oneLine(x); name != "" {
			out = append(out, cut(name))
		}
	case []any:
		for _, one := range x {
			out = append(out, ownerNames(one)...)
		}
	case map[string]any:
		if out = ownerNames(x["name"]); len(out) == 0 {
			out = ownerNames(x["email"])
		}
	}
	out = distinct(out, func(name string) string { return name })
	return out[:min(len(out), maxListed)]
}

// parseEach reads each entry on its own, so one in a form no release of dbt had yet leaves out itself and not the whole project.
func parseEach[T any](kind string, raw map[string]json.RawMessage) map[string]T {
	out := make(map[string]T, len(raw))
	for id, r := range raw {
		var v T
		if err := json.Unmarshal(r, &v); err != nil {
			log.Warn().Err(err).Str("id", id).Msgf("Skipping a dbt %s that could not be read", kind)
			continue
		}
		out[id] = v
	}
	return out
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func cut(line string) string {
	if r := []rune(line); len(r) > maxLineLength {
		return strings.TrimSpace(string(r[:maxLineLength-1])) + "…"
	}
	return line
}

func jsonText(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(raw)
}
