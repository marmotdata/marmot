// Package brandread reads how a company's web page looks: its logo, its colours and the name of its font. It runs no script and follows nothing but the page's own style sheets and logos, and what it finds is only ever a suggestion to the person who asked.
package brandread

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/html"

	"github.com/marmotdata/marmot/internal/core/netpolicy"
)

const (
	maxRedirects = 3
	// MaxTime is the longest that reading a page takes, with what is made of it.
	MaxTime = 10 * time.Second
	// maxFetch is the longest that is waited for a page and its files, which leaves time to look at what came.
	maxFetch = 8 * time.Second
	// maxBytes is the most that is read in all, once unpacked.
	maxBytes  = 2 << 20
	maxSheets = 3
	maxLogos  = 2
	maxColors = 5
	maxURL    = 2048
	// maxInline is the most that is kept of the styles a page writes on its elements.
	maxInline = 64 << 10
	// maxWait is the longest one style sheet or logo is waited for, so that a slow one costs no other
	maxWait = 3 * time.Second
)

var (
	// ErrAddress refuses what is not the address of a public web page.
	ErrAddress = errors.New("not the address of a web page")
	// ErrUnread is all that is said of a page that could not be read. Whether it was refused, timed out or is not there would tell what is on the network Marmot runs in.
	ErrUnread = errors.New("the page could not be read")

	errRefused = errors.New("the address is not public")
)

// Found is what a page looks like.
type Found struct {
	// Host is where it was read.
	Host string
	// Logos are image files as they were found, the likeliest first. None was decoded.
	Logos [][]byte
	// SVGLogo is whether the page has a logo that is an SVG, which can hold more than a picture and is never one of Logos.
	SVGLogo bool
	// SVG is that logo when it is nothing but shapes, to be drawn in an image element and used for nothing else, and SVGColor its one colour.
	SVG, SVGColor string
	// Colors are six hex digits after a #, the likeliest main colour first.
	Colors []string
	// Font is the name of the page's font and Kind which of sans and serif comes nearest. Both are empty when it names none.
	Font, Kind string
}

// Prefer puts the colour of a page's own logo first, or whichever of the page's comes near to it. One that the page has nowhere stands behind those it has.
func (f *Found) Prefer(logo string) {
	if logo == "" {
		return
	}
	at := slices.IndexFunc(f.Colors, func(c string) bool { return near(c, logo) })
	if at >= 0 {
		logo = f.Colors[at]
		f.Colors = append([]string{logo}, slices.Delete(slices.Clone(f.Colors), at, at+1)...)
	} else if len(f.Colors) < maxColors {
		f.Colors = append(f.Colors, logo)
	}
}

// Reader reads web pages.
type Reader struct {
	client *http.Client
	// port reports whether a port may be connected to.
	port func(string) bool
}

// New returns a Reader that connects to public addresses only, on the ports of the web.
func New() *Reader {
	return newReader(func(ip netip.Addr) bool { return netpolicy.Internal(ip) || netpolicy.LinkLocalOrMetadata(ip) }, func(port string) bool { return port == "" || port == "80" || port == "443" })
}

func newReader(refused func(netip.Addr) bool, port func(string) bool) *Reader {
	transport := netpolicy.Transport(refused, errRefused)
	// Through a proxy only the proxy's own address would be checked
	transport.Proxy = nil
	transport.DisableKeepAlives = true
	transport.MaxResponseHeaderBytes = 64 << 10
	r := &Reader{port: port}
	r.client = &http.Client{Transport: transport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects || !r.allowed(req.URL) {
			return errRefused
		}
		// Not even where it was sent from
		req.Header.Del("Referer")
		return nil
	}}
	return r
}

func (r *Reader) allowed(u *url.URL) bool {
	return (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil && r.port(u.Port()) && len(u.String()) <= maxURL
}

// Read reads the page at an address, which may be written without its https.
func (r *Reader) Read(ctx context.Context, address string) (*Found, error) {
	address = strings.TrimSpace(address)
	if !strings.Contains(address, "://") {
		address = "https://" + address
	}
	u, err := url.Parse(address)
	if err != nil || !r.allowed(u) {
		return nil, ErrAddress
	}
	ctx, cancel := context.WithTimeout(ctx, MaxTime)
	defer cancel()
	fetch, done := context.WithTimeout(ctx, maxFetch)
	defer done()
	left := int64(maxBytes)
	page, at, err := r.get(fetch, u, &left, "text/html,application/xhtml+xml")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnread, err)
	}
	p := readPage(ctx, page, at)
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnread, err)
	}
	find := func(u *url.URL, accept string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(fetch, maxWait)
		defer cancel()
		file, _, err := r.get(ctx, u, &left, accept)
		return file, err
	}
	found := &Found{Host: at.Hostname(), SVGLogo: p.svg}
	// Before the style sheets, which can be long enough to leave nothing for them
	for _, logo := range p.logos[:min(len(p.logos), maxLogos)] {
		if logo.data != nil {
			found.Logos = append(found.Logos, logo.data)
		} else if file, err := find(logo.at, "image/png,image/webp,image/jpeg,image/gif"); err == nil {
			found.Logos = append(found.Logos, file)
		}
	}
	if p.vector.at != nil {
		if file, err := find(p.vector.at, "image/svg+xml"); err == nil {
			p.vector.data = file
		}
	}
	var lent bool
	found.SVG, found.SVGColor, lent = vector(string(p.vector.data))
	// One drawn in the page that has its colours from there would come out black, so the site's icon shows it better
	if lent && p.vector.inline && len(found.Logos) > 0 {
		found.SVG, found.SVGColor = "", ""
	}
	css := p.css
	for _, sheet := range p.sheets[:min(len(p.sheets), maxSheets)] {
		// One that cannot be read leaves what the others say
		if text, err := find(sheet, "text/css"); err == nil {
			css = append(css, string(text))
		}
	}
	found.Colors = colors(ctx, p.theme, css)
	found.Font, found.Kind = font(ctx, css)
	return found, nil
}

// get reads what is at u and where it was in the end, taking its size off left.
func (r *Reader) get(ctx context.Context, u *url.URL, left *int64, accept string) ([]byte, *url.URL, error) {
	if !r.allowed(u) || *left <= 0 {
		return nil, nil, errRefused
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", "Marmot")
	req.Header.Set("Accept", accept)
	res, err := r.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("answered with %d", res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, *left))
	*left -= int64(len(body))
	if err != nil {
		return nil, nil, err
	}
	return body, res.Request.URL, nil
}

// isLogo is a name that holds the word logo, and neither logout nor the logos of others.
var isLogo = regexp.MustCompile(`(?i:logo)(?:[^a-z]|(?i:type|mark|im)|$)`)

// isCommon is the file of a style sheet that comes with a library.
var isCommon = regexp.MustCompile(`(?i)bootstrap|vendor|normalize|reset|slick|swiper|carousel|awesome|icon|jquery|plugin|animate|lightbox|cookie|consent`)

// ofOthers is an image that has the word logo to it and shows someone else's, such as a customer's or a certificate.
var ofOthers = regexp.MustCompile(`(?i)partner|client|customer|sponsor|certifi|zertifi|award|member|badge|payment|\biso\b|iso[-_ ]?\d{4}`)

// front is the path of a front page: the root, that of one language or the file a server has for it.
var front = regexp.MustCompile(`(?i)^/?(?:([a-z]{2})(?:[-_][a-z]{2,4})?)?/?(?:(?:index|default|home)(?:\.[a-z]{2,5})?)?/?$`)

// countries are those that sites often put in an address where the language, which is written differently, is meant.
var countries = map[string]string{"nb": "no", "nn": "no", "da": "dk", "sv": "se", "cs": "cz", "et": "ee", "el": "gr", "uk": "ua", "ja": "jp", "ko": "kr", "zh": "cn"}

type logo struct {
	at   *url.URL
	data []byte
}

// page is what a page's markup says of its looks.
type page struct {
	theme  string
	css    []string
	sheets []*url.URL
	// common are style sheets that others wrote for many sites, which say less of this one
	common []*url.URL
	logos  []logo
	// svg is whether its logo is an SVG, and vector where that is or what it says
	svg    bool
	vector struct {
		logo
		inline bool
	}
}

// readPage goes through a page's markup once, for as long as ctx lasts. at is where it was read, which its own addresses start from.
func readPage(ctx context.Context, markup []byte, at *url.URL) page {
	var p page
	// The likeliest first: the first image called a logo, the icon for a phone's screen, that for a tab. Any later logo may be a customer's.
	var named, touch, icons []logo
	add := func(to *[]logo, address string) {
		if len(*to) >= maxLogos {
			return
		}
		if kind, encoded, ok := strings.Cut(address, ","); ok && strings.HasPrefix(address, "data:") {
			data, err := base64.StdEncoding.DecodeString(encoded)
			if err == nil && strings.HasSuffix(kind, ";base64") && !strings.Contains(kind, "svg") {
				*to = append(*to, logo{data: data})
			} else if to == &named && strings.Contains(kind, "svg") && !p.svg {
				p.svg = true
				if !strings.HasSuffix(kind, ";base64") {
					text, _ := url.PathUnescape(encoded)
					data = []byte(text)
				}
				p.vector.data = data
			}
			return
		}
		u, err := at.Parse(address)
		if err != nil || address == "" {
			return
		}
		if strings.HasSuffix(strings.ToLower(u.Path), ".svg") {
			if to == &named && !p.svg {
				p.svg, p.vector.at = true, u
			}
			return
		}
		*to = append(*to, logo{at: u})
	}
	var inline strings.Builder
	paint := func(property, value string) {
		if value != "" && inline.Len()+len(value) < maxInline {
			inline.WriteString("{" + property + value + "}")
		}
	}
	// home is whether the link around what is read leads to the front page, as the one around a logo does
	home, lang := false, ""
	// within is how many more tags may stand in what is called a logo, such as the link around its image
	inStyle, based, budget, within := false, false, 4096, 0
	// drawn is the SVG that is being read, and open how deep in it this is
	var drawn strings.Builder
	open := 0
	for z := html.NewTokenizer(strings.NewReader(string(markup))); ctx.Err() == nil; {
		kind := z.Next()
		if open > 0 && kind != html.ErrorToken {
			if drawn.Len() <= maxVector {
				drawn.Write(z.Raw())
			}
			if tag, _ := z.TagName(); string(tag) == "svg" {
				switch kind {
				case html.StartTagToken:
					open++
				case html.EndTagToken:
					open--
				}
			}
			if open == 0 {
				p.vector.data = []byte(standalone(drawn.String()))
			}
			continue
		}
		switch kind {
		case html.ErrorToken:
			p.logos = append(append(named, touch...), icons...)
			p.sheets = append(p.sheets, p.common...)
			p.css = append(p.css, inline.String())
			return p
		case html.EndTagToken:
			inStyle = false
			if tag, _ := z.TagName(); string(tag) == "a" {
				home = false
			}
		case html.TextToken:
			if inStyle {
				p.css = append(p.css, string(z.Text()))
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			raw := string(z.Raw()[:min(len(z.Raw()), maxVector)])
			t := z.Token()
			inStyle = t.Data == "style"
			attr := map[string]string{}
			for _, a := range t.Attr[:min(len(t.Attr), 40)] {
				attr[a.Key] = strings.TrimSpace(a.Val)
			}
			paint("", attr["style"])
			paint("background:", attr["bgcolor"])
			if t.Data == "font" || t.Data == "body" {
				paint("color:", attr["color"])
				paint("color:", attr["link"])
			}
			if t.Data == "html" {
				lang = attr["lang"]
			}
			if t.Data == "a" {
				home = isHome(attr["href"], at, lang)
			}
			rel := strings.Fields(strings.ToLower(attr["rel"]))
			has := func(want string) bool {
				for _, r := range rel {
					if r == want {
						return true
					}
				}
				return false
			}
			called := isLogo.MatchString(attr["class"] + " " + attr["id"] + " " + attr["alt"] + " " + attr["aria-label"] + " " + name(attr["src"]))
			within--
			if called {
				within = 3
			}
			switch {
			case t.Data == "base":
				// Only the first counts, as in a browser. Every address starts from it, so a long one would be gone through again for each
				href, ok := attr["href"]
				if !ok || based {
					continue
				}
				based = true
				if u, err := at.Parse(href); err == nil && len(href) <= maxURL {
					at = u
				}
			case t.Data == "meta" && strings.EqualFold(attr["name"], "theme-color") && p.theme == "":
				p.theme = attr["content"]
			case t.Data == "link" && has("stylesheet"):
				to := &p.sheets
				if isCommon.MatchString(name(attr["href"])) {
					to = &p.common
				}
				if len(*to) >= maxSheets {
					continue
				}
				if u, err := at.Parse(attr["href"]); err == nil {
					*to = append(*to, u)
				}
			case t.Data == "link" && has("apple-touch-icon"):
				add(&touch, attr["href"])
			case t.Data == "link" && has("icon"):
				add(&icons, attr["href"])
			case (t.Data == "img" || t.Data == "svg") && budget > 0 && !p.svg && len(named) == 0:
				budget--
				if within < 0 && !home || !home && ofOthers.MatchString(attr["class"]+" "+attr["alt"]+" "+attr["src"][:min(len(attr["src"]), 300)]) {
					continue
				}
				if t.Data == "svg" {
					p.svg = true
					if kind == html.StartTagToken {
						p.vector.inline = true
						open = 1
						drawn.WriteString(raw)
					}
				} else {
					add(&named, attr["src"])
				}
			}
		}
	}
	return p
}

// isHome reports whether a link leads to the front page of the site it stands on, in the language of the page and not another.
func isHome(href string, at *url.URL, lang string) bool {
	if href == "" || len(href) > maxURL || strings.HasPrefix(href, "#") {
		return false
	}
	u, err := at.Parse(href)
	if err != nil || strings.TrimPrefix(u.Hostname(), "www.") != strings.TrimPrefix(at.Hostname(), "www.") {
		return false
	}
	if strings.Trim(u.Path, "/") == strings.Trim(at.Path, "/") {
		return true
	}
	in := front.FindStringSubmatch(u.Path)
	if in == nil || in[1] == "" || len(lang) < 2 {
		return in != nil && in[1] == ""
	}
	lang, path := strings.ToLower(lang[:2]), strings.ToLower(in[1])
	return path == lang || path == countries[lang]
}

// name is the end of an address, without what a data address holds.
func name(address string) string {
	if strings.HasPrefix(address, "data:") {
		return ""
	}
	return address[strings.LastIndexByte(address, '/')+1:]
}
