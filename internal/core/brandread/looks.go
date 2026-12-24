package brandread

import (
	"cmp"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// maxValue is the longest value of a property that is looked at.
const maxValue = 400

var (
	// color is a colour as hex digits or by its parts.
	color = regexp.MustCompile(`(?i)#(?:[0-9a-f]{8}|[0-9a-f]{6}|[0-9a-f]{3,4})\b|(?:rgb|hsl)a?\([^()]{1,60}\)`)
	parts = regexp.MustCompile(`-?\d*\.?\d+%?`)
	// main is a custom property for the colour that stands for a company.
	main = regexp.MustCompile(`(?i)brand|primary|accent`)
	// aside is one for a state, a ground or a shade of it.
	aside = regexp.MustCompile(`(?i)hover|active|light|dark|foreground|contrast|text|disabled|border|muted|subtle`)
	// stock are the colours Bootstrap puts on every site that uses it, whoever's it is
	stock = []string{"#007bff", "#0d6efd", "#0056b3", "#28a745", "#198754", "#dc3545", "#ffc107", "#17a2b8", "#0dcaf0", "#6610f2", "#6f42c1", "#e83e8c", "#d63384", "#fd7e14", "#20c997"}
	// plainName is the name of a font.
	plainName = regexp.MustCompile(`^[\p{L}\d][\p{L}\d .+-]{0,39}$`)
	iconFont  = regexp.MustCompile(`(?i)icon|awesome|glyph|symbol|emoji`)
)

// declarations calls do with each property of a style sheet and its value. It goes through the sheet once, whatever is in it, and leaves out what is too long to be a colour or a font.
func declarations(sheet string, do func(property, value string)) {
	for len(sheet) > 0 {
		end := strings.IndexAny(sheet, ";{}")
		if end < 0 {
			end = len(sheet) - 1
		}
		property, value, ok := strings.Cut(sheet[:end+1], ":")
		sheet = sheet[end+1:]
		if !ok || len(value) > maxValue || len(property) > maxValue {
			continue
		}
		// What is before it, such as a comment, is no part of its name
		if f := strings.Fields(property); len(f) > 0 {
			do(strings.ToLower(f[len(f)-1]), strings.TrimSpace(strings.TrimRight(value, ";{}")))
		}
	}
}

// colors are the colours of a page that are no grey, the likeliest to stand for the company first.
func colors(theme string, css []string) []string {
	score := map[string]float64{}
	add := func(text string, points float64) {
		for _, c := range color.FindAllString(text, 8) {
			if hex, ok := hexOf(c); ok && !slices.Contains(stock, hex) {
				score[hex] += points
			}
		}
	}
	add(theme, 15)
	for _, sheet := range css {
		declarations(sheet, func(property, value string) {
			switch {
			case strings.HasPrefix(property, "--") && main.MatchString(property):
				if aside.MatchString(property) {
					add(value, 3)
				} else {
					add(value, 20)
				}
			case strings.HasPrefix(property, "background"):
				add(value, 2)
			case property == "color", property == "fill", strings.HasPrefix(property, "border"), strings.HasPrefix(property, "--"):
				add(value, 1)
			}
		})
	}
	ranked := make([]string, 0, len(score))
	for c := range score {
		ranked = append(ranked, c)
	}
	slices.SortFunc(ranked, func(a, b string) int { return cmp.Or(cmp.Compare(score[b], score[a]), cmp.Compare(a, b)) })
	var out []string
	for _, c := range ranked {
		if len(out) == maxColors {
			break
		}
		if !slices.ContainsFunc(out, func(o string) bool { return near(o, c) }) {
			out = append(out, c)
		}
	}
	return out
}

func rgb(hex string) (r, g, b int) {
	n, _ := strconv.ParseUint(hex[1:], 16, 32)
	return int(n >> 16), int(n >> 8 & 255), int(n & 255)
}

func near(a, b string) bool {
	ar, ag, ab := rgb(a)
	br, bg, bb := rgb(b)
	return max(ar-br, br-ar)+max(ag-bg, bg-ag)+max(ab-bb, bb-ab) < 60
}

// hexOf is a colour as six hex digits. ok is false for one that cannot be read, that lets much through and for a grey, which stands for nobody.
func hexOf(s string) (string, bool) {
	s = strings.ToLower(s)
	var r, g, b, alpha float64 = 0, 0, 0, 1
	if digits, ok := strings.CutPrefix(s, "#"); ok {
		if len(digits) < 6 {
			var long strings.Builder
			for _, d := range digits {
				long.WriteString(strings.Repeat(string(d), 2))
			}
			digits = long.String()
		}
		n, err := strconv.ParseUint(digits, 16, 64)
		if err != nil {
			return "", false
		}
		if len(digits) == 8 {
			alpha = float64(n&255) / 255
			n >>= 8
		}
		r, g, b = float64(n>>16), float64(n>>8&255), float64(n&255)
	} else {
		p := parts.FindAllString(s, 5)
		if len(p) < 3 {
			return "", false
		}
		// of is a part out of whole, which a percentage gives as a share of
		of := func(i int, whole float64) float64 {
			v, _ := strconv.ParseFloat(strings.TrimSuffix(p[i], "%"), 64)
			if strings.HasSuffix(p[i], "%") {
				v = v / 100 * whole
			}
			return v
		}
		if len(p) > 3 {
			alpha = of(3, 1)
		}
		if strings.HasPrefix(s, "hsl") {
			r, g, b = fromHSL(of(0, 360), of(1, 1), of(2, 1))
		} else {
			r, g, b = of(0, 255), of(1, 255), of(2, 255)
		}
	}
	clamp := func(v float64) int { return int(math.Round(max(0, min(255, v)))) }
	ir, ig, ib := clamp(r), clamp(g), clamp(b)
	if alpha < 0.8 || max(ir, ig, ib)-min(ir, ig, ib) < 30 {
		return "", false
	}
	return fmt.Sprintf("#%02x%02x%02x", ir, ig, ib), true
}

func fromHSL(h, s, l float64) (r, g, b float64) {
	h = math.Mod(math.Mod(h, 360)+360, 360) / 30
	part := func(n float64) float64 {
		k := math.Mod(n+h, 12)
		return 255 * (l - s*min(l, 1-l)*max(-1, min(k-3, 9-k, 1)))
	}
	return part(0), part(8), part(4)
}

// font is the font most of a page's rules name, and which of sans and serif comes nearest to it. One for code is left out, since most pages have it beside that of their text.
func font(css []string) (name, kind string) {
	type use struct {
		name, kind string
		count      int
	}
	uses := map[string]*use{}
	for _, sheet := range css {
		declarations(sheet, func(property, value string) {
			if property != "font-family" && (!strings.HasPrefix(property, "--") || !strings.Contains(property, "font") || !strings.Contains(value, ",")) {
				return
			}
			stack := strings.Split(value, ",")
			first := strings.Trim(strings.TrimSpace(stack[0]), `"'`)
			if !plainName.MatchString(first) || iconFont.MatchString(first) || slices.Contains([]string{"inherit", "initial", "unset", "sans-serif", "serif", "monospace", "system-ui", "ui-sans-serif", "ui-monospace", "ui-serif"}, first) {
				return
			}
			last := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(stack[len(stack)-1]), "!important")))
			if strings.Contains(last, "mono") || strings.Contains(strings.ToLower(first), "mono") {
				return
			}
			k := "sans"
			if last == "serif" || last == "ui-serif" {
				k = "serif"
			}
			if uses[first] == nil {
				uses[first] = &use{name: first, kind: k}
			}
			uses[first].count++
		})
	}
	var most *use
	for _, u := range uses {
		if most == nil || u.count > most.count || u.count == most.count && u.name < most.name {
			most = u
		}
	}
	if most == nil {
		return "", ""
	}
	return most.name, most.kind
}
