package sqlwitness

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// plainValue is text that reads as a label, and longNumber digits enough for a phone or an account, as tablefacts has them.
var (
	plainValue  = regexp.MustCompile(`^[\pL\pN][\pL\pN\pM _./&+:#%()-]*$`)
	longNumber  = regexp.MustCompile(`(?:[0-9][^0-9]*){7}`)
	plainNumber = regexp.MustCompile(`^\d{1,6}(?:\.\d{0,6})?$`)
	isSwitch    = regexp.MustCompile(`(?i)^(?:is|has)_|^(?:is|has)[A-Z]`)
	yesNoType   = regexp.MustCompile(`(?i)^(?:bool|boolean|bit|bit\(1\)|tinyint\(1\))$`)
	textType    = regexp.MustCompile(`(?i)^(?:text|string|n?varchar|character varying)(?:\(\d+\))?$`)
	plainText   = wordSet(`text string varchar nvarchar bpchar`)
	yesNoCast   = wordSet(`bit bool boolean`)
)

const maxValue = 40

func (c *Column) yesNo() bool { return yesNoType.MatchString(c.Type) || isSwitch.MatchString(c.Name) }

// kept is a value as SQL writes it, or false when it may not be kept beside the column. Nought says nothing of anybody, and yes and no are all that a switch holds.
func (c *Column) kept(e *expr) (string, bool) {
	// Text of any length is what it was, and any other type may change the value
	for e.kind == castExpr && (plainText[e.text] || yesNoCast[e.text] && c.yesNo()) {
		e = e.args[0]
	}
	switch {
	case c.Held:
		return "", false
	case e.kind == wordExpr:
		return strings.ToLower(e.text), e.text != "NULL" && c.yesNo()
	case e.kind == numberExpr:
		return e.text, e.text == "0" || e.text == "1" && c.yesNo() || c.Values && plainNumber.MatchString(e.text)
	default:
		return "'" + e.text + "'", e.kind == stringExpr && c.Values && utf8.RuneCountInString(e.text) <= maxValue && plainValue.MatchString(e.text) && !longNumber.MatchString(e.text)
	}
}

var flipped = map[string]string{"=": "=", "<>": "<>", "<": ">", "<=": ">=", ">": "<", ">=": "<="}

func isLiteral(e *expr) bool {
	e = uncast(e)
	return e.kind == stringExpr || e.kind == numberExpr || e.kind == wordExpr
}

// condition reads a condition on one column, with the column. It is none when a value in it may not be kept.
func (r *selectionReader) condition(e *expr) (c Condition, h hit, ok bool) {
	on := e
	var values []*expr
	switch {
	case e.kind == columnExpr:
		c.Op, values = "=", []*expr{{kind: wordExpr, text: "TRUE"}}
	case e.kind == notExpr:
		on, c.Op, values = e.args[0], "=", []*expr{{kind: wordExpr, text: "FALSE"}}
	case e.kind == isExpr:
		on, c.Op = e.args[0], "IS "+e.text
		if e.negated {
			c.Op = "IS NOT " + e.text
		}
	case e.kind == inExpr && e.query == nil:
		on, c.Op, values = e.args[0], "IN", e.args[1:]
		if e.negated {
			c.Op = "NOT IN"
		}
	case e.kind == compareExpr:
		on, c.Op, values = e.args[0], e.text, e.args[1:]
		if isLiteral(on) {
			on, c.Op, values = e.args[1], flipped[e.text], e.args[:1]
		}
	default:
		return c, h, false
	}
	if on.kind == castExpr && plainText[on.text] && !slices.ContainsFunc(values, func(v *expr) bool { return uncast(v).kind != stringExpr }) {
		on = on.args[0]
	}
	if on.kind != columnExpr || len(values) > maxValues {
		return c, h, false
	}
	if h = r.resolve(r.s, on.path); h.state != found || h.column == nil {
		return c, h, false
	}
	for _, v := range values {
		text, ok := h.column.kept(v)
		if !ok {
			return c, h, false
		}
		c.Values = append(c.Values, text)
	}
	slices.Sort(c.Values)
	c.Values = slices.Compact(c.Values)
	if len(c.Values) == 1 && strings.HasSuffix(c.Op, "IN") {
		c.Op = map[string]string{"IN": "=", "NOT IN": "<>"}[c.Op]
	}
	c.Table, c.Column = h.base.table.ID, h.column.Name
	c.text = h.base.table.said + "." + c.Column + " " + c.Op
	if strings.HasSuffix(c.Op, "IN") {
		c.text += " (" + strings.Join(c.Values, ", ") + ")"
	} else if len(c.Values) == 1 {
		c.text += " " + c.Values[0]
	}
	return c, h, true
}
