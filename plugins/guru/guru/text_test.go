package guru

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHTMLToMarkdown(t *testing.T) {
	text, hrefs := htmlToMarkdown(`<h1>Title</h1><p>One <em>two</em> <a href="https://example.com/x?token=abc#f">link</a> <a href="javascript:alert(1)">bad</a></p><pre><code>line 1
  line 2</code></pre><style>p{}</style><ol><li>a</li><li>b</li></ol>`)
	assert.Equal(t, "# Title\n\nOne *two* [link](https://example.com/x) bad\n\n```\nline 1\n  line 2\n```\n\n- a\n- b", text)
	assert.Equal(t, []string{"https://example.com/x?token=abc#f", "javascript:alert(1)"}, hrefs)

	plain, _ := htmlToMarkdown("Just **markdown** text")
	assert.Equal(t, "Just **markdown** text", plain)
}

func TestCardLinkKey(t *testing.T) {
	for href, want := range map[string]string{
		"https://app.getguru.com/card/iGEr5Eyc/Onboarding": "iGEr5Eyc",
		"https://APP.getguru.com/card/iGEr5Eyc":            "iGEr5Eyc",
		"/card/" + c1:                                      c1,
		"https://evil.example/card/iGEr5Eyc":               "",
		"https://app.getguru.com/folders/abc":              "",
		"mailto:card/abc":                                  "",
		"https://app.getguru.com/card/../x":                "",
	} {
		assert.Equal(t, want, cardLinkKey(href), href)
	}
	assert.Equal(t, "iGEr5Eyc", slugKey("iGEr5Eyc/Onboarding-checklist"))
	assert.Equal(t, "", slugKey(""))
}

func TestAppURL(t *testing.T) {
	assert.Equal(t, "https://app.getguru.com/card/abc/Title", appURL("card", "abc/Title"))
	assert.Equal(t, "", appURL("card", "../admin"))
	assert.Equal(t, "", appURL("card", "a?x=1"))
	assert.Equal(t, "", appURL("card", ""))
}

func TestCapText(t *testing.T) {
	s := strings.Repeat("é", 10)
	assert.Equal(t, "éé", capText(s, 5))
}

func TestNextPage(t *testing.T) {
	c := newClient(t.Context(), "https://api.getguru.com/api/v1", "u", "t", "ua")
	u, err := c.nextPage(`< https://api.getguru.com/api/v1/search/query?token=abc >; rel="next-page"`)
	assert.NoError(t, err)
	assert.Equal(t, "https://api.getguru.com/api/v1/search/query?token=abc", u.String())
	u, err = c.nextPage("")
	assert.NoError(t, err)
	assert.Nil(t, u)
	for _, bad := range []string{`<https://evil.example/api/v1/x>; rel="next-page"`, `<http://api.getguru.com/api/v1/x>; rel="next-page"`, `<https://api.getguru.com/other>; rel="next-page"`, `<https://u:p@api.getguru.com/api/v1/x>; rel="next-page"`} {
		_, err := c.nextPage(bad)
		assert.Error(t, err, bad)
	}
}
