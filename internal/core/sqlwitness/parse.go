package sqlwitness

import (
	"slices"
	"strings"
)

// The parser knows the part of SELECT that the dialects share and a few words of each. It never passes over what it does not know: anything out of place ends the statement, which is then skipped.

type unreadable struct{}

func wordSet(words string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(words) {
		out[w] = true
	}
	return out
}

var (
	// reserved are words that are no name on their own and no alias.
	reserved = wordSet(`select from where group order having limit offset fetch union intersect except minus window qualify on using join inner left right full outer cross natural straight_join
		and or not in is like ilike rlike regexp similar between when then else end case as by distinct all any some exists with into values set null true false asc desc for option top
		pivot unpivot match_recognize tablesample returning lateral apply asof semi anti sample use force ignore collate escape interval`)
	// callable are reserved words that are functions with a bracket after them.
	callable = wordSet(`left right values any some all interval offset`)
	// noBrackets are functions without brackets.
	noBrackets = wordSet(`current_date current_time current_timestamp localtime localtimestamp sysdate systimestamp session_user current_user`)
	units      = wordSet(`year years quarter quarters month months week weeks day days hour hours minute minutes second seconds millisecond milliseconds microsecond microseconds
		yyyy yy qq q mm m ww wk dd d hh mi n ss s ms dow doy isodow isoyear isoweek dayofweek dayofyear weekday epoch date decade century dayofweekiso`)
	// unitFunctions take the name of a unit among their arguments, which is no column.
	unitFunctions = wordSet(`dateadd datediff datepart datename datetrunc date_trunc date_part date_add date_sub date_diff timestampadd timestampdiff timestamp_trunc timestamp_diff timestamp_add timestamp_sub
		datetime_trunc datetime_diff datetime_add datetime_sub extract last_day trunc time_slice datediff_big eomonth next_day add_months`)
	typeWords = wordSet(`date timestamp timestamptz datetime time numeric decimal bignumeric json jsonb bytea uuid`)
	// knownTypes are the types an expression is told with. Any other could be a name with something in it.
	knownTypes = wordSet(`date timestamp timestamptz datetime datetime2 time timetz interval numeric decimal bignumeric number int integer int2 int4 int8 int64 bigint smallint tinyint float float4 float8 float64 real double money
		text string varchar nvarchar char nchar bpchar character boolean bool bit signed unsigned timestamp_ntz timestamp_ltz timestamp_tz`)
	plainText = wordSet(`text string varchar nvarchar bpchar`)
)

type exprKind int

const (
	columnExpr exprKind = iota
	starExpr
	stringExpr
	numberExpr
	// wordExpr is NULL, TRUE or FALSE.
	wordExpr
	// spanExpr is an interval or a dated literal, with its text in args where that is not plain.
	spanExpr
	dateExpr
	unitExpr
	paramExpr
	callExpr
	castExpr
	// binaryExpr and unaryExpr have their operator in text.
	binaryExpr
	unaryExpr
	andExpr
	orExpr
	notExpr
	// inExpr, betweenExpr and isExpr have what is tested first in args and negated set for NOT.
	inExpr
	betweenExpr
	isExpr
	caseExpr
	tupleExpr
	queryExpr
	existsExpr
	// otherExpr is understood no further than its parts.
	otherExpr
)

type expr struct {
	kind exprKind
	// text is a function, an operator, a literal or a type.
	text string
	// path is a column's name with what stands before it. An empty part is one filled in later.
	path    []string
	args    []*expr
	query   *query
	negated bool
	// descending is set in the order of an ordered-set function.
	descending bool
	distinct   bool
	filter     *expr
	window     bool
	// within is the order of an ordered-set function, such as percentile_cont.
	within []*expr
	// operand and otherwise are those of a CASE, whose args are its WHENs and THENs in turns.
	operand, otherwise *expr
}

type query struct {
	ctes      []*cte
	recursive bool
	arms      []*selection
	limited   bool

	memo map[string]hit
	busy map[string]bool
	// wanted is set once something reads the query for the rows it has, not for those it lacks.
	wanted bool
}

type cte struct {
	name    string
	columns []string
	query   *query
}

type item struct {
	e *expr
	// name is the one given with AS or the column's own, in small letters, and written the first as it stands. given is set for the first.
	name, written string
	given         bool
	// star is set for * and t.*, of which out are the columns left out. known is not set where columns were given other names or values.
	star  bool
	of    []string
	out   []string
	known bool
}

type selection struct {
	distinct, limited bool
	// first is set for DISTINCT ON, which takes one row of each.
	first             bool
	items             []item
	relations         []*relation
	ons               []*on
	where             *expr
	group             []*expr
	grouped, groupAll bool
	having, qualify   *expr
	order             []*expr

	outer *selection
	// unwanted is set for what EXCEPT takes away, and within for a query that a column must be in.
	unwanted, within bool
	looked           *selectionReader
}

// relation is a table or a query in FROM.
type relation struct {
	alias string
	path  []string
	// template is set when a dbt template names the table, which no WITH does.
	template bool
	query    *query
	lateral  bool
	// columns are the names given after the alias.
	columns []string

	table *table
	// nullable is set on a side of an outer join that may have no row.
	nullable bool
	// part is set when only some of the table's rows are read, such as a sample.
	part bool
}

type on struct {
	e     *expr
	using []string
	left  []*relation
	right []*relation
	// natural joins put columns equal that the statement does not name.
	natural bool
	// optional are the relations an outer join may leave empty. outer is set for any outer join and both for a full one.
	optional    []*relation
	outer, both bool
}

type parser struct {
	toks    []token
	i       int
	depth   int
	dialect Dialect
}

func (p *parser) fail() { panic(unreadable{}) }

func (p *parser) peek(n int) token {
	if p.i+n < len(p.toks) {
		return p.toks[p.i+n]
	}
	return token{}
}

func (p *parser) at() token { return p.peek(0) }

// see reports whether the words stand here, one after another.
func (p *parser) see(words ...string) bool {
	for n, w := range words {
		if !p.peek(n).is(w) {
			return false
		}
	}
	return true
}

func (p *parser) take(words ...string) bool {
	if !p.see(words...) {
		return false
	}
	p.i += len(words)
	return true
}

// takeOne takes any one of some words and says which.
func (p *parser) takeOne(words ...string) string {
	for _, w := range words {
		if p.take(w) {
			return w
		}
	}
	return ""
}

func (p *parser) need(words ...string) {
	if !p.take(words...) {
		p.fail()
	}
}

func (p *parser) deeper() func() {
	if p.depth++; p.depth > maxDepth {
		p.fail()
	}
	return func() { p.depth-- }
}

// name takes a name that is not reserved, or one in quotes.
func (p *parser) name() string {
	t := p.at()
	if !t.name() || t.kind == wordToken && reserved[t.low] {
		p.fail()
	}
	p.i++
	return t.text
}

func (p *parser) names() []string {
	var out []string
	p.need("(")
	for {
		out = append(out, p.name())
		if !p.take(",") {
			break
		}
	}
	p.need(")")
	return out
}

func (p *parser) startsQuery() bool { return p.see("select") || p.see("with") }

func (p *parser) query() *query {
	defer p.deeper()()
	q := &query{memo: map[string]hit{}, busy: map[string]bool{}}
	if p.take("with") {
		q.recursive = p.take("recursive") || p.dialect == SQLServer
		for {
			c := &cte{name: p.name()}
			if p.see("(") {
				c.columns = p.names()
			}
			p.need("as")
			if p.take("not") {
				p.need("materialized")
			} else {
				p.take("materialized")
			}
			p.need("(")
			c.query = p.query()
			p.need(")")
			q.ctes = append(q.ctes, c)
			// People leave a comma behind the last, which BigQuery and Snowflake take
			if !p.take(",") || p.see("select") {
				break
			}
		}
	}
	unwanted := false
	for {
		from := len(q.arms)
		if p.take("(") {
			inner := p.query()
			p.need(")")
			if len(inner.ctes) > 0 {
				// dbt puts all of a model in brackets. Beside another query its names would have to be kept apart
				if len(q.ctes)+len(q.arms) > 0 || p.see("union") || p.see("intersect") || p.see("except") || p.see("minus") {
					p.fail()
				}
				p.tail(&selection{}, inner)
				return inner
			}
			if inner.limited {
				for _, s := range inner.arms {
					s.limited = true
				}
			}
			q.arms = append(q.arms, inner.arms...)
		} else {
			q.arms = append(q.arms, p.selection())
		}
		for _, s := range q.arms[from:] {
			s.unwanted = s.unwanted || unwanted
		}
		op := p.takeOne("union", "intersect", "except", "minus")
		if op == "" {
			break
		}
		unwanted = op == "except" || op == "minus"
		if !p.take("all") {
			p.take("distinct")
		}
	}
	// What orders a UNION stands behind its last SELECT, where it was read, or behind a bracket
	p.tail(&selection{}, q)
	return q
}

// tail reads ORDER BY and what limits the rows.
func (p *parser) tail(s *selection, q *query) {
	limited := false
	if p.take("order", "by") {
		s.order = p.orderList()
	}
	for {
		switch {
		case p.take("limit"):
			limited = true
			if !p.take("all") {
				p.expression()
				if p.take(",") {
					p.expression()
				}
			}
		case p.take("offset"):
			limited = true
			p.expression()
			if !p.take("rows") {
				p.take("row")
			}
		case p.take("fetch"):
			limited = true
			if !p.take("first") {
				p.need("next")
			}
			if !p.see("row") && !p.see("rows") {
				p.expression()
			}
			if !p.take("rows") {
				p.need("row")
			}
			if !p.take("only") {
				p.need("with", "ties")
			}
		case p.see("for", "update") || p.see("for", "share"):
			p.i += 2
			p.take("nowait")
			p.take("skip", "locked")
		case p.dialect == SQLServer && p.take("option"):
			p.brackets()
		default:
			if q != nil {
				q.limited = q.limited || limited
			} else {
				s.limited = s.limited || limited
			}
			return
		}
	}
}

// brackets passes over a bracket and all in it, which may hold only what says nothing of the tables.
func (p *parser) brackets() {
	p.need("(")
	for depth := 1; depth > 0; p.i++ {
		switch t := p.at(); {
		case t.kind == endToken || t.kind == badToken:
			p.fail()
		case t.is("("):
			depth++
		case t.is(")"):
			depth--
		}
	}
}

func (p *parser) orderList() []*expr {
	var out []*expr
	for {
		e := p.expression()
		e.descending = p.takeOne("asc", "desc") == "desc"
		out = append(out, e)
		if p.take("nulls") && p.takeOne("first", "last") == "" {
			p.fail()
		}
		if !p.take(",") {
			return out
		}
	}
}

func (p *parser) selection() *selection {
	defer p.deeper()()
	p.need("select")
	s := &selection{}
	if p.take("distinct") {
		s.distinct = true
		if p.take("on") {
			s.first = true
			p.need("(")
			p.list()
			p.need(")")
		}
	} else {
		p.take("all")
	}
	if p.take("top") {
		s.limited = true
		if p.take("(") {
			p.expression()
			p.need(")")
		} else if t := p.at(); t.kind == numberToken || t.kind == paramToken {
			p.i++
		} else {
			p.fail()
		}
		p.take("percent")
		p.take("with", "ties")
	}
	if p.dialect == BigQuery && (p.take("as", "struct") || p.take("as", "value")) {
		s.distinct = true
	}
	for {
		s.items = append(s.items, p.item())
		if !p.take(",") || p.see("from") {
			break
		}
	}
	if p.take("into") {
		p.path()
	}
	if p.take("from") {
		p.from(s)
	}
	if p.take("where") {
		s.where = p.expression()
	}
	if p.take("group", "by") {
		s.grouped = true
		p.group(s)
	}
	for {
		switch {
		case s.having == nil && p.take("having"):
			s.having = p.expression()
			continue
		case s.qualify == nil && p.take("qualify"):
			s.qualify = p.expression()
			continue
		case p.take("window"):
			for {
				p.name()
				p.need("as")
				p.brackets()
				if !p.take(",") {
					break
				}
			}
			continue
		}
		break
	}
	p.tail(s, nil)
	return s
}

func (p *parser) group(s *selection) {
	if p.take("all") {
		s.groupAll = true
		return
	}
	for {
		switch {
		case p.see("grouping", "sets"):
			p.i += 2
			p.brackets()
		case p.see("(", ")"):
			p.i += 2
		default:
			s.group = append(s.group, p.expression())
		}
		if !p.take(",") {
			break
		}
	}
	if p.take("with") && p.takeOne("rollup", "cube") == "" {
		p.fail()
	}
}

func (p *parser) list() []*expr {
	var out []*expr
	for {
		out = append(out, p.expression())
		if !p.take(",") {
			return out
		}
	}
}

func (p *parser) item() item {
	if of, ok := p.star(); ok {
		it := item{star: true, of: of, known: true}
		for {
			switch p.takeOne("except", "exclude", "replace", "rename") {
			case "":
				return it
			case "except", "exclude":
				if p.see("(") {
					for _, n := range p.names() {
						it.out = append(it.out, strings.ToLower(n))
					}
				} else {
					it.out = append(it.out, strings.ToLower(p.name()))
				}
			default:
				it.known = false
				p.brackets()
			}
		}
	}
	if p.dialect == SQLServer && p.at().name() && p.peek(1).is("=") && !reserved[p.at().low] {
		name := p.name()
		p.i++
		return item{e: p.expression(), name: strings.ToLower(name), written: name, given: true}
	}
	it := item{e: p.expression()}
	switch t := p.at(); {
	case p.take("as"):
		if t = p.at(); t.kind == stringToken || t.kind == wordToken || t.kind == quotedToken {
			it.written = t.text
			p.i++
		} else if t.kind == paramToken {
			// A name that is filled in later
			it.e = &expr{kind: paramExpr}
			p.i++
			return it
		} else {
			p.fail()
		}
	case t.name() && (t.kind == quotedToken || !reserved[t.low]):
		it.written = p.name()
	}
	if it.written != "" {
		it.name, it.given = strings.ToLower(it.written), true
	} else if it.e.kind == columnExpr {
		it.name = strings.ToLower(it.e.path[len(it.e.path)-1])
	}
	return it
}

// star reads * and t.*, with the name before it.
func (p *parser) star() ([]string, bool) {
	n := 0
	var of []string
	for t := p.peek(n); (t.name() || t.kind == paramToken) && p.peek(n+1).is("."); t = p.peek(n) {
		of = append(of, t.text)
		n += 2
	}
	if !p.peek(n).is("*") {
		return nil, false
	}
	p.i += n + 1
	return of, true
}

// path reads a table's name with those above it.
func (p *parser) path() []string {
	var out []string
	for {
		switch t := p.at(); {
		case t.kind == paramToken:
			// An empty part may be any name, and one that is partly known is none the catalogue has
			out = append(out, t.text)
			p.i++
		case t.kind == quotedToken && p.dialect == BigQuery:
			out = append(out, strings.Split(p.name(), ".")...)
		case p.dialect == SQLServer && len(out) > 0 && t.is("."):
			out = append(out, "")
		case len(out) > 0 && t.kind == wordToken:
			out = append(out, t.text)
			p.i++
		default:
			out = append(out, p.name())
			// BigQuery has projects with a dash in their name, without quotes
			for p.dialect == BigQuery && p.at().is("-") && p.at().start == p.peek(-1).end && p.peek(1).start == p.at().end && (p.peek(1).kind == wordToken || p.peek(1).kind == numberToken) {
				out[len(out)-1] += "-" + p.peek(1).text
				p.i += 2
			}
		}
		if !p.take(".") {
			return out
		}
	}
}

func (p *parser) from(s *selection) {
	for {
		p.joined(s)
		if !p.take(",") {
			return
		}
	}
}

// joined reads one table and all that is joined to it, and gives them.
func (p *parser) joined(s *selection) []*relation {
	defer p.deeper()()
	left := p.relation(s)
	for {
		o := &on{}
		start := p.i
		natural := p.take("natural")
		side := p.takeOne("left", "right", "full", "inner", "cross", "outer")
		if side == "left" || side == "right" || side == "full" {
			p.take("outer")
		}
		half := (side == "left" || side == "right" || side == "") && p.take("semi")
		apply := (side == "cross" || side == "outer") && p.take("apply")
		if !apply && !p.take("join") && (side != "" || !p.take("straight_join")) {
			if p.i != start {
				p.fail()
			}
			return left
		}
		if side == "outer" && !apply || half && p.dialect == SQLServer {
			p.fail()
		}
		right := p.relation(s)
		if apply {
			for _, r := range right {
				r.lateral = true
			}
		}
		o.left, o.right = slices.Clone(left), right
		if side == "left" || side == "full" || side == "outer" {
			o.optional = append(o.optional, right...)
		}
		if side == "right" || side == "full" {
			o.optional = append(o.optional, left...)
		}
		o.both = side == "full"
		o.outer = side == "left" || side == "right" || side == "full" || half
		for _, r := range o.optional {
			r.nullable = true
		}
		o.natural = natural
		switch {
		case p.take("on"):
			o.e = p.expression()
		case p.see("using", "("):
			p.i++
			for _, n := range p.names() {
				o.using = append(o.using, strings.ToLower(n))
			}
		case side == "cross" || side == "outer" || natural || right[0].lateral || p.dialect == MySQL:
		default:
			// Among them a JOIN b JOIN c ON … ON …, which nobody writes by hand
			p.fail()
		}
		s.ons = append(s.ons, o)
		left = append(left, right...)
	}
}

// queryInBrackets reports whether ((SELECT … starts a query, as before UNION, and not a table joined to others.
func (p *parser) queryInBrackets() bool {
	if !p.peek(1).is("(") {
		return false
	}
	depth := 0
	for n := 1; ; n++ {
		switch t := p.peek(n); {
		case t.kind == endToken:
			return false
		case t.is("("):
			depth++
		case t.is(")"):
			if depth--; depth == 0 {
				next := p.peek(n + 1)
				return slices.ContainsFunc([]string{"union", "intersect", "except", "minus", "order", "limit", ")"}, next.is)
			}
		}
	}
}

func (p *parser) relation(s *selection) []*relation {
	defer p.deeper()()
	r := &relation{lateral: p.take("lateral")}
	switch t := p.at(); {
	case t.is("(") && !p.peek(1).is("select") && !p.peek(1).is("with") && !p.peek(1).is("values") && !p.queryInBrackets():
		p.i++
		inner := p.joined(s)
		p.need(")")
		if p.at().name() && !reserved[p.at().low] || p.see("as") {
			p.fail()
		}
		return inner
	case t.is("("):
		p.i++
		if p.take("values") {
			for {
				p.brackets()
				if !p.take(",") {
					break
				}
			}
		} else {
			r.query = p.query()
		}
		p.need(")")
	case t.kind == tableToken:
		r.path, r.template = t.parts, true
		p.i++
	default:
		r.path = p.path()
		if p.see("(") {
			// A function's rows are nothing the catalogue knows
			p.i++
			if !p.see(")") {
				p.arguments(&expr{kind: callExpr})
			}
			p.need(")")
			r.path = nil
			if p.take("with") {
				p.need("ordinality")
			}
		}
	}
	if p.dialect == MySQL && p.see("partition", "(") {
		p.i++
		p.brackets()
		r.part = true
	}
	if p.dialect == Snowflake && (p.see("at", "(") || p.see("before", "(")) {
		p.i++
		p.brackets()
		r.part = true
	}
	p.hint()
	if len(s.relations) >= maxRelations {
		p.fail()
	}
	if t := p.at(); p.take("as") || t.name() && (t.kind == quotedToken || !reserved[t.low]) {
		r.alias = strings.ToLower(p.name())
		p.hint()
		if p.see("(") {
			// Names of columns, with their types where a function gives any rows
			for _, t := range p.toks[p.i+1:] {
				if t.is(")") {
					break
				}
				if t.name() && (p.at().is("(") || p.at().is(",")) {
					r.columns = append(r.columns, strings.ToLower(t.text))
				}
				p.i++
			}
			p.i++
			p.need(")")
		}
	}
	if p.dialect == BigQuery && p.take("with", "offset") && (p.take("as") || p.at().name() && !reserved[p.at().low]) {
		p.name()
	}
	p.hint()
	if p.dialect == MySQL && p.takeOne("use", "force", "ignore") != "" {
		if !p.take("index") {
			p.need("key")
		}
		p.brackets()
	}
	if p.takeOne("tablesample", "sample") != "" {
		r.part = true
		if p.at().kind == wordToken {
			p.i++
		}
		p.brackets()
	}
	s.relations = append(s.relations, r)
	return []*relation{r}
}

// hint passes over SQL Server's WITH (NOLOCK), which may stand without WITH.
func (p *parser) hint() {
	if p.dialect != SQLServer {
		return
	}
	if p.see("(", "nolock", ")") {
		p.i += 3
	} else if p.see("with", "(") {
		p.i++
		p.brackets()
	}
}

func (p *parser) expression() *expr {
	defer p.deeper()()
	out := p.and()
	if !p.see("or") {
		return out
	}
	out = &expr{kind: orExpr, args: []*expr{out}}
	for p.take("or") {
		out.args = append(out.args, p.and())
	}
	return out
}

func (p *parser) and() *expr {
	out := p.not()
	also := func() bool { return p.take("and") || p.dialect == MySQL && p.take("&&") }
	if !p.see("and") && (p.dialect != MySQL || !p.see("&&")) {
		return out
	}
	out = &expr{kind: andExpr, args: []*expr{out}}
	for also() {
		out.args = append(out.args, p.not())
	}
	return out
}

func (p *parser) not() *expr {
	if p.take("not") {
		defer p.deeper()()
		return &expr{kind: notExpr, args: []*expr{p.not()}}
	}
	return p.comparison()
}

func (p *parser) comparison() *expr {
	left := p.other()
	for {
		switch {
		case p.take("is"):
			e := &expr{kind: isExpr, args: []*expr{left}, negated: p.take("not")}
			switch {
			case p.take("distinct", "from"):
				right := p.other()
				op := "is distinct from"
				if e.negated {
					op = "<=>"
				}
				left = &expr{kind: binaryExpr, text: op, args: []*expr{left, right}}
				continue
			default:
				if e.text = strings.ToUpper(p.takeOne("null", "true", "false", "unknown")); e.text == "" {
					p.fail()
				}
			}
			left = e
			continue
		case p.see("not", "in"), p.see("in"):
			e := &expr{kind: inExpr, args: []*expr{left}, negated: p.take("not")}
			p.need("in")
			if p.dialect == BigQuery && p.take("unnest") {
				p.need("(")
				of := p.list()
				if len(of) == 1 && of[0].kind == otherExpr && of[0].text == "array" {
					of = of[0].args
				} else {
					of = []*expr{{kind: otherExpr, args: of}}
				}
				e.args = append(e.args, of...)
				p.need(")")
			} else if p.at().kind == paramToken {
				p.i++
				e.args = append(e.args, &expr{kind: paramExpr})
			} else {
				p.need("(")
				if p.startsQuery() {
					e.query = p.query()
				} else {
					e.args = append(e.args, p.list()...)
				}
				p.need(")")
			}
			left = e
			continue
		case p.see("not", "between"), p.see("between"):
			e := &expr{kind: betweenExpr, negated: p.take("not")}
			p.i++
			p.take("symmetric")
			low := p.other()
			p.need("and")
			e.args = []*expr{left, low, p.other()}
			left = e
			continue
		}
		negated := false
		if p.see("not", "like") || p.see("not", "ilike") || p.see("not", "rlike") || p.see("not", "regexp") || p.see("not", "similar") {
			p.i++
			negated = true
		}
		if word := p.takeOne("like", "ilike", "rlike", "regexp", "similar"); word != "" {
			if word == "similar" {
				p.need("to")
			}
			e := &expr{kind: otherExpr, text: word, negated: negated, args: []*expr{left, p.other()}}
			if p.take("escape") {
				p.other()
			}
			left = e
			continue
		}
		op := p.takeOne("=", "<>", "!=", "<=", ">=", "<", ">", "<=>")
		if op == "" {
			return left
		}
		if op == "!=" {
			op = "<>"
		}
		if left.kind == binaryExpr && compares[left.text] {
			// a = b = c means something else in each dialect
			p.fail()
		}
		right := p.other()
		// a = ANY (ARRAY[1, 2]) is a list, and PostgreSQL writes one so in its views
		if list := listed(right, map[string]string{"=": "any", "<>": "all"}[op]); list != nil {
			left = &expr{kind: inExpr, negated: op == "<>", args: append([]*expr{left}, list...)}
			continue
		}
		left = &expr{kind: binaryExpr, text: op, args: []*expr{left, right}}
	}
}

// listed is what an array under a function holds, or nil.
func listed(e *expr, function string) []*expr {
	if e.kind != callExpr || function == "" || e.text != function || len(e.args) != 1 {
		return nil
	}
	of := e.args[0]
	for of.kind == castExpr {
		of = of.args[0]
	}
	if of.kind != otherExpr || of.text != "array" {
		return nil
	}
	return of.args
}

var compares = map[string]bool{"=": true, "<>": true, "<": true, "<=": true, ">": true, ">=": true, "<=>": true, "is distinct from": true}

// other reads the operators that bind more than a comparison and less than arithmetic. In MySQL || is OR, so a statement with it is skipped.
func (p *parser) other() *expr {
	left := p.sum()
	for {
		op := p.takeOne("||", "->", "->>", "#>", "#>>", "@>", "<@", "~", "~*", "!~", "!~*", "~~", "!~~", "~~*", "!~~*", "&", "|", "^", "<<", ">>", "@@", "?|", "?&")
		if op == "" && p.dialect != MySQL {
			op = p.takeOne("&&")
		}
		if op == "" {
			return left
		}
		if p.dialect == MySQL && op == "||" {
			p.fail()
		}
		left = &expr{kind: binaryExpr, text: op, args: []*expr{left, p.sum()}}
	}
}

func (p *parser) sum() *expr {
	left := p.product()
	for {
		op := p.takeOne("+", "-")
		if op == "" {
			return left
		}
		left = &expr{kind: binaryExpr, text: op, args: []*expr{left, p.product()}}
	}
}

func (p *parser) product() *expr {
	left := p.unary()
	for {
		op := p.takeOne("*", "/", "%", "div", "mod")
		if op == "" {
			return left
		}
		left = &expr{kind: binaryExpr, text: op, args: []*expr{left, p.unary()}}
	}
}

func (p *parser) unary() *expr {
	if op := p.takeOne("-", "+", "~"); op != "" {
		defer p.deeper()()
		e := p.unary()
		if op == "-" && e.kind == numberExpr {
			return &expr{kind: numberExpr, text: "-" + e.text}
		}
		return &expr{kind: unaryExpr, text: op, args: []*expr{e}}
	}
	e := p.primary()
	for {
		switch {
		case p.take("::"):
			e = &expr{kind: castExpr, text: p.typeName(), args: []*expr{e}}
		case p.take("["):
			inside := &expr{kind: otherExpr, args: []*expr{e}}
			if !p.see(":") {
				inside.args = append(inside.args, p.expression())
			}
			if p.take(":") && !p.see("]") {
				inside.args = append(inside.args, p.expression())
			}
			p.need("]")
			e = inside
		case p.dialect == Snowflake && p.take(":"):
			p.name()
			for p.take(".") {
				p.name()
			}
			e = &expr{kind: otherExpr, args: []*expr{e}}
		case p.see("at", "time", "zone"):
			p.i += 3
			e = &expr{kind: castExpr, text: "time zone", args: []*expr{e, p.primary()}}
		case p.take("collate"):
			p.path()
			e = &expr{kind: castExpr, text: styled, args: []*expr{e}}
		case e.kind != columnExpr && p.take("."):
			// A field of what a function or a bracket gives
			if !p.take("*") {
				p.name()
			}
			e = &expr{kind: otherExpr, args: []*expr{e}}
		default:
			return e
		}
	}
}

// styled marks a cast that does more than its type says.
const styled = " in a style"

func (p *parser) typeName() string {
	t := p.at()
	if !t.name() {
		p.fail()
	}
	p.i++
	out := strings.ToLower(t.text)
	for p.take(".") {
		out = strings.ToLower(p.name())
	}
	for _, more := range [][]string{{"precision"}, {"varying"}, {"unsigned"}, {"signed"}, {"integer"}} {
		if p.take(more...) {
			out += " " + more[0]
		}
	}
	if p.see("<") {
		depth := 0
		for {
			switch t := p.at(); {
			case t.kind == endToken || t.kind == badToken:
				p.fail()
			case t.is("<"):
				depth++
			case t.is(">"):
				depth--
			case t.is(">>"):
				depth -= 2
			}
			p.i++
			if depth <= 0 {
				break
			}
		}
	}
	if p.see("(") {
		from := p.i + 1
		p.brackets()
		var size []string
		for _, t := range p.toks[from : p.i-1] {
			size = append(size, t.text)
		}
		out += "(" + strings.Join(size, "") + ")"
	}
	switch {
	case p.take("with", "time", "zone"):
		out += " with time zone"
	case p.take("without", "time", "zone"):
		out += " without time zone"
	case p.take("with", "local", "time", "zone"):
		out += " with local time zone"
	}
	for p.see("[", "]") {
		p.i += 2
		out += "[]"
	}
	return out
}

func (p *parser) primary() *expr {
	defer p.deeper()()
	t := p.at()
	switch t.kind {
	case stringToken:
		p.i++
		// Two strings one after another are one
		if p.at().kind == stringToken {
			p.fail()
		}
		return &expr{kind: stringExpr, text: t.text}
	case numberToken:
		p.i++
		return &expr{kind: numberExpr, text: t.text}
	case paramToken:
		if !p.peek(1).is(".") {
			p.i++
			if p.see("(") {
				p.fail()
			}
			return &expr{kind: paramExpr}
		}
		return p.column()
	case quotedToken:
		return p.column()
	case opToken:
		switch {
		case p.take("("):
			if p.startsQuery() {
				e := &expr{kind: queryExpr, query: p.query()}
				p.need(")")
				return e
			}
			args := p.list()
			p.need(")")
			if len(args) == 1 {
				return args[0]
			}
			return &expr{kind: tupleExpr, args: args}
		case p.dialect != SQLServer && p.take("["):
			return p.array()
		}
	case wordToken:
		return p.word(t)
	}
	p.fail()
	return nil
}

func (p *parser) array() *expr {
	e := &expr{kind: otherExpr, text: "array"}
	if !p.see("]") {
		e.args = p.list()
	}
	p.need("]")
	return e
}

func (p *parser) word(t token) *expr {
	called := p.peek(1).is("(")
	switch t.low {
	case "null", "true", "false":
		p.i++
		return &expr{kind: wordExpr, text: strings.ToUpper(t.low)}
	case "case":
		p.i++
		return p.cases()
	case "exists":
		if called {
			p.i += 2
			e := &expr{kind: existsExpr, query: p.query()}
			p.need(")")
			return e
		}
	case "cast", "try_cast", "safe_cast":
		if called {
			p.i += 2
			e := &expr{kind: castExpr, args: []*expr{p.expression()}}
			p.need("as")
			e.text = p.typeName()
			if p.take("format") {
				p.expression()
				e.text += styled
			}
			p.need(")")
			return e
		}
	case "convert":
		if called && p.dialect == SQLServer {
			p.i += 2
			e := &expr{kind: castExpr, text: p.typeName()}
			p.need(",")
			e.args = append(e.args, p.expression())
			if p.take(",") {
				p.expression()
				e.text += styled
			}
			p.need(")")
			return e
		}
	case "array":
		if p.peek(1).is("[") {
			p.i += 2
			return p.array()
		}
		if called && (p.peek(2).is("select") || p.peek(2).is("with")) {
			p.i += 2
			e := &expr{kind: queryExpr, query: p.query()}
			p.need(")")
			return e
		}
	case "interval":
		if next := p.peek(1); !next.is(",") && !next.is(")") && !next.is(".") && next.kind != endToken && (next.kind != opToken || next.is("(") || next.is("-")) {
			p.i++
			return p.interval()
		}
	case "distinct":
		p.fail()
	}
	if p.peek(1).kind == stringToken && typeWords[t.low] {
		p.i += 2
		if t.low == "date" || strings.HasPrefix(t.low, "time") || t.low == "datetime" {
			return &expr{kind: dateExpr}
		}
		return &expr{kind: otherExpr}
	}
	if reserved[t.low] && (!called || !callable[t.low]) {
		p.fail()
	}
	if !called && noBrackets[t.low] && !p.peek(1).is(".") {
		p.i++
		return &expr{kind: callExpr, text: t.low}
	}
	return p.column()
}

func (p *parser) interval() *expr {
	value := p.unary()
	e := &expr{kind: spanExpr}
	if value.kind == stringExpr || value.kind == numberExpr {
		e.text = value.text
	} else {
		e.args = []*expr{value}
	}
	if t := p.at(); t.kind == wordToken && units[t.low] {
		p.i++
		e.text += " " + t.low
		if p.see("to") && units[p.peek(1).low] {
			p.i += 2
		}
	}
	return e
}

func (p *parser) cases() *expr {
	e := &expr{kind: caseExpr}
	if !p.see("when") {
		e.operand = p.expression()
	}
	for p.take("when") {
		e.args = append(e.args, p.expression())
		p.need("then")
		e.args = append(e.args, p.expression())
	}
	if len(e.args) == 0 {
		p.fail()
	}
	if p.take("else") {
		e.otherwise = p.expression()
	}
	p.need("end")
	return e
}

// column reads a column's name or a function with its brackets.
func (p *parser) column() *expr {
	var path []string
	for {
		t := p.at()
		switch {
		case t.kind == paramToken:
			path = append(path, "")
		case t.name():
			path = append(path, t.text)
		default:
			p.fail()
		}
		p.i++
		if !p.take(".") {
			break
		}
	}
	if !p.see("(") {
		return &expr{kind: columnExpr, path: path}
	}
	if slices.Contains(path, "") {
		p.fail()
	}
	return p.call(strings.ToLower(strings.Join(path, ".")))
}

func (p *parser) call(name string) *expr {
	e := &expr{kind: callExpr, text: name}
	p.need("(")
	if !p.see(")") {
		p.arguments(e)
	}
	p.need(")")
	if p.take("within", "group") {
		p.need("(", "order", "by")
		e.within = p.orderList()
		p.need(")")
	}
	if p.see("filter", "(", "where") {
		p.i += 3
		e.filter = p.expression()
		p.need(")")
	}
	if !p.take("ignore", "nulls") {
		p.take("respect", "nulls")
	}
	if p.take("over") {
		e.window = true
		if p.see("(") {
			p.brackets()
		} else {
			p.name()
		}
	}
	return e
}

func (p *parser) arguments(e *expr) {
	if p.take("distinct") {
		e.distinct = true
	} else if !p.see("all", "(") {
		p.take("all")
	}
	switch e.text {
	case "trim":
		p.takeOne("both", "leading", "trailing")
	case "position":
		e.args = append(e.args, p.other())
		p.need("in")
		e.args = append(e.args, p.expression())
		return
	}
	for {
		switch {
		case p.take("*"):
			e.args = append(e.args, &expr{kind: starExpr})
		case p.startsQuery():
			e.args = append(e.args, &expr{kind: queryExpr, query: p.query()})
		case p.at().kind == wordToken && unitFunctions[e.text] && units[p.at().low] && (p.peek(1).is(",") || p.peek(1).is(")") || p.peek(1).is("from")):
			e.args = append(e.args, &expr{kind: unitExpr, text: p.at().low})
			p.i++
		default:
			if of, ok := p.star(); ok {
				e.args = append(e.args, &expr{kind: starExpr, path: of})
				break
			}
			if p.at().name() && (p.peek(1).is("=>") || p.peek(1).is(":=")) {
				p.i += 2
			}
			a := p.expression()
			if p.take("as") {
				// STRUCT(a AS b), or a type
				p.typeName()
			}
			e.args = append(e.args, a)
		}
		if !p.take(",") && !p.take("from") && !p.take("for") {
			break
		}
	}
	if p.take("ignore", "nulls") || p.take("respect", "nulls") {
		e.args = append(e.args, &expr{kind: otherExpr})
	}
	if p.take("order", "by") {
		p.orderList()
	}
	if p.take("separator") {
		p.primary()
	}
	if p.take("limit") {
		p.primary()
		e.args = append(e.args, &expr{kind: otherExpr})
	}
	if p.take("using") {
		p.name()
	}
}
