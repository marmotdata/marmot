package brandread

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTheColourOfTheLogoComesFirst(t *testing.T) {
	of := func(logo string, colors ...string) []string {
		f := &Found{Colors: colors}
		f.Prefer(logo)
		return f.Colors
	}
	assert.Equal(t, []string{"#1746a2", "#68b631"}, of("#1b4aa5", "#68b631", "#1746a2"), "the page's own shade of it")
	assert.Equal(t, []string{"#68b631", "#a6192e"}, of("#a6192e", "#68b631"))
	assert.Equal(t, []string{"#a6192e"}, of("#a6192e"))
	assert.Equal(t, []string{"#68b631"}, of("", "#68b631"))
}

func TestTheLinkToTheFrontPage(t *testing.T) {
	for _, c := range []struct {
		at, lang, href string
		home           bool
	}{
		{"/", "en", "/", true},
		{"/", "en", "https://www.example.com", true},
		{"/", "tr", "Default.aspx", true},
		{"/", "ar", "/ar", true},
		{"/", "pt-BR", "/pt-br/", true},
		{"/", "nb-NO", "/no/", true},
		{"/", "ar", "/en", false},
		{"/", "", "/de/", false},
		{"/company/start", "", "/company/start/", true},
		{"/", "en", "/shop", false},
		{"/", "en", "#top", false},
		{"/", "en", "https://example.org/", false},
	} {
		at, err := url.Parse("https://example.com" + c.at)
		assert.NoError(t, err)
		assert.Equal(t, c.home, isHome(c.href, at, c.lang), "%s from %s in %q", c.href, c.at, c.lang)
	}
}

func TestSomeoneElsesMarkIsNotTheLogo(t *testing.T) {
	at, _ := url.Parse("https://example.com/")
	p := readPage(t.Context(), []byte(`<div><img src="/iso9001_logo.jpg" alt="ISO 9001"><img class="logo" alt="Our partner" src="/a.png"><img class="logo" src="/ours.png"></div>`), at)
	if assert.Len(t, p.logos, 1) {
		assert.Equal(t, "/ours.png", p.logos[0].at.Path)
	}
}

func TestColoursByTheirNameAndTheFontInOneLine(t *testing.T) {
	css := []string{`:root{--c:#0b6e4f} body{font:400 16px/1.5 "Work Sans",sans-serif} .contrast-high .btn{background:#ffff00} .btn{background:var(--c)} a{color:var(--c)}`}
	assert.Equal(t, "#0b6e4f", colors(t.Context(), "", css)[0])
	name, kind := font(t.Context(), css)
	assert.Equal(t, "Work Sans", name)
	assert.Equal(t, "sans", kind)
}
