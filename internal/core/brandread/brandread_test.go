package brandread

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// open reads from the test's own servers.
func open() *Reader {
	return newReader(func(netip.Addr) bool { return false }, func(string) bool { return true })
}

func serve(t *testing.T, files map[string]string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var asked atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)
	return s, &asked
}

func TestReadsALogoColoursAndAFont(t *testing.T) {
	s, _ := serve(t, map[string]string{
		"/about": `<html><head><meta name="theme-color" content="#0A7F5A">
			<link rel="stylesheet" href="/css/site.css"><link rel="icon" href="/favicon.ico"><link rel="apple-touch-icon" href="touch.png">
			<style>body{color:#222;background:#fff}</style></head>
			<body><img src="/hero.jpg" alt="A van"><a><img class="site-logo" src="/img/mark.png"></a></body></html>`,
		"/css/site.css": `:root{--brand: #0a7f5a; --brand-dark: #064d37; --warm: rgb(230 120 40)}
			@font-face{font-family:"Font Awesome 6"} body{font-family:"Inter Tight", Helvetica, sans-serif} h1{font-family:"Inter Tight",sans-serif} code{font-family:Fira Code, monospace}`,
		"/img/mark.png": "mark", "/touch.png": "touch", "/favicon.ico": "icon",
	})
	got, err := open().Read(t.Context(), " "+s.URL+"/about ")
	require.NoError(t, err)
	assert.Equal(t, &Found{Host: "127.0.0.1", Logos: [][]byte{[]byte("mark"), []byte("touch")}, Colors: []string{"#0a7f5a", "#064d37", "#e67828"}, Font: "Inter Tight", Kind: "sans"}, got)
}

func TestALogoAfterTheFirstIsSomeoneElses(t *testing.T) {
	for name, page := range map[string]string{
		"an SVG first":      `<svg class=logo></svg><img alt="Customer logo" src=/customer.png><link rel=apple-touch-icon href=/own.png>`,
		"a link called one": `<a class="site-logo"><picture><img src=/own.png></picture></a><p><img src=/customer.png>`,
		"signing out":       `<img alt=Logout src=/customer.png><div class=logos><img src=/customer.png></div><img id=logoImage src=own.png>`,
		"its own first":     `<img class=logo src=/own.png><img alt="Customer logo" src=/customer.png>`,
	} {
		s, _ := serve(t, map[string]string{"/": page, "/own.png": "own", "/customer.png": "customer"})
		got, err := open().Read(t.Context(), s.URL)
		require.NoError(t, err, name)
		assert.Equal(t, [][]byte{[]byte("own")}, got.Logos, name)
	}
}

func TestAnSVGIsNeverOneOfTheLogos(t *testing.T) {
	inline := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte("<svg onload=alert(1)>"))
	for name, page := range map[string]string{
		"a file":  `<img alt="Logo" src="/logo.svg?v=2">`,
		"inline":  `<svg class="logo"><script>alert(1)</script></svg>`,
		"as data": `<img id="logo" src="` + inline + `">`,
	} {
		s, asked := serve(t, map[string]string{"/": page, "/logo.svg": "<svg>"})
		got, err := open().Read(t.Context(), s.URL)
		require.NoError(t, err, name)
		assert.True(t, got.SVGLogo, name)
		assert.Empty(t, got.Logos, name)
		assert.Empty(t, got.SVG, "not one that is more than shapes")
		assert.LessOrEqual(t, asked.Load(), int64(2), name)
	}
}

func TestWhatIsNoWebPageIsRefusedUnasked(t *testing.T) {
	for _, address := range []string{"", "ftp://example.com", "file:///etc/passwd", "gopher://example.com", "https://", "https://user:word@example.com", "https://example.com:8443", "http://example.com:22", "https://example.com/" + strings.Repeat("a", maxURL), "https://exa mple.com", "javascript:alert(1)"} {
		_, err := New().Read(t.Context(), address)
		require.ErrorIs(t, err, ErrAddress, address)
	}
}

func TestNothingInsideIsAsked(t *testing.T) {
	s, asked := serve(t, map[string]string{"/": "inside"})
	_, port, _ := strings.Cut(strings.TrimPrefix(s.URL, "http://"), ":")
	// Every port, so that only the address stands against it
	r := New()
	r.port = func(string) bool { return true }
	for _, host := range []string{"127.0.0.1", "localhost", "127.1", "2130706433", "0x7f000001", "[::1]", "[::ffff:127.0.0.1]", "0.0.0.0", "[64:ff9b::7f00:1]", "169.254.169.254", "[fd00:ec2::254]", "10.0.0.1", "192.168.1.1", "100.64.0.1", "[fe80::1]"} {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		_, err := r.Read(ctx, "http://"+host+":"+port)
		cancel()
		require.Error(t, err, host)
	}
	assert.Zero(t, asked.Load())
}

func TestARedirectIsHeldToTheSameRules(t *testing.T) {
	inside, asked := serve(t, map[string]string{"/": "inside"})
	at, err := url.Parse(inside.URL)
	require.NoError(t, err)
	hops := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops++
		switch r.URL.Path {
		case "/port":
			http.Redirect(w, r, inside.URL, http.StatusFound)
		case "/scheme":
			http.Redirect(w, r, "file:///etc/passwd", http.StatusFound)
		default:
			http.Redirect(w, r, "/again", http.StatusFound)
		}
	}))
	t.Cleanup(s.Close)
	r := open()
	r.port = func(p string) bool { return p != at.Port() }
	for _, path := range []string{"/port", "/scheme"} {
		_, err := r.Read(t.Context(), s.URL+path)
		require.ErrorIs(t, err, ErrUnread, path)
	}
	assert.Zero(t, asked.Load())
	hops = 0
	_, err = r.Read(t.Context(), s.URL)
	require.ErrorIs(t, err, ErrUnread)
	assert.Equal(t, 1+maxRedirects, hops)
}

func TestAPageCannotAskForMuch(t *testing.T) {
	var page strings.Builder
	for i := range 200 {
		fmt.Fprintf(&page, `<link rel=stylesheet href="/s%d"><img alt=logo src="/l%d"><link rel="apple-touch-icon" href="/t%d">`, i, i, i)
	}
	var asked atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.URL.Path == "/" {
			_, _ = w.Write([]byte(page.String()))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(s.Close)
	_, err := open().Read(t.Context(), s.URL)
	require.NoError(t, err)
	assert.LessOrEqual(t, asked.Load(), int64(1+maxSheets+maxLogos))
}

func TestASlowStyleSheetCostsNoLogo(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`<base href="/new/"><style>:root{--primary: 160 85% 27%}</style><link rel=stylesheet href=/hangs><img class=logo src=own.png>`))
		case "/new/own.png":
			_, _ = w.Write([]byte("own"))
		default:
			<-r.Context().Done()
		}
	}))
	t.Cleanup(s.Close)
	got, err := open().Read(t.Context(), s.URL)
	require.NoError(t, err)
	assert.Equal(t, [][]byte{[]byte("own")}, got.Logos)
	assert.Equal(t, []string{"#0a7f58"}, got.Colors)
}

func TestOnlyTheFirstBaseCounts(t *testing.T) {
	at, err := url.Parse("https://example.com/about/")
	require.NoError(t, err)
	for page, want := range map[string]string{
		`<base target=_blank><base href="/new/"><base href="/other/"><img class=logo src=own.png>`:             "https://example.com/new/own.png",
		`<base href="/` + strings.Repeat("a", maxURL) + `/"><base href="/other/"><img class=logo src=own.png>`: "https://example.com/about/own.png",
	} {
		p := readPage(t.Context(), []byte(page), at)
		require.Len(t, p.logos, 1)
		assert.Equal(t, want, p.logos[0].at.String())
	}
}

func TestReadingStopsWithItsRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	assert.Empty(t, readPage(ctx, []byte(`<img class=logo src=own.png>`), &url.URL{Scheme: "https", Host: "example.com"}))
	assert.Empty(t, colors(ctx, "", []string{"a{color:#0a7f5a}"}))
}

func TestAnEndlessPageIsCut(t *testing.T) {
	var sent atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chunk := []byte(strings.Repeat("<b a=#123456;font-family:x,", 1000))
		for {
			n, err := w.Write(chunk)
			sent.Add(int64(n))
			if err != nil {
				return
			}
		}
	}))
	t.Cleanup(s.Close)
	begun := time.Now()
	_, err := open().Read(t.Context(), s.URL)
	require.NoError(t, err)
	assert.Less(t, time.Since(begun), MaxTime)
	assert.Less(t, sent.Load(), int64(64<<20))
}

func TestStyleSheetsMadeToTakeLong(t *testing.T) {
	for _, unit := range []string{"--brand:", "a:#", "rgb(", "color:rgb(1,", "font-family:a,", "--", "hsl(1 2% 3%/", "x:y;"} {
		css := strings.Repeat(unit, maxBytes/len(unit))
		begun := time.Now()
		colors(t.Context(), css, []string{css})
		font(t.Context(), []string{css})
		assert.Less(t, time.Since(begun), 4*time.Second, unit)
	}
}

func TestHexOf(t *testing.T) {
	for in, want := range map[string]string{
		"#FA0": "#ffaa00", "#fa0f": "#ffaa00", "#0a7f5a": "#0a7f5a", "#0a7f5aff": "#0a7f5a",
		"rgb(10, 127, 90)": "#0a7f5a", "rgb(10 127 90 / 90%)": "#0a7f5a", "hsl(0, 100%, 50%)": "#ff0000", "hsl(120 100% 25%)": "#008000", "hsl(-120, 100%, 50%)": "#0000ff",
		"oklch(0.628 0.2577 29.23)": "#ff0000", "oklch(62.8% .2577 29.23)": "#ff0000",
		"rgb(999, 0, 0)": "#ff0000",
		"#777":           "", "#fff": "", "#0a7f5a20": "", "rgba(10,127,90,.2)": "", "rgb(var(--x))": "", "rgb(1)": "",
	} {
		got, ok := hexOf(in)
		assert.Equal(t, want, got, in)
		assert.Equal(t, want != "", ok, in)
	}
}

func TestFontNamesArePlain(t *testing.T) {
	for in, want := range map[string]string{
		`body{font-family:Georgia, serif}`:                   "Georgia serif",
		`body{font-family:"<script>", sans-serif}`:           " ",
		`body{font-family:inherit}`:                          " ",
		`body{font-family:"Fira Code", monospace!important}`: " ",
		`body{font-family:Söhne}`:                            "Söhne sans",
	} {
		name, kind := font(t.Context(), []string{in})
		assert.Equal(t, want, name+" "+kind, in)
	}
}
