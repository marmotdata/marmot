package snowflake

import (
	"strconv"
	"strings"
	"time"
)

// The SQL API's jsonv2 format sends every value as a string or null, typed by the column's rowType entry: numbers as decimal text, booleans as "true" or "false", dates as days since 1970-01-01, times and timestamps as seconds since the epoch with a fraction, and a TIMESTAMP_TZ with its offset in minutes plus 1440 after a space.

// convert turns one jsonv2 value into the Go value a query result carries.
func convert(col column, v *string) any {
	if v == nil {
		return nil
	}
	s := *v
	switch strings.ToLower(col.Type) {
	case "fixed":
		if col.Scale == 0 {
			if n, err := strconv.ParseInt(s, 10, 64); err == nil {
				return n
			}
		}
		return s
	case "real":
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f
		}
		return s
	case "boolean":
		if b, err := strconv.ParseBool(s); err == nil {
			return b
		}
		return s
	case "date":
		if days, err := strconv.ParseInt(s, 10, 64); err == nil {
			return time.Unix(days*86400, 0).UTC().Format(time.DateOnly)
		}
		return s
	case "time":
		if t, ok := epoch(s); ok {
			return t.UTC().Format("15:04:05.999999999")
		}
		return s
	case "timestamp_ntz", "timestamp_ltz", "timestamp_tz":
		if t, ok := timestamp(s); ok {
			return t.Format(time.RFC3339Nano)
		}
		return s
	default:
		return s
	}
}

// timestamp reads a jsonv2 timestamp, with the TIMESTAMP_TZ offset when one follows.
func timestamp(s string) (time.Time, bool) {
	value, offset, hasOffset := strings.Cut(strings.TrimSpace(s), " ")
	t, ok := epoch(value)
	if !ok {
		return time.Time{}, false
	}
	if hasOffset {
		if m, err := strconv.Atoi(offset); err == nil {
			return t.In(time.FixedZone("", (m-1440)*60)), true
		}
	}
	return t.UTC(), true
}

// epoch reads seconds since the epoch with an optional fraction of up to nine digits.
func epoch(s string) (time.Time, bool) {
	secPart, fracPart, _ := strings.Cut(s, ".")
	sec, err := strconv.ParseInt(secPart, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	var nanos int64
	if fracPart != "" {
		if len(fracPart) > 9 {
			fracPart = fracPart[:9]
		}
		fracPart += strings.Repeat("0", 9-len(fracPart))
		if nanos, err = strconv.ParseInt(fracPart, 10, 64); err != nil {
			return time.Time{}, false
		}
		if strings.HasPrefix(secPart, "-") {
			nanos = -nanos
		}
	}
	return time.Unix(sec, nanos), true
}

// row reads one row of a result by column name, whatever the case of the name: SHOW commands name their columns in lower case and INFORMATION_SCHEMA views in upper case.
type row struct {
	cols  []column
	index map[string]int
	data  []*string
}

func (r *result) each(fn func(row) error) error {
	index := make(map[string]int, len(r.Columns))
	for i, c := range r.Columns {
		index[strings.ToUpper(c.Name)] = i
	}
	for _, d := range r.Rows {
		if err := fn(row{cols: r.Columns, index: index, data: d}); err != nil {
			return err
		}
	}
	return nil
}

func (r row) ptr(name string) *string {
	i, ok := r.index[strings.ToUpper(name)]
	if !ok || i >= len(r.data) {
		return nil
	}
	return r.data[i]
}

// str returns a column's text, or "" when it is null or absent.
func (r row) str(name string) string {
	if p := r.ptr(name); p != nil {
		return *p
	}
	return ""
}

// num returns a whole-number column and whether it held one.
func (r row) num(name string) (int64, bool) {
	p := r.ptr(name)
	if p == nil {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(*p), 10, 64)
	if err != nil {
		f, ferr := strconv.ParseFloat(strings.TrimSpace(*p), 64)
		if ferr != nil {
			return 0, false
		}
		return int64(f), true
	}
	return n, true
}

// yes reads a flag that Snowflake writes as YES, Y, true or ON.
func (r row) yes(name string) bool {
	switch strings.ToUpper(strings.TrimSpace(r.str(name))) {
	case "YES", "Y", "TRUE", "ON":
		return true
	}
	return false
}

// time returns a timestamp column in RFC 3339, or "" when it is null or not a timestamp.
func (r row) time(name string) string {
	p := r.ptr(name)
	if p == nil {
		return ""
	}
	if t, ok := timestamp(*p); ok {
		return t.UTC().Format(time.RFC3339)
	}
	return ""
}

// value returns a column converted as a query result would carry it.
func (r row) value(name string) any {
	i, ok := r.index[strings.ToUpper(name)]
	if !ok || i >= len(r.data) {
		return nil
	}
	return convert(r.cols[i], r.data[i])
}
