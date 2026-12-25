package sensitivity

import (
	"regexp"
	"slices"
	"strings"
)

// How many joined each month says nothing of anyone, unless the month is that of their birth. This file reads the ways dialects cut a date to a week, a month, a quarter or a year. A day is not one of them, since few people share it.

var (
	// periodUnits are what a date may be cut to. A single m is a minute in some dialects.
	periodUnits = wordSet("year years yyyy yy isoyear quarter quarters qq month months mon mm week weeks wk ww isoweek iso_week year_month")
	// cutters take a unit, and periodFunctions name theirs.
	cutters = wordSet("date_trunc datetrunc timestamp_trunc datetime_trunc date_part datepart datename trunc datediff")
	// truncUnits are those that only Oracle's trunc takes, which mean something finer elsewhere.
	truncUnits      = wordSet("q w iw y iyyy")
	periodFunctions = wordSet(`last_day year quarter month week isoyear weekofyear weekiso yearweek monthname
		toyear toquarter tomonth tomonday toisoweek toisoyear toyyyymm toweek toyearweek tostartofyear tostartofquarter tostartofmonth tostartofweek tostartofisoyear`)
	// sameDate are functions that leave a date as it is or cut it to its day.
	sameDate = wordSet("date timestamp datetime to_date todate todatetime to_timestamp")
	// periodFormats are what a function writes of a date when that is no more than its week. The letter that is a month in one is a minute in another.
	periodFormats = map[string]*regexp.Regexp{
		"to_char": regexp.MustCompile(`(?i)^(?:(?:fm|tm)?(?:y{2,4}|iy{2,3}|q|month|mon|mm|ww|iw)|"[a-z ]*"|[-/. _])+$`),
		// A lone M is the month and the day
		"format": regexp.MustCompile(`^(?:M{2,4}|(?:y{2,4}|M{1,4}|[-/. _]){2,}|y{4})$`),
	}
	percentFormat = regexp.MustCompile(`^(?:%[YybBmUWVGgqQ]|[-/. _QW])+$`)
	// dateFormat is that of MySQL, or of Databricks without a percent sign.
	dateFormat = regexp.MustCompile(`^(?:(?:%[YybMmcUuVvXx]|[-/. _QW])+|(?:y{1,4}|M{1,4}|Q|[-/. _])+)$`)
)

func init() {
	for _, f := range []string{"strftime", "format_date", "format_datetime", "format_timestamp"} {
		periodFormats[f] = percentFormat
	}
	periodFormats["date_format"] = dateFormat
}

// period reads a column's date cut to a period and gives the column, or reads nothing.
func (r *countReader) period() ([]string, bool) {
	start := r.pos
	if path, cut, ok := r.dateValue(); ok && cut {
		return path, true
	}
	r.pos = start
	return nil, false
}

// dateValue reads a column or what is made of one, and says whether that is cut to a period.
func (r *countReader) dateValue() (path []string, cut, ok bool) {
	t, called := r.at(r.pos), r.at(r.pos+1) == token{symbolToken, "("}
	switch {
	case r.take("("):
		path, cut, ok = r.dateValue()
		ok = ok && r.take(")")
	case r.take("cast", "("), r.take("try_cast", "("), r.take("safe_cast", "("):
		path, cut, ok = r.dateValue()
		ok = ok && r.take("as") && r.typeName() && r.take(")")
	case r.take("extract", "("):
		unit := r.at(r.pos).text
		r.pos++
		if !r.take("from") {
			return nil, false, false
		}
		path, cut, ok = r.dateValue()
		cut, ok = cut || periodUnits[unit], ok && r.take(")")
	case t.kind == wordToken && called:
		r.pos += 2
		path, cut, ok = r.dateCall(t.text)
	default:
		path, ok = r.path()
	}
	for ok {
		switch {
		case r.take("::"):
			ok = r.typeName()
		case r.take("at", "time", "zone"):
			ok = r.at(r.pos).kind == stringToken
			r.pos++
		default:
			return path, cut, true
		}
	}
	return nil, false, false
}

// dateCall reads the arguments of a function, of which one is made of a column and the others say what to make of it.
func (r *countReader) dateCall(function string) (path []string, cut, ok bool) {
	format := periodFormats[function]
	// Elsewhere it writes numbers, of which a date is one
	if function == "format" && !r.only("sql-server") || format == nil && function != "dateadd" && !cutters[function] && !periodFunctions[function] && !sameDate[function] {
		return nil, false, false
	}
	cut = periodFunctions[function]
	for {
		t := r.at(r.pos)
		next := r.at(r.pos + 1)
		ends := next.kind == symbolToken && (next.text == "," || next.text == ")")
		switch {
		case t.kind == stringToken:
			// Snowflake says there of what it is the last day
			if function == "last_day" {
				return nil, false, false
			}
			said := strings.Trim(r.written[r.pos], "'")
			unit := strings.ToLower(said)
			cut = cut || format != nil && format.MatchString(said) || cutters[function] && periodUnits[unit] || function == "trunc" && truncUnits[unit]
			r.pos++
		case t.kind == numberToken && (periodFunctions[function] || function == "datediff" || function == "dateadd"):
			r.pos++
		case function == "dateadd" && t.kind == wordToken && ends && path == nil && (periodUnits[t.text] || t.text == "m"):
			// What is added to a date leaves it as fine as it is
			r.pos++
		case (cutters[function] && t.kind == wordToken && periodUnits[t.text] || t.text == "m" && function != "trunc" && cutters[function] && r.only("sql-server")) && (ends || t.text == "week" && next == token{symbolToken, "("}):
			// BigQuery has WEEK(MONDAY)
			if r.pos++; !ends {
				if r.pos += 2; !r.take(")") {
					return nil, false, false
				}
			}
			cut = true
		case path == nil:
			inside, already, known := r.dateValue()
			if !known {
				return nil, false, false
			}
			path, cut = inside, cut || already
		default:
			return nil, false, false
		}
		if r.take(")") {
			return path, cut, path != nil
		}
		if !r.take(",") {
			return nil, false, false
		}
	}
}

// only reports whether all the tables read are of one provider.
func (r *countReader) only(provider string) bool {
	return !slices.ContainsFunc(r.assets, func(a Asset) bool { return providerOf(a.MRN) != provider })
}

// typeName reads a type in a word, with its length.
func (r *countReader) typeName() bool {
	if t := r.at(r.pos); t.kind != wordToken || slices.Contains(clauseWords, t.text) {
		return false
	}
	r.pos++
	return !r.take("(") || r.number() && r.take(")")
}

// hasPeriods reports whether a column holds a date of which a period may be told: any but a birth and what is sensitive. SQLite keeps dates as text.
func hasPeriods(of Asset, c Column) bool {
	m := meaningOf(c.Name)
	return harmless(of, c.Name) && !m.own && !m.someone && (c.Type == "" || dayType.MatchString(strings.TrimSpace(c.Type)) || isText(c.Type) && providerOf(of.MRN) == "sqlite")
}
