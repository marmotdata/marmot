package brandread

import (
	"encoding/xml"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// An SVG is handed on as text for one use: the console draws it in an image element, where no script runs and nothing is fetched, and sends back the PNG it drew. It is written anew here from the shapes that were understood and nothing else, so even that has nothing to run or to fetch. What is known to take a browser long to draw is refused, and the limits below hold back the rest: an SVG made to be slow can take it a second or two, no more is known.

const (
	// maxVector is the longest SVG that is read. A logo is a few shapes.
	maxVector = 64 << 10
	// maxShapes is the most elements it draws, where each of up to maxCopies that draw one again counts as another whole SVG.
	maxShapes = 2000
	maxCopies = 4
	// maxStops is the most colours in all its gradients, and maxNames the most names its style sheets have rules for.
	maxStops = 100
	maxNames = 500
	// maxCuts is how often it may cut a shape out of another, and maxCutting how much may be written of the shapes it cuts with. Each cut draws all of them.
	maxCuts    = 16
	maxCutting = 4 << 10
	svgSpace   = "http://www.w3.org/2000/svg"
)

var (
	// shapes are the elements of an SVG that draw, or say how. An SVG with any other is left alone, such as one with scripts, HTML, images or text, whose font an image would not have.
	shapes = []string{"svg", "g", "path", "rect", "circle", "ellipse", "line", "polyline", "polygon", "defs", "linearGradient", "radialGradient", "stop", "clipPath", "mask", "use", "symbol"}
	// silent are the elements that can go without the logo becoming another one: notes, and filters, which are mostly shadows.
	silent = []string{"title", "desc", "metadata", "filter"}
	// notes are the languages drawing programs keep their own notes in, which nothing draws.
	notes = []string{"http://sodipodi.sourceforge.net/DTD/sodipodi-0.dtd", "http://www.inkscape.org/namespaces/inkscape", "http://www.w3.org/1999/02/22-rdf-syntax-ns#", "http://creativecommons.org/ns#", "http://web.resource.org/cc/", "http://purl.org/dc/elements/1.1/"}
	// measures are the attributes that say where a shape is, and measure what one of them holds: numbers and words, but no address.
	measures = []string{"d", "points", "x", "y", "x1", "x2", "y1", "y2", "cx", "cy", "r", "rx", "ry", "fx", "fy", "fr", "width", "height", "viewBox", "preserveAspectRatio", "transform", "gradientTransform", "gradientUnits", "spreadMethod", "offset", "clipPathUnits", "maskUnits", "maskContentUnits"}
	measure  = regexp.MustCompile(`^[-+.,%\w\s()]*$`)
	// plainly are the properties of a filled shape, none of which takes long to draw or changes over time.
	plainly = regexp.MustCompile(`^(?:(?:fill|clip)-rule|(?:fill|stop)-opacity|stop-color|fill|opacity|color|display|visibility|mask-type)$`)
	// ignored are the properties that change nothing about filled shapes, or only their shadow.
	ignored = regexp.MustCompile(`^(?:-inkscape-|font|text-|line-height|letter-|word-|white-space|writing-mode|direction|enable-background|isolation|overflow|solid-|color-|shape-rendering|image-rendering|stroke-|paint-order|vector-effect|baseline-|dominant-|filter$)`)
	// unset are the values that leave any property as if it were not there.
	unset = regexp.MustCompile(`(?i)^(?:none|normal|auto|inherit|initial|0)$`)
	// setting is a word, a number, a colour or a part of the same SVG.
	setting = regexp.MustCompile(`(?i)^(?:[-\w.%# ]*|(?:rgb|hsl)a?\([-\w.%, /]*\)|url\(\s*(?:#[\w.:-]+|"#[\w.:-]+"|'#[\w.:-]+')\s*\)(?: none)?)$`)
	// part is a part of the same SVG.
	part = regexp.MustCompile(`^#([\w.:-]+)$`)
	// outlined is a stroke that draws nothing. An SVG with any other is left alone, as a browser can hang for minutes on the outline of a few long curves. One in a hundred logos has one.
	outlined = regexp.MustCompile(`(?i)^(?:none|transparent|inherit|initial|)$`)
	// far is a number that lies nowhere a logo does.
	far = regexp.MustCompile(`(?i)(?:^|[^.\d])\d{6}|[\d.]e\+?\d`)
	// selector names elements by what they are, their class or their id, and not by what is around them.
	selector = regexp.MustCompile(`^\s*[.#]?[\w-]+\s*(?:,\s*[.#]?[\w-]+\s*)*$`)
	// alike are the ways of writing in which names and numbers read the same, and only those are kept.
	alike = []string{"utf-8", "iso-8859-1", "us-ascii", "windows-1252"}
)

// vector is an SVG that is nothing but shapes, written anew, or empty for any other. mainly is the colour of its shapes when they have one, and lent is whether some are left for the page around it to colour.
func vector(text string) (svg, mainly string, lent bool) {
	text = strings.TrimPrefix(strings.TrimSpace(text), "\ufeff")
	if text == "" || len(text) > maxVector || !utf8.ValidString(text) {
		return "", "", false
	}
	d := xml.NewDecoder(strings.NewReader(text))
	d.CharsetReader = func(name string, r io.Reader) (io.Reader, error) {
		if !slices.Contains(alike, strings.ToLower(name)) {
			return nil, errRefused
		}
		return r, nil
	}
	v := drawing{ids: map[string]bool{}}
	ended := false
	for {
		token, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", "", false
		}
		ok := true
		switch t := token.(type) {
		case xml.Directive:
			// A document type may name a public one, but bring none of its own along
			ok = !strings.ContainsAny(string(t), "[<")
		case xml.ProcInst:
			// Such as a style sheet of its own
			ok = t.Target == "xml"
		case xml.StartElement:
			own := t.Name.Space == svgSpace
			switch {
			case ended:
				ok = false
			case slices.Contains(notes, t.Name.Space), own && slices.Contains(silent, t.Name.Local):
				ok = v.depth > 0 && d.Skip() == nil
			case own && t.Name.Local == "style":
				// Its parts are looked at together, for none to hide in the seam between two
				var sheet string
				ok = v.depth > 0 && d.DecodeElement(&sheet, &t) == nil && v.style(sheet)
			default:
				ok = own && v.start(t)
			}
		case xml.EndElement:
			v.end(t.Name.Local)
			ended = v.depth == 0
		}
		if !ok {
			return "", "", false
		}
	}
	// Something cut that is then drawn again multiplies the work of both
	if !ended || len(v.used) > 0 && v.cuts > 0 || v.count*(1+len(v.used)) > maxShapes {
		return "", "", false
	}
	// What it draws again has to be in it, and not elsewhere in the page it was in
	for _, id := range v.used {
		if !v.ids[id] {
			return "", "", false
		}
	}
	lent = v.lent || v.classed && !v.styled || len(v.colors) == 0
	for _, c := range v.colors {
		if !near(c, v.colors[0]) {
			return v.out.String(), "", lent
		}
	}
	if len(v.colors) > 0 {
		mainly = v.colors[0]
	}
	return v.out.String(), mainly, lent
}

// drawing is an SVG while it is written anew.
type drawing struct {
	out                strings.Builder
	depth, count, cuts int
	stops, names       int
	// cutting is how deep the mask or clip path began that is being read, and with is how much was written in all of them. Nothing in one is cut or copied again, as each such step multiplies the work
	cutting, with         int
	ids                   map[string]bool
	used, colors          []string
	styled, classed, lent bool
}

// start writes an element with the attributes that draw it. It reports false for one that has more to it.
func (v *drawing) start(t xml.StartElement) bool {
	kind := t.Name.Local
	v.depth++
	v.count++
	cuts := kind == "mask" || kind == "clipPath"
	if v.count > maxShapes || !slices.Contains(shapes, kind) || v.depth == 1 && kind != "svg" || v.cutting > 0 && (cuts || kind == "use") {
		return false
	}
	if kind == "stop" {
		v.stops++
	}
	if v.stops > maxStops {
		return false
	}
	if cuts {
		v.cutting = v.depth
	}
	v.out.WriteString("<" + kind)
	if v.depth == 1 {
		v.out.WriteString(` xmlns="` + svgSpace + `"`)
	}
	seen := map[string]bool{}
	for _, a := range t.Attr {
		name, said := a.Name.Local, strings.TrimSpace(a.Value)
		if name == "base" || strings.HasPrefix(strings.ToLower(name), "on") {
			return false
		}
		// Of the attributes in another language only a link counts, which has an older and a newer name
		if seen[name] || a.Name.Space != "" && name != "href" {
			continue
		}
		ok := true
		switch {
		case name == "href":
			id := part.FindStringSubmatch(said)
			if id == nil {
				return false
			}
			if kind == "use" {
				v.used = append(v.used, id[1])
				ok = len(v.used) <= maxCopies
			}
		case name == "id":
			v.ids[said] = true
		case name == "class":
			v.classed = v.classed || v.depth > 1
		case name == "style":
			said, ok = v.plain(said)
		case slices.Contains(measures, name):
			ok = measure.MatchString(said) && !far.MatchString(said)
		case name == "stroke":
			if !outlined.MatchString(said) {
				return false
			}
			continue
		case name == "mask", name == "clip-path", strings.HasPrefix(name, "marker"), plainly.MatchString(name):
			ok = v.set(name, said)
		default:
			continue
		}
		if v.cutting > 0 {
			v.with += len(said)
		}
		if !ok || v.with > maxCutting {
			return false
		}
		seen[name] = true
		v.out.WriteString(" " + name + `="`)
		// A builder takes all that is written to it
		_ = xml.EscapeText(&v.out, []byte(said))
		v.out.WriteString(`"`)
	}
	v.out.WriteString(">")
	return true
}

func (v *drawing) end(kind string) {
	v.out.WriteString("</" + kind + ">")
	if v.cutting == v.depth {
		v.cutting = 0
	}
	v.depth--
}

// set takes note of what a property is set to. It reports false for what is more than a colour or one cut.
func (v *drawing) set(property, to string) bool {
	if unset.MatchString(to) {
		return true
	}
	if !setting.MatchString(to) || far.MatchString(to) && !strings.Contains(to, "#") {
		return false
	}
	switch property {
	case "mask", "clip-path":
		v.cuts++
		return v.cuts <= maxCuts && v.cutting == 0
	case "fill", "stop-color", "color":
		v.lent = v.lent || strings.EqualFold(to, "currentcolor")
		if hex, ok := hexOf(color.FindString(to)); ok {
			v.colors = append(v.colors, hex)
		}
		return true
	}
	return plainly.MatchString(property)
}

// plain is a list of properties with only those in it that shapes need. It reports false when another does more.
func (v *drawing) plain(style string) (string, bool) {
	var kept []string
	for _, one := range strings.Split(style, ";") {
		property, to, _ := strings.Cut(one, ":")
		property, to = strings.ToLower(strings.TrimSpace(property)), strings.TrimSpace(to)
		if property == "stroke" && outlined.MatchString(to) {
			continue
		}
		if property == "" || ignored.MatchString(property) || unset.MatchString(to) && !plainly.MatchString(property) {
			continue
		}
		if !v.set(property, to) {
			return "", false
		}
		kept = append(kept, property+":"+to)
	}
	return strings.Join(kept, ";"), true
}

// style writes a style sheet of plain rules. One rule can reach every shape, so none cuts.
func (v *drawing) style(sheet string) bool {
	v.styled = true
	before := v.cuts
	v.out.WriteString("<style>")
	for _, rule := range strings.SplitAfter(strings.TrimSpace(sheet), "}") {
		if rule == "" {
			continue
		}
		names, body, _ := strings.Cut(strings.TrimSuffix(rule, "}"), "{")
		kept, ok := v.plain(body)
		v.names += 1 + strings.Count(names, ",")
		if !ok || !selector.MatchString(names) || v.names > maxNames {
			return false
		}
		v.out.WriteString(strings.TrimSpace(names) + "{" + kept + "}")
	}
	v.out.WriteString("</style>")
	return v.cuts == before
}

// standalone is an SVG that stood in a page as a document of its own, which has to name its own language.
func standalone(svg string) string {
	end := strings.IndexByte(svg, '>')
	if end < 0 || !strings.HasPrefix(svg, "<svg") {
		return svg
	}
	add := ""
	if !strings.Contains(svg[:end], "xmlns=") {
		add += ` xmlns="` + svgSpace + `"`
	}
	if !strings.Contains(svg[:end], "xmlns:xlink=") {
		add += ` xmlns:xlink="http://www.w3.org/1999/xlink"`
	}
	return "<svg" + add + svg[len("<svg"):]
}
