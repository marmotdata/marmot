package brandread

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const mark = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 40 20"><defs><linearGradient id="a"><stop stop-color="#1746a2"/></linearGradient></defs><path id="b" fill="url(#a)" d="M0 0h40v20z"/><use href="#b"/></svg>`

// anew is mark as it is handed on.
const anew = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 40 20"><defs><linearGradient id="a"><stop stop-color="#1746a2"></stop></linearGradient></defs><path id="b" fill="url(#a)" d="M0 0h40v20z"></path><use href="#b"></use></svg>`

func TestAnSVGOfShapesIsHandedOn(t *testing.T) {
	inline := `<svg viewBox="0 0 40 20"><g><svg><path d="M0 0h9v9z" fill="#1746a2"/></svg></g></svg>`
	for name, c := range map[string]struct{ page, want string }{
		"a file":            {`<a href="/"><img src="/logo.svg"></a>`, anew},
		"in the page":       {`<a href="/">` + inline + `</a><img alt="Customer logo" src="/customer.png">`, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 40 20"><g><svg><path d="M0 0h9v9z" fill="#1746a2"></path></svg></g></svg>`},
		"as data":           {`<img class="logo" src="data:image/svg+xml;base64,` + base64.StdEncoding.EncodeToString([]byte(mark)) + `">`, anew},
		"as escaped data":   {`<img class="logo" src="data:image/svg+xml,` + url.PathEscape(mark) + `">`, anew},
		"a customer's":      {`<a href="/"><img src="/own.png"></a><img alt="Customer logo" src="/logo.svg">`, ""},
		"never closed":      {`<a href="/"><svg viewBox="0 0 1 1"><path d="M0 0">`, ""},
		"an icon for a tab": {`<link rel="icon" href="/logo.svg">`, ""},
	} {
		s, _ := serve(t, map[string]string{"/": markup(c.page), "/logo.svg": mark, "/own.png": "own", "/customer.png": "customer"})
		got, err := open().Read(t.Context(), s.URL)
		require.NoError(t, err, name)
		assert.Equal(t, c.want, got.SVG, name)
		if c.want != "" {
			assert.Equal(t, "#1746a2", got.SVGColor, name)
			assert.Empty(t, got.Logos, name)
		}
	}
}

func markup(body string) string { return "<html><body>" + body + "</body></html>" }

func TestAnSVGThatIsMoreThanShapesIsNot(t *testing.T) {
	in := func(body string) string {
		return `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink">` + body + `<path d="M0 0"/></svg>`
	}
	var laughs strings.Builder
	laughs.WriteString(`<!DOCTYPE svg [<!ENTITY a "ha">`)
	for i := range 9 {
		fmt.Fprintf(&laughs, `<!ENTITY %c "%s">`, 'b'+i, strings.Repeat(fmt.Sprintf("&%c;", 'a'+i), 10))
	}
	laughs.WriteString(`]>` + in("<text>&j;</text>"))
	for name, svg := range map[string]string{
		"a script":                    in(`<script>alert(1)</script>`),
		"a script by another name":    `<s:svg xmlns:s="http://www.w3.org/2000/svg"><s:script>alert(1)</s:script></s:svg>`,
		"a script from elsewhere":     in(`<script href="https://example.com/a.js"/>`),
		"a handler":                   `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`,
		"a handler on a shape":        in(`<path onClick="alert(1)"/>`),
		"a link":                      in(`<a xlink:href="javascript:alert(1)"><path/></a>`),
		"HTML":                        in(`<foreignObject><body xmlns="http://www.w3.org/1999/xhtml"><iframe src="https://example.com"/></body></foreignObject>`),
		"HTML on its own":             in(`<iframe xmlns="http://www.w3.org/1999/xhtml" src="https://example.com"/>`),
		"an image from elsewhere":     in(`<image href="https://example.com/a.png"/>`),
		"an image inside":             in(`<image xlink:href="data:image/png;base64,AAAA"/>`),
		"a shape from elsewhere":      in(`<use href="https://example.com/a.svg#b"/>`),
		"a shape as data":             in(`<use xlink:href="data:image/svg+xml;base64,AAAA#b"/>`),
		"a fill from elsewhere":       in(`<path fill="url(https://example.com/a.svg#b)"/>`),
		"a fill in capitals":          in(`<path fill="URL( 'https://example.com/a.svg#b')"/>`),
		"a style from elsewhere":      in(`<style>@import "https://example.com/a.css";</style>`),
		"a font from elsewhere":       in(`<style>@font-face{font-family:x;src:url(https://example.com/a.woff)}</style>`),
		"an address in a style":       in(`<style>path{fill:url(//example.com/a)}</style>`),
		"an address in disguise":      in(`<style>path{fill:u\72l(//example.com/a)}</style>`),
		"an address in a style of it": in(`<path style="mask:u\72l(//example.com/a)"/>`),
		"a style sheet beside it":     `<?xml-stylesheet href="https://example.com/a.css"?>` + in(""),
		"entities in entities":        laughs.String(),
		"an entity of a file":         `<!DOCTYPE svg [<!ENTITY a SYSTEM "file:///etc/passwd">]>` + in("<text>&a;</text>"),
		"copies of copies":            in(strings.Repeat(`<g id="a"><use href="#b"/><use href="#b"/></g>`, 5)),
		"a movement in a style":       in(`<style>g{animation:a 1s}</style>`),
		"a style in a style":          in(`<style>g{path{filter:blur(9px)}}</style>`),
		"masks in masks":              in(`<mask id="a"><g mask="url(#b)"/></mask><mask id="b"><path d="M0 0"/></mask>`),
		"a mask on a mask":            in(`<mask id="a" mask="url(#a)"/>`),
		"masks by a style sheet":      in(`<style>path{mask:url(#a)}</style><mask id="a"><path d="M0 0"/></mask>`),
		"masks by a style":            in(`<mask id="a"><path style="clip-path:url(#b)" d="M0 0"/></mask>`),
		"copies in a mask":            in(`<g id="b"/><clipPath id="a"><use href="#b"/></clipPath>`),
		"copies of a cut shape":       in(`<clipPath id="c"/><g id="b" clip-path="url(#c)"/><use href="#b"/>`),
		"many masks":                  in(strings.Repeat(`<g clip-path="url(#a)"/>`, maxCuts+1)),
		"an outline":                  in(`<path stroke="#000" d="M0 0h9"/>`),
		"an outline of its parts":     in(`<g stroke="currentColor"><path d="M0 0h9"/></g>`),
		"an outline in a style":       in(`<path style="STROKE : #000" d="M0 0h9"/>`),
		"an outline in a style sheet": in(`<style>path{stroke:#000}</style>`),
		"curves that go far":          in(`<path stroke="#000" d="M0 0` + strings.Repeat("c99999-99999 99999 99999 99999 0", 700) + `"/>`),
		"a line made large":           in(`<g transform="scale(99999)"><path stroke="#000" vector-effect="non-scaling-stroke" d="M0 0h9"/></g>`),
		"copies of many shapes":       in(`<g id="b">` + strings.Repeat(`<g/>`, 500) + `</g>` + strings.Repeat(`<use href="#b"/>`, 4)),
		"many colours":                in(`<linearGradient>` + strings.Repeat(`<stop/>`, maxStops+1) + `</linearGradient>`),
		"many names":                  in(`<style>` + strings.Repeat(`.a,.b{fill:#000}`, maxNames/2+1) + `</style>`),
		"an address for a measure":    in(`<rect width="https://example.com/a" height="9"/>`),
		"a comment for a measure":     in(`<path d="M0 0/*"/>`),
		"endless dashes":              in(`<path stroke="#000" stroke-dasharray=".001" d="M0 0h9999999"/>`),
		"a shape that isn't in it":    in(`<use href="#logo"/>`),
		"an address over a comment":   in(`<style>path{fill:u<!-- -->rl(//example.com/a)}</style>`),
		"an address over two parts":   in(`<style>path{fill:ur<![CDATA[l(//example.com/a)}]]></style>`),
		"a style around a shape":      in(`<style><g/>path{fill:url(//example.com/a)}</style>`),
		"an attribute in disguise":    in(`<path mask="\75rl(//example.com/a)"/>`),
		"a movement":                  in(`<animate attributeName="href" to="javascript:alert(1)"/>`),
		"text":                        in(`<text>Marmot</text>`),
		"a picture for a mask":        in(`<g mask="image-set('https://example.com/a' 1x)"/>`),
		"a line that goes far":        in(`<path stroke="#000" d="M0 0L1000000 9"/>`),
		"a line that goes further":    in(`<path stroke="#000" d="M0 0L1e9 9"/>`),
		"much to cut with":            in(`<clipPath id="a"><path d="` + strings.Repeat("L9 9", maxCutting/4+1) + `"/></clipPath>`),
		"a rule by what is around it": in(`<style>g:has(g g .z){fill:#000}</style>`),
		"a rule by what is before it": in(`<style>path+path~path{fill:#000}</style>`),
		"another base":                in(`<g xml:base="https://example.com/"><use href="#b"/></g>`),
		"too many shapes":             in(strings.Repeat(`<g/>`, maxShapes)),
		"too long":                    in(`<path d="` + strings.Repeat("M0 0", maxVector/4) + `"/>`),
		"as wide characters":          "\xff\xfe<\x00s\x00v\x00g\x00",
		"another way of writing":      `<?xml version="1.0" encoding="shift_jis"?>` + in(""),
		"two in one":                  in("") + in(""),
		"cut off":                     in("")[:80],
		"no SVG":                      `<html><body/></html>`,
		"without its language":        `<svg><path d="M0 0"/></svg>`,
		"nothing":                     "",
	} {
		began := time.Now()
		got, _, _ := vector(svg)
		assert.Empty(t, got, name)
		assert.Less(t, time.Since(began), time.Second, name)
	}
	plain := `<?xml version="1.0" encoding="iso-8859-1"?><!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd">` + in(`<style>.a{fill:#1746a2}</style>`)
	got, color, _ := vector(plain)
	assert.Equal(t, `<svg xmlns="http://www.w3.org/2000/svg"><style>.a{fill:#1746a2}</style><path d="M0 0"></path></svg>`, got, "as drawing programs write one")
	assert.Equal(t, "#1746a2", color)
}

func TestAnSVGAsAProgramSavesIt(t *testing.T) {
	inkscape := `<?xml version="1.0" encoding="UTF-8" standalone="no"?><!-- Created with Inkscape (http://www.inkscape.org/) --><svg viewBox="0 0 9 9" xmlns:inkscape="http://www.inkscape.org/namespaces/inkscape" xmlns:sodipodi="http://sodipodi.sourceforge.net/DTD/sodipodi-0.dtd" xmlns="http://www.w3.org/2000/svg" xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:cc="http://creativecommons.org/ns#"><sodipodi:namedview id="n" pagecolor="#ffffff"><inkscape:grid type="xygrid"/></sodipodi:namedview><metadata><rdf:RDF><cc:Work rdf:about=""/></rdf:RDF></metadata><g inkscape:label="Layer 1"><path style="display:inline;fill:#8c1d40;fill-opacity:1;stroke:none;stroke-dasharray:none;-inkscape-font-specification:Sans" d="M0 0h9v9z"/></g></svg>`
	figma := `<svg width="9" height="9" fill="none" xmlns="http://www.w3.org/2000/svg"><g clip-path="url(#c)"><mask id="m" style="mask-type:luminance" maskUnits="userSpaceOnUse"><path d="M9 0H0V9z" fill="white"/></mask><g mask="url(#m)"><path d="M0 0h9v9z" fill="#8C1D40"/></g></g><defs><clipPath id="c"><rect width="9" height="9" fill="white"/></clipPath></defs></svg>`
	got, color, lent := vector(inkscape)
	assert.Equal(t, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 9 9"><g><path style="display:inline;fill:#8c1d40;fill-opacity:1" d="M0 0h9v9z"></path></g></svg>`, got)
	assert.Equal(t, "#8c1d40", color)
	assert.False(t, lent)
	got, _, lent = vector(figma)
	assert.Equal(t, `<svg xmlns="http://www.w3.org/2000/svg" width="9" height="9" fill="none"><g clip-path="url(#c)"><mask id="m" style="mask-type:luminance" maskUnits="userSpaceOnUse"><path d="M9 0H0V9z" fill="white"></path></mask><g mask="url(#m)"><path d="M0 0h9v9z" fill="#8C1D40"></path></g></g><defs><clipPath id="c"><rect width="9" height="9" fill="white"></rect></clipPath></defs></svg>`, got)
	assert.False(t, lent)
}

func TestWhatIsHandedOnOfAnSVGIsOnlyItsShapes(t *testing.T) {
	const path = `<path d="M0 0h9v9z" fill="#1746a2"`
	for name, with := range map[string]string{
		"a comment that markup ends sooner":     `<!--><img src=x onerror=alert(1)>-->` + path + `/>`,
		"a note that is an image elsewhere":     `<img xmlns="http://creativecommons.org/ns#" src="https://example.com/a"/>` + path + `/>`,
		"a title and what it says":              `<title>&lt;script&gt;</title><desc><b xmlns="http://www.w3.org/1999/xhtml"/></desc>` + path + `/>`,
		"text between the shapes":               `&lt;img src=x&gt;<![CDATA[<img src=x>]]>` + path + `/>`,
		"a shadow":                              `<filter id="a"><feGaussianBlur stdDeviation="99"/></filter>` + path + ` filter="url(#a)"/>`,
		"a pointer from elsewhere":              path + ` cursor="image-set('https://example.com/a' 1x), auto"/>`,
		"attributes that only a page could use": path + ` data-src="https://example.com/a" tabindex="0" aria-label="&quot;&gt;&lt;img src=x&gt;"/>`,
	} {
		got, _, _ := vector(`<?xml version="1.0" x="><img src=x>"?><svg xmlns="http://www.w3.org/2000/svg">` + with + `</svg>`)
		assert.Equal(t, `<svg xmlns="http://www.w3.org/2000/svg">`+path+`></path></svg>`, got, name)
	}
	got, _, _ := vector(`<svg xmlns="http://www.w3.org/2000/svg"><g id="&quot;&gt;&lt;img src=x&gt;"/></svg>`)
	assert.NotContains(t, got, "<img")
	assert.NotContains(t, got, `"">`)
}

func TestAnSVGThatThePageColoursGivesWayToTheIcon(t *testing.T) {
	for name, c := range map[string]struct {
		svg string
		own bool
	}{
		"its own colour":       {`<svg><path fill="#1746a2" d="M0 0h9v9z"/></svg>`, true},
		"the colour of text":   {`<svg fill="currentColor"><path d="M0 0h9v9z"/></svg>`, false},
		"by the site's styles": {`<svg><path class="eye" d="M0 0h9v9z"/><path fill="#fff" d="M0 0h9v9z"/></svg>`, false},
		"none":                 {`<svg class="logo"><path d="M0 0h9v9z"/></svg>`, false},
	} {
		s, _ := serve(t, map[string]string{"/": `<link rel="icon" href="/icon.png"><a href="/">` + c.svg + `</a>`, "/bare": `<a href="/">` + c.svg + `</a>`, "/icon.png": "icon"})
		got, err := open().Read(t.Context(), s.URL)
		require.NoError(t, err, name)
		assert.Equal(t, c.own, got.SVG != "", name)
		assert.Len(t, got.Logos, 1, name)
		got, err = open().Read(t.Context(), s.URL+"/bare")
		require.NoError(t, err, name)
		assert.NotEmpty(t, got.SVG, "%s, where there is no icon", name)
	}
}

func TestAnEndlessSVGIsCut(t *testing.T) {
	s, _ := serve(t, map[string]string{"/": `<a href="/"><svg>` + strings.Repeat("<g>", 500_000)})
	got, err := open().Read(t.Context(), s.URL)
	require.NoError(t, err)
	assert.Empty(t, got.SVG)
	assert.True(t, got.SVGLogo)
}
