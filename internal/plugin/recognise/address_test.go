package recognise

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAFormNamesAPathOfAHost(t *testing.T) {
	for _, form := range []string{"docs.google.com/document/d/", "{account}.atlassian.net/browse/", "linear.app/{account}/issue/", "coda.io/d/"} {
		_, err := ParseAddress(form)
		assert.NoError(t, err, form)
	}
	for _, form := range []string{
		"", "/", "docs.google.com", "docs.google.com/", "docs.google.com/document", "docs.google.com//", "docs.google.com/a//", "/document/d/",
		"https://docs.google.com/document/", "docs.google.com:443/document/", "Docs.google.com/document/", "www.example.com/document/", "localhost/document/", "10.0.0.1/document/",
		"*/document/", "*.example.com/document/", "*.*/d/", "example.com/*/", "example.com/d*/", "example.com/a/b/c/", "example.com/a?b/", "example.com/a b/",
		"{account}/d/", "{account}.com/d/", "{account}.co.uk/d/", "{account}.github.io/d/", "{account}.notion.site/d/", "{account}.*/d/", "a.{account}.example.com/d/", "x{account}.example.com/d/", "{account}.{account}.example.com/d/",
		"{account}.example.com/{account}/", "example.com/{account}/{account}/", "example.com/x{account}/", "example.com/{name}/",
	} {
		_, err := ParseAddress(form)
		assert.Error(t, err, form)
	}
}

func TestAFormHoldsOneNameBeforeItsHost(t *testing.T) {
	a, err := ParseAddress("{account}.example.com/d/")
	require.NoError(t, err)
	account, ok := a.Holds("shop.example.com")
	assert.True(t, ok)
	assert.Equal(t, "shop", account)
	for _, host := range []string{"example.com", ".example.com", "a.shop.example.com", "shopexample.com", "shop.example.com.evil.org"} {
		_, ok := a.Holds(host)
		assert.False(t, ok, host)
	}
}

func TestADeclarationHasFewFormsThatDoNotOverlap(t *testing.T) {
	d := func(forms ...string) error { return (&Declaration{Plugin: "x", Addresses: forms}).Check("x") }
	require.NoError(t, d("example.com/a/"), "addresses alone are something to go by")
	ten := []string{"a.example.com/d/", "b.example.com/d/", "c.example.com/d/", "d.example.com/d/", "e.example.com/d/", "f.example.com/d/", "g.example.com/d/", "h.example.com/d/", "i.example.com/d/", "j.example.com/d/"}
	require.NoError(t, d(ten...))
	require.Error(t, d(append(ten, "k.example.com/d/")...))
	require.NoError(t, d("example.com/a/", "example.com/b/", "example.org/a/"))
	for _, two := range [][]string{{"example.com/a/", "example.com/a/"}, {"example.com/a/", "example.com/a/b/"}, {"example.com/{account}/", "example.com/a/"}, {"{account}.example.com/a/", "shop.example.com/a/"}, {"shop.example.com/a/", "{account}.example.com/a/"}} {
		assert.Error(t, d(two...), two)
	}
}
