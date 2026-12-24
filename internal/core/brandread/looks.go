package brandread

import (
	"cmp"
	"context"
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
	color   = regexp.MustCompile(`(?i)#(?:[0-9a-f]{8}|[0-9a-f]{6}|[0-9a-f]{3,4})\b|(?:rgba?|hsla?|oklch)\([^()]{1,60}(?:\([^()]{1,60}\)[^()]{0,20})?\)`)
	parts   = regexp.MustCompile(`-?\d*\.?\d+%?`)
	bareHSL = regexp.MustCompile(`^\d{1,3}(?:\.\d+)?(?:deg)?[, ]\s*\d{1,3}(?:\.\d+)?%[, ]\s*\d{1,3}(?:\.\d+)?%$`)
	bareRGB = regexp.MustCompile(`^\d{1,3}[, ]\s*\d{1,3}[, ]\s*\d{1,3}$`)
	// main is a custom property for the colour that stands for a company.
	main = regexp.MustCompile(`(?i)brand|primary|accent`)
	// aside is one for a state, a ground or a shade of it.
	aside = regexp.MustCompile(`(?i)hover|active|light|dark|foreground|contrast|text|disabled|border|muted|subtle`)
	// state is a rule or a property for what a page says of itself, for a notice someone else put on it or for the site of another, whose colours stand for no company.
	state = regexp.MustCompile(`(?i)high-?contrast|kontrast|wcag|error|danger|warning|success|invalid|fail|alert|destructive|notif|toast|(?:^|[^a-z])info(?:[^a-z]|$)|cookie|consent|onetrust|\bot-|\bcky|chart|facebook|twitter|linkedin|youtube|instagram|whatsapp|pinterest|--color--(?:vivid|luminous|pale|light|cyan)`)
	// shade is one of a palette that a page may define whole and use little of.
	shade = regexp.MustCompile(`-\d{2,3}$`)
	// button and band are rules for what a company paints in its own colour.
	button = regexp.MustCompile(`(?i)primary|brand|cta|btn|button`)
	band   = regexp.MustCompile(`(?i)header|masthead|navbar|footer|hero`)
	// all is a rule for the whole text of a page.
	all = regexp.MustCompile(`(?i)(?:^|[\s,}/])(?:body|html|:root)\s*(?:,|$)`)
	// variable is the use of a custom property.
	variable = regexp.MustCompile(`var\(\s*(--[\w-]{1,80})[^()]*\)`)
	// stock are the colours Bootstrap and a few site builders put on every site that uses them, whoever's it is
	stock = []string{"#007bff", "#0d6efd", "#0056b3", "#28a745", "#198754", "#dc3545", "#ffc107", "#17a2b8", "#0dcaf0", "#6610f2", "#6f42c1", "#e83e8c", "#d63384", "#fd7e14", "#20c997", "#3898ec", "#6ec1e4", "#61ce70"}
	// plainName is the name of a font.
	plainName = regexp.MustCompile(`^[\p{L}\d][\p{L}\d .+-]{0,39}$`)
	shorthand = regexp.MustCompile(`(?i)\d(?:px|r?em|pt|%|vw|ch)?(?:\s*/\s*[\d.]+(?:px|r?em|%)?)?\s+([^\d/].*)$`)
	iconFont  = regexp.MustCompile(`(?i)icon|awesome|glyph|symbol|emoji`)
)

// rule is what its selector says of a rule, read once for all that stands in it.
type rule struct {
	state, aside, button, band, all bool
	// night is whether it only holds on a dark page, where the same colour is another shade
	night bool
}

var (
	night     = regexp.MustCompile(`(?i)[^a-z]dark\b|\bdark-(?:mode|theme)`)
	nightOnly = regexp.MustCompile(`(?i)@media[^{]*prefers-color-scheme:\s*dark`)
)

func ruleOf(selector string) rule {
	return rule{state: state.MatchString(selector), aside: aside.MatchString(selector), button: button.MatchString(selector), band: band.MatchString(selector), all: all.MatchString(selector), night: night.MatchString(selector)}
}

// declarations calls do with each property of a style sheet, its value and the rule it stands in. It goes through the sheet once, whatever is in it, and leaves out what is too long to be a colour or a font. It stops when ctx is over.
func declarations(ctx context.Context, sheet string, do func(in rule, property, value string)) {
	var now rule
	// depth is how deep in braces it is, and dark how deep the part for dark screens began, or 0 outside one
	depth, dark := 0, 0
	for len(sheet) > 0 && ctx.Err() == nil {
		end := strings.IndexAny(sheet, ";{}")
		if end < 0 {
			end = len(sheet) - 1
		}
		text, last := sheet[:end+1], sheet[end]
		sheet = sheet[end+1:]
		if last == '{' {
			selector := text[max(0, len(text)-1-maxValue) : len(text)-1]
			depth++
			if dark == 0 && nightOnly.MatchString(selector) {
				dark = depth
			}
			now = ruleOf(selector)
			now.night = now.night || dark > 0
			continue
		}
		in := now
		if last == '}' {
			now = rule{}
			if depth == dark {
				dark = 0
			}
			depth = max(0, depth-1)
		}
		property, value, ok := strings.Cut(text, ":")
		if !ok || len(value) > maxValue || len(property) > maxValue {
			continue
		}
		// What is before it, such as a comment, is no part of its name
		if f := strings.Fields(property); len(f) > 0 {
			do(in, strings.ToLower(f[len(f)-1]), strings.TrimSpace(strings.TrimRight(value, ";{}")))
		}
	}
}

// colors are the colours of a page that are no grey, the likeliest to stand for the company first.
func colors(ctx context.Context, theme string, css []string) []string {
	score := map[string]float64{}
	// A colour is often named once and used by its name, where the last of several stands
	named := map[string]string{}
	for _, sheet := range css {
		declarations(ctx, sheet, func(in rule, property, value string) {
			if strings.HasPrefix(property, "--") && !in.night && !in.state && len(named) < 5000 {
				named[property] = parted(value)
			}
		})
	}
	add := func(text string, points float64) {
		if strings.Contains(text, "var(--") {
			text = variable.ReplaceAllStringFunc(text, func(use string) string {
				if value := named[strings.ToLower(variable.FindStringSubmatch(use)[1])]; color.MatchString(value) {
					return value
				}
				return use
			})
		}
		for _, c := range color.FindAllString(text, 8) {
			if hex, ok := hexOf(c); ok && !slices.Contains(stock, hex) {
				score[hex] += points
			}
		}
	}
	add(theme, 15)
	for _, sheet := range css {
		declarations(ctx, sheet, func(in rule, property, value string) {
			if in.state || state.MatchString(property) {
				return
			}
			if in.night {
				return
			}
			less := 1.0
			if in.aside {
				less = 0.5
			}
			if strings.HasPrefix(property, "--") {
				value = parted(value)
			}
			switch {
			case strings.HasPrefix(property, "--") && main.MatchString(property):
				if aside.MatchString(property) {
					add(value, 3)
				} else {
					add(value, 20)
				}
			case strings.HasPrefix(property, "--") && shade.MatchString(property):
			case strings.HasPrefix(property, "background") && in.button:
				add(value, 6*less)
			case strings.HasPrefix(property, "background") && in.band:
				add(value, 4*less)
			case strings.HasPrefix(property, "background"):
				add(value, 2*less)
			case property == "color", property == "fill", strings.HasPrefix(property, "border"), strings.HasPrefix(property, "--"):
				add(value, less)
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

// parted is the value of a custom property, with hsl() or rgb() around one that gives only the parts, for these to be written where it is used.
func parted(value string) string {
	switch {
	case bareHSL.MatchString(value):
		return "hsl(" + value + ")"
	case bareRGB.MatchString(value):
		return "rgb(" + value + ")"
	}
	return value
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
	var r, g, b float64
	alpha := 1.0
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
		// How much it lets through may stand in a variable, whose name can hold a number
		s, _, _ = strings.Cut(s, "var(")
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
		switch {
		case strings.HasPrefix(s, "hsl"):
			r, g, b = fromHSL(of(0, 360), of(1, 1), of(2, 1))
		case strings.HasPrefix(s, "oklch"):
			r, g, b = fromOKLCH(of(0, 1), of(1, 0.4), of(2, 360))
		default:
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

// fromOKLCH follows the conversion CSS Color 4 gives. A colour outside what a screen shows is cut to its edge.
func fromOKLCH(l, c, h float64) (r, g, b float64) {
	a, d := c*math.Cos(h*math.Pi/180), c*math.Sin(h*math.Pi/180)
	cube := func(v float64) float64 { return v * v * v }
	x, y, z := cube(l+0.3963377774*a+0.2158037573*d), cube(l-0.1055613458*a-0.0638541728*d), cube(l-0.0894841775*a-1.2914855480*d)
	part := func(v float64) float64 {
		if v <= 0.0031308 {
			return 255 * 12.92 * v
		}
		return 255 * (1.055*math.Pow(v, 1/2.4) - 0.055)
	}
	return part(4.0767416621*x - 3.3077115913*y + 0.2309699292*z), part(-1.2684380046*x + 2.6097574011*y - 0.3413193965*z), part(-0.0041960863*x - 0.7034186147*y + 1.7076147010*z)
}

// font is the font of a page's text, or else the one most of its rules name, and which of sans and serif comes nearest to it. One for code is left out, since most pages have it beside that of their text.
func font(ctx context.Context, css []string) (name, kind string) {
	type use struct {
		name, kind string
		count      int
	}
	uses := map[string]*use{}
	for _, sheet := range css {
		declarations(ctx, sheet, func(in rule, property, value string) {
			if property == "font" {
				// The family follows the size
				m := shorthand.FindStringSubmatch(value)
				if m == nil {
					return
				}
				property, value = "font-family", m[1]
			}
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
			if property == "font-family" && in.all {
				uses[first].count += 100
			}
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
