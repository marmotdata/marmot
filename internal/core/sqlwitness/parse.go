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
	callable  = wordSet(`left right values any some all offset exists`)
	units     = wordSet(`year years quarter quarters month months week weeks day days hour hours minute minutes second seconds`)
	typeWords = wordSet(`date timestamp timestamptz datetime time numeric decimal bignumeric json jsonb bytea uuid`)
)

type exprKind int

const (
	// otherExpr is understood no further than its parts.
	otherExpr exprKind = iota
	columnExpr
	stringExpr
	numberExpr
	// wordExpr is NULL, TRUE or FALSE.
	wordExpr
	callExpr
	castExpr
	// compareExpr has its operator in text.
	compareExpr
	andExpr
	notExpr
	// inExpr and isExpr have what is tested first in args and negated set for NOT.
	inExpr
	isExpr
	queryExpr
)

type expr struct {
	kind exprKind
	// text is a function, an operator, a literal or a type.
	text string
	// path is a column's name with what stands before it. An empty part is one filled in later.
	path            []string
	args            []*expr
	query           *query
	negated, window bool
}

type query struct {
	ctes               []*cte
	recursive, limited bool
	arms               []*selection
	// renamed is set when its columns were given other names than its items have.
	renamed bool

	memo map[string]hit
	busy map[string]bool
	// wanted is set once something reads the query for the rows it has, not for those it lacks.
	wanted bool
}

type cte struct {
	name  string
	query *query
}

type item struct {
	e *expr
	// name is the one given with AS or the column's own, in small letters.
	name string
	// star is set for * and t.*, of which out are the columns left out. known is not set where columns were given other names or values.
	star, known bool
	of, out     []string
}

type selection struct {
	// picks is set when only some of the rows are taken, by their place among the others.
	picks     bool
	items     []item
	relations []*relation
	ons       []*on
	where     *expr
	// rest are the other expressions, such as those of GROUP BY and ORDER BY.
	rest []*expr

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
	template, lateral bool
	query             *query
	table             *table
	// values are the rows of VALUES, and names those of its columns, in small letters.
	values [][]*expr
	names  []string
	// nullable is set on a side of an outer join that may have no row.
	nullable bool
}

type on struct {
	e           *expr
	using       []string
	left, right []*relation
	// optional are the relations an outer join may leave empty. outer is set for any outer join and both for a full one.
	optional    []*relation
	outer, both bool
}

type parser struct {
	toks    []token
	i       int
	depth   int
	dialect Dialect
	stop    *stopper
}

func (p *parser) fail() { panic(unreadable{}) }

func (p *parser) peek(n int) token {
	p.stop.sometimes()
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

// named reports whether a name stands here that is not reserved, or one in quotes.
func (p *parser) named() bool {
	t := p.at()
	return t.kind == quotedToken || t.kind == wordToken && !reserved[t.low]
}

func (p *parser) name() string {
	if !p.named() {
		p.fail()
	}
	p.i++
	return p.toks[p.i-1].text
}

func (p *parser) names() []string {
	p.need("(")
	out := []string{strings.ToLower(p.name())}
	for p.take(",") {
		out = append(out, strings.ToLower(p.name()))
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
			c := &cte{name: strings.ToLower(p.name())}
			renamed := p.see("(")
			if renamed {
				p.names()
			}
			p.need("as")
			p.take("not")
			p.take("materialized")
			p.need("(")
			c.query = p.query()
			c.query.renamed = renamed
			p.need(")")
			q.ctes = append(q.ctes, c)
			// People leave a comma behind the last, which BigQuery and Snowflake take
			if !p.take(",") || p.see("select") {
				break
			}
		}
	}
	for op := "union"; op != ""; op = p.takeOne("union", "intersect", "except", "minus") {
		from := len(q.arms)
		if p.takeOne("all", "distinct"); p.take("(") {
			inner := p.query()
			p.need(")")
			if len(inner.ctes) > 0 {
				// dbt puts all of a model in brackets. Beside another query its names would have to be kept apart
				if len(q.ctes)+len(q.arms) > 0 || p.see("union") || p.see("intersect") || p.see("except") || p.see("minus") {
					p.fail()
				}
				return inner
			}
			q.limited = q.limited || inner.limited
			q.arms = append(q.arms, inner.arms...)
		} else {
			q.arms = append(q.arms, p.selection())
		}
		for _, s := range q.arms[from:] {
			s.unwanted = s.unwanted || op == "except" || op == "minus"
		}
	}
	// What orders a UNION stands behind its last SELECT, where it was read, or behind a bracket
	p.tail(q.arms[len(q.arms)-1])
	q.limited = q.limited || len(q.arms) > 1 && q.arms[len(q.arms)-1].picks
	return q
}

// tail reads ORDER BY and what limits the rows.
func (p *parser) tail(s *selection) {
	if p.take("order", "by") {
		s.rest = append(s.rest, p.orderList()...)
	}
	for {
		switch {
		case p.take("limit"), p.take("offset"):
			s.picks = true
			p.expression()
			if p.take(",") {
				p.expression()
			}
			p.takeOne("rows", "row")
		case p.take("fetch"):
			s.picks = true
			p.takeOne("first", "next")
			p.expression()
			p.takeOne("rows", "row")
			p.need("only")
		case p.dialect == SQLServer && p.take("option"):
			p.brackets()
		default:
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
		out = append(out, p.expression())
		p.takeOne("asc", "desc")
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
	if p.takeOne("distinct", "all") == "distinct" && p.take("on") {
		s.picks = true
		p.need("(")
		p.list()
		p.need(")")
	}
	if p.take("top") {
		s.picks = true
		p.primary()
		p.take("percent")
		p.take("with", "ties")
	}
	if p.dialect == BigQuery && p.take("as") {
		p.need("struct")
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
		for p.joined(s); p.take(","); {
			p.joined(s)
		}
	}
	if p.take("where") {
		s.where = p.expression()
	}
	if p.take("group", "by") {
		if !p.take("all") {
			p.take("grouping", "sets")
			s.rest = append(s.rest, p.list()...)
		}
		if p.take("with") && p.takeOne("rollup", "cube") == "" {
			p.fail()
		}
	}
	if p.take("having") {
		s.rest = append(s.rest, p.expression())
	}
	for more := p.take("window"); more; more = p.take(",") {
		p.name()
		p.need("as")
		p.brackets()
	}
	if p.take("qualify") {
		s.picks = true
		s.rest = append(s.rest, p.expression())
	}
	p.tail(s)
	return s
}

func (p *parser) list() []*expr {
	out := []*expr{p.expression()}
	for p.take(",") {
		out = append(out, p.expression())
	}
	return out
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
					it.out = append(it.out, p.names()...)
				} else {
					it.out = append(it.out, strings.ToLower(p.name()))
				}
			default:
				it.known = false
				p.brackets()
			}
		}
	}
	if p.dialect == SQLServer && p.named() && p.peek(1).is("=") {
		name := strings.ToLower(p.name())
		p.i++
		return item{e: p.expression(), name: name}
	}
	it := item{e: p.expression()}
	if it.e.kind == columnExpr {
		it.name = strings.ToLower(it.e.path[len(it.e.path)-1])
	}
	if t := p.at(); p.take("as") {
		if t = p.at(); t.kind != stringToken && !t.name() {
			p.fail()
		}
		p.i++
		it.name = strings.ToLower(t.text)
	} else if p.named() {
		it.name = strings.ToLower(p.name())
	}
	return it
}

// star reads * and t.*, with the name before it.
func (p *parser) star() ([]string, bool) {
	n := 0
	var of []string
	for ; (p.peek(n).name() || p.peek(n).kind == paramToken) && p.peek(n+1).is("."); n += 2 {
		of = append(of, p.peek(n).text)
	}
	// PostgreSQL writes a whole row as t.*::t
	if !p.peek(n).is("*") || p.peek(n+1).is("::") {
		return nil, false
	}
	p.i += n + 1
	return of, true
}

// path reads a table's name with those above it. An empty part is one filled in later.
func (p *parser) path() []string {
	var out []string
	for {
		switch t := p.at(); {
		case t.kind == paramToken, len(out) > 0 && t.kind == wordToken:
			out = append(out, t.text)
			p.i++
		case t.kind == quotedToken && p.dialect == BigQuery:
			out = append(out, strings.Split(p.name(), ".")...)
		default:
			out = append(out, p.name())
			// BigQuery has projects with a dash in their name, without quotes
			for p.dialect == BigQuery && p.at().is("-") && p.at().start == p.peek(-1).end && p.peek(1).start == p.at().end {
				out[len(out)-1] += "-" + p.peek(1).text
				p.i += 2
			}
		}
		if !p.take(".") {
			return out
		}
	}
}

// joined reads one table and all that is joined to it, and gives them.
func (p *parser) joined(s *selection) []*relation {
	defer p.deeper()()
	left := p.relation(s)
	for {
		start := p.i
		side := p.takeOne("left", "right", "full", "inner", "cross", "outer")
		apply := (side == "cross" || side == "outer") && p.take("apply")
		if !apply {
			if side != "outer" && side != "cross" {
				p.take("outer")
			}
			if !p.take("join") {
				if p.i != start {
					p.fail()
				}
				return left
			}
		}
		right := p.relation(s)
		o := &on{left: slices.Clone(left), right: right, both: side == "full", outer: side == "left" || side == "right" || side == "full"}
		right[0].lateral = right[0].lateral || apply
		if side == "left" || side == "full" || side == "outer" {
			o.optional = append(o.optional, right...)
		}
		if side == "right" || side == "full" {
			o.optional = append(o.optional, left...)
		}
		for _, r := range o.optional {
			r.nullable = true
		}
		switch {
		case p.take("on"):
			o.e = p.expression()
		case p.take("using"):
			o.using = p.names()
		case side == "cross" || right[0].lateral || p.dialect == MySQL:
		default:
			// Among them a JOIN b JOIN c ON … ON …, which nobody writes by hand
			p.fail()
		}
		s.ons = append(s.ons, o)
		left = append(left, right...)
	}
}

func (p *parser) relation(s *selection) []*relation {
	defer p.deeper()()
	r := &relation{lateral: p.take("lateral")}
	switch t := p.at(); {
	case p.see("(", "values"):
		// Rows written out are no table of the catalogue
		p.i += 2
		for more := true; more; more = p.take(",") {
			p.take("row")
			p.need("(")
			row := p.list()
			r.values, s.rest = append(r.values, row), append(s.rest, row...)
			p.need(")")
		}
		p.need(")")
	case p.take("("):
		if !p.startsQuery() {
			inner := p.joined(s)
			p.need(")")
			return inner
		}
		r.query = p.query()
		p.need(")")
	case t.kind == tableToken:
		r.path, r.template = t.parts, true
		p.i++
	default:
		if r.path = p.path(); p.see("(") {
			// A function's rows are nothing the catalogue knows
			p.call("")
			p.take("with", "ordinality")
			r.path = nil
		}
	}
	p.hint()
	if len(s.relations) >= maxRelations {
		p.fail()
	}
	if p.take("as") || p.named() {
		r.alias = strings.ToLower(p.name())
		p.hint()
		if r.values != nil && p.see("(") {
			r.names = p.names()
		} else if p.see("(") {
			// Names given to its columns
			p.brackets()
			if r.path = nil; r.query != nil {
				r.query.renamed = true
			}
		}
	}
	p.hint()
	s.relations = append(s.relations, r)
	return []*relation{r}
}

// hint passes over SQL Server's WITH (NOLOCK), which may stand without WITH.
func (p *parser) hint() {
	if p.dialect == SQLServer && (p.see("(", "nolock") || p.see("with", "(")) {
		p.take("with")
		p.brackets()
	}
}

func (p *parser) expression() *expr {
	defer p.deeper()()
	out := p.and()
	if p.see("or") {
		out = &expr{args: []*expr{out}}
		for p.take("or") {
			out.args = append(out.args, p.and())
		}
	}
	return out
}

func (p *parser) and() *expr {
	out := p.not()
	if p.see("and") {
		out = &expr{kind: andExpr, args: []*expr{out}}
		for p.take("and") {
			out.args = append(out.args, p.not())
		}
	}
	return out
}

func (p *parser) not() *expr {
	if p.take("not") {
		defer p.deeper()()
		return negate(p.not())
	}
	return p.comparison()
}

func negate(e *expr) *expr {
	if e.kind == isExpr || e.kind == inExpr {
		// NOT a IS NULL, as programs write it
		e.negated = !e.negated
		return e
	}
	return &expr{kind: notExpr, args: []*expr{e}}
}

// same is a = b that takes two NULLs as equal.
func same(a, b *expr) *expr {
	if uncast(a).kind == wordExpr {
		a, b = b, a
	}
	if v := uncast(b); v.kind == wordExpr && (v.text == "NULL" || a.test()) {
		return &expr{kind: isExpr, text: v.text, args: []*expr{a}}
	}
	return &expr{kind: compareExpr, text: "=", args: []*expr{a, b}}
}

// test reports whether an expression is true or false by its form.
func (e *expr) test() bool {
	return e.kind == isExpr || e.kind == inExpr || e.kind == compareExpr || e.kind == notExpr || e.kind == andExpr || e.kind == callExpr && e.text == "exists"
}

func (p *parser) comparison() *expr {
	left := p.arithmetic()
	for {
		if p.take("is") {
			negated := p.take("not")
			if p.take("distinct", "from") {
				left = same(left, p.arithmetic())
				if !negated {
					left = negate(left)
				}
				continue
			}
			what := strings.ToUpper(p.takeOne("null", "true", "false"))
			if what == "" {
				p.fail()
			}
			left = &expr{kind: isExpr, text: what, args: []*expr{left}, negated: negated}
			continue
		}
		if p.see("overlaps", "(") {
			p.i++
			left = &expr{args: []*expr{left, p.arithmetic()}}
			continue
		}
		if p.dialect == MySQL && p.take("<=>") {
			left = same(left, p.arithmetic())
			continue
		}
		negated := p.take("not")
		switch op := p.takeOne("in", "between", "like", "ilike", "rlike", "regexp", "~~", "~~*", "!~~", "!~~*", "=", "<>", "!=", "<=", ">=", "<", ">"); op {
		case "":
			if negated {
				p.fail()
			}
			return left
		case "in":
			left = p.in(left, negated)
		case "between":
			low := p.arithmetic()
			p.need("and")
			left = &expr{args: []*expr{left, low, p.arithmetic()}}
		case "like", "ilike", "rlike", "regexp", "~~", "~~*", "!~~", "!~~*":
			left = &expr{args: []*expr{left, p.arithmetic()}}
			if p.take("escape") {
				p.primary()
			}
		default:
			right := p.arithmetic()
			// a = ANY (ARRAY[1, 2]) is a list and a <> ALL (ARRAY[1, 2]) is NOT IN, as PostgreSQL writes them in its views
			if none := op == "<>" && right.text == "all"; (none || op == "=" && right.text == "any") && right.kind == callExpr && len(right.args) == 1 {
				if list := listed(right.args[0]); len(list) > 0 {
					left = &expr{kind: inExpr, negated: none, args: append([]*expr{left}, list...)}
					continue
				}
			}
			left = &expr{kind: compareExpr, text: strings.Replace(op, "!=", "<>", 1), args: []*expr{left, right}}
		}
	}
}

func (p *parser) in(left *expr, negated bool) *expr {
	e := &expr{kind: inExpr, args: []*expr{left}, negated: negated}
	if p.at().kind == paramToken {
		e.args = append(e.args, p.primary())
		return e
	}
	// BigQuery has IN UNNEST(['a', 'b'])
	list := p.dialect == BigQuery && p.take("unnest")
	p.need("(")
	switch {
	case p.startsQuery():
		e.query = p.query()
	case list && p.see("["):
		e.args = append(e.args, p.primary().args...)
	default:
		e.args = append(e.args, p.list()...)
	}
	p.need(")")
	return e
}

// listed are the values of an array, unless a cast around it may change them.
func listed(e *expr) []*expr {
	for e.kind == castExpr {
		if of, array := strings.CutSuffix(e.text, "[]"); !array || !plainText[of] {
			return nil
		}
		e = e.args[0]
	}
	if e.text != "array" {
		return nil
	}
	return e.args
}

func uncast(e *expr) *expr {
	for e.kind == castExpr {
		e = e.args[0]
	}
	return e
}

// arithmetic reads all operators that bind more than a comparison, whose order among themselves says nothing here. In MySQL || is OR, so a statement with it is skipped.
func (p *parser) arithmetic() *expr {
	left := p.unary()
	for {
		op := p.takeOne("+", "-", "*", "/", "%", "div", "mod", "||", "->", "->>", "#>", "#>>", "@>", "<@", "~", "~*", "!~", "!~*", "&", "|", "^", "&&", "@@", "?|", "?&")
		if op == "" {
			return left
		}
		if p.dialect == MySQL && (op == "||" || op == "&&") {
			p.fail()
		}
		left = &expr{args: []*expr{left, p.unary()}}
	}
}

func (p *parser) unary() *expr {
	if p.takeOne("-", "+", "~") != "" {
		defer p.deeper()()
		return &expr{args: []*expr{p.unary()}}
	}
	e := p.primary()
	for {
		switch {
		case p.take("::"):
			e = &expr{kind: castExpr, text: p.typeName(), args: []*expr{e}}
		case p.take("["):
			e = &expr{args: []*expr{e, p.expression()}}
			p.need("]")
		case p.dialect == Snowflake && p.take(":"):
			p.path()
			e = &expr{args: []*expr{e}}
		case p.take("collate"):
			p.path()
			e = &expr{kind: castExpr, text: "collate", args: []*expr{e}}
		case p.take("at", "time", "zone"):
			e = &expr{kind: castExpr, text: "time zone", args: []*expr{e, p.primary()}}
		default:
			return e
		}
	}
}

func (p *parser) typeName() string {
	t := p.at()
	if !t.name() {
		p.fail()
	}
	p.i++
	out := strings.ToLower(t.text)
	if p.takeOne("precision", "varying", "unsigned", "signed", "integer") == "varying" && strings.HasPrefix(out, "char") {
		out = "varchar"
	}
	if p.see("(") {
		p.brackets()
		out += "()"
	} else if p.dialect == SQLServer && plainText[out] && out != "text" {
		// Without a length it cuts at 30
		out += "()"
	}
	if p.dialect == MySQL && p.take("charset") {
		p.name()
	}
	if p.see("with", "time") || p.see("without", "time") {
		p.i++
		p.need("time", "zone")
	}
	for p.take("[", "]") {
		out += "[]"
	}
	return out
}

func (p *parser) primary() *expr {
	defer p.deeper()()
	t := p.at()
	switch {
	case t.kind == stringToken, t.kind == numberToken:
		p.i++
		return &expr{kind: map[kind]exprKind{stringToken: stringExpr, numberToken: numberExpr}[t.kind], text: t.text}
	case t.kind == paramToken && !p.peek(1).is("."):
		p.i++
		return &expr{}
	case p.take("("):
		out := &expr{}
		if p.startsQuery() {
			out = &expr{kind: queryExpr, query: p.query()}
		} else if !p.see(")") {
			out.args = p.list()
		}
		p.need(")")
		if len(out.args) == 1 {
			return out.args[0]
		}
		return out
	case p.see("array", "["), p.dialect != SQLServer && p.see("["):
		p.take("array")
		p.i++
		e := &expr{text: "array"}
		if !p.see("]") {
			e.args = p.list()
		}
		p.need("]")
		return e
	case t.is("null"), t.is("true"), t.is("false"):
		p.i++
		return &expr{kind: wordExpr, text: strings.ToUpper(t.low)}
	case p.take("case"):
		return p.cases()
	case p.see("cast", "("), p.see("try_cast", "("), p.see("safe_cast", "("):
		p.i += 2
		e := &expr{kind: castExpr, args: []*expr{p.expression()}}
		p.need("as")
		e.text = p.typeName()
		p.need(")")
		return e
	case p.take("interval"):
		p.unary()
		if units[p.at().low] {
			p.i++
		}
		return &expr{}
	case t.kind == wordToken && p.peek(1).kind == stringToken && typeWords[t.low]:
		p.i += 2
		return &expr{}
	case t.kind == wordToken && reserved[t.low] && (!callable[t.low] || !p.peek(1).is("(")):
		p.fail()
	}
	return p.column()
}

func (p *parser) cases() *expr {
	e := &expr{}
	if !p.see("when") {
		e.args = append(e.args, p.expression())
	}
	for p.take("when") {
		// What a query in it finds may be what is not wanted
		e.args = append(e.args, &expr{negated: true, args: []*expr{p.expression()}})
		p.need("then")
		e.args = append(e.args, p.expression())
	}
	if p.take("else") {
		e.args = append(e.args, p.expression())
	}
	p.need("end")
	return e
}

// column reads a column's name or a function with its brackets.
func (p *parser) column() *expr {
	var path []string
	for {
		t := p.at()
		if t.kind != paramToken && !t.name() {
			p.fail()
		}
		path = append(path, t.text)
		p.i++
		if !p.take(".") {
			break
		}
		if p.take("*") {
			// A whole row
			return &expr{kind: columnExpr, path: append(path, "*")}
		}
	}
	if p.see("(") {
		return p.call(strings.ToLower(strings.Join(path, ".")))
	}
	return &expr{kind: columnExpr, path: path}
}

func (p *parser) call(name string) *expr {
	e := &expr{kind: callExpr, text: name}
	p.need("(")
	if name == "trim" && (p.see("both") || p.see("leading") || p.see("trailing")) && !p.peek(1).is(")") && !p.peek(1).is(",") && !p.peek(1).is(".") {
		p.i++
		p.take("from")
	}
	if !p.see(")") {
		p.arguments(e)
	}
	p.need(")")
	if p.take("within", "group") {
		p.brackets()
	}
	if p.take("filter") {
		p.need("(", "where")
		e.args = append(e.args, p.expression())
		p.need(")")
	}
	if p.takeOne("ignore", "respect") != "" {
		p.need("nulls")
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
	p.takeOne("distinct", "all")
	for {
		if of, ok := p.star(); ok {
			all := &expr{}
			if len(of) > 0 {
				all = &expr{kind: columnExpr, path: append(of, "*")}
			}
			e.args = append(e.args, all)
		} else if p.startsQuery() {
			e.args = append(e.args, &expr{kind: queryExpr, query: p.query()})
		} else {
			if p.peek(1).is("=>") {
				p.i += 2
			}
			e.args = append(e.args, p.expression())
			if p.take("as") {
				// STRUCT(a AS b), or a type
				p.typeName()
			}
		}
		if p.takeOne(",", "from", "for") == "" {
			break
		}
	}
	if p.takeOne("ignore", "respect") != "" {
		p.need("nulls")
	}
	if p.take("order", "by") {
		p.orderList()
	}
	if p.takeOne("separator", "limit") != "" {
		p.primary()
	}
}
