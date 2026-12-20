package mediawiki

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// namespace is one namespace as siteinfo lists it.
type namespace struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	Canonical string `json:"canonical"`
	Content   bool   `json:"content"`
	Case      string `json:"case"`
}

// site is what siteinfo says about the wiki.
type site struct {
	SiteName   string
	Generator  string
	MainPage   string
	Base       string
	Server     string
	Script     string
	Article    string
	Language   string
	WikiID     string
	Case       string
	Host       string
	Namespaces map[int]namespace
	// aliases holds every prefix that names a namespace, lower-cased: its name, canonical name and aliases.
	aliases    map[string]int
	extensions map[string]bool
}

// readSite reads the wiki's general information, namespaces and installed extensions.
func readSite(ctx context.Context, c *client, endpoint string) (*site, error) {
	var out struct {
		Query struct {
			General struct {
				SiteName    string `json:"sitename"`
				Generator   string `json:"generator"`
				MainPage    string `json:"mainpage"`
				Base        string `json:"base"`
				Server      string `json:"server"`
				Script      string `json:"script"`
				ArticlePath string `json:"articlepath"`
				Lang        string `json:"lang"`
				WikiID      string `json:"wikiid"`
				Case        string `json:"case"`
			} `json:"general"`
			Namespaces map[string]namespace `json:"namespaces"`
			Aliases    []struct {
				ID    int    `json:"id"`
				Alias string `json:"alias"`
			} `json:"namespacealiases"`
			Extensions []struct {
				Name string `json:"name"`
			} `json:"extensions"`
		} `json:"query"`
	}
	if err := c.get(ctx, url.Values{"action": {"query"}, "meta": {"siteinfo"}, "siprop": {"general|namespaces|namespacealiases|extensions"}}, &out); err != nil {
		return nil, fmt.Errorf("reading the wiki's site information: %w", err)
	}
	g := out.Query.General
	s := &site{
		SiteName: oneLine(g.SiteName), Generator: oneLine(g.Generator), MainPage: oneLine(g.MainPage), Base: g.Base,
		Script: g.Script, Article: g.ArticlePath, Language: g.Lang, WikiID: oneLine(g.WikiID), Case: g.Case,
		Namespaces: map[int]namespace{}, aliases: map[string]int{}, extensions: map[string]bool{},
	}
	if s.Article == "" {
		s.Article = "/index.php?title=$1"
	}
	api, _ := url.Parse(endpoint)
	server := g.Server
	// Wikimedia wikis report a protocol-relative server, such as //en.wikipedia.org.
	if strings.HasPrefix(server, "//") {
		server = api.Scheme + ":" + server
	}
	s.Server = strings.TrimRight(server, "/")
	if u, err := url.Parse(s.Server); err == nil && u.Host != "" {
		s.Host = strings.ToLower(u.Hostname())
	} else {
		s.Host = strings.ToLower(api.Hostname())
	}
	if strings.HasPrefix(s.Base, "//") {
		s.Base = api.Scheme + ":" + s.Base
	}
	for _, ns := range out.Query.Namespaces {
		s.Namespaces[ns.ID] = ns
		for _, name := range []string{ns.Name, ns.Canonical} {
			if name != "" {
				s.aliases[strings.ToLower(name)] = ns.ID
			}
		}
	}
	for _, a := range out.Query.Aliases {
		s.aliases[strings.ToLower(normalizeTitle(a.Alias))] = a.ID
	}
	for _, e := range out.Query.Extensions {
		s.extensions[e.Name] = true
	}
	return s, nil
}

// normalizeTitle turns underscores into spaces and collapses runs of space, as MediaWiki does with a title.
func normalizeTitle(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(stripControl(s), "_", " ")), " ")
}

// canonical normalizes a title part and upper-cases its first letter on wikis whose titles are first-letter case-insensitive, the default.
func (s *site) canonical(name string) string {
	name = normalizeTitle(name)
	if s.Case == "case-sensitive" || name == "" {
		return name
	}
	r, n := utf8.DecodeRuneInString(name)
	return string(unicode.ToUpper(r)) + name[n:]
}

// canonicalTitle normalizes a full title: a known namespace prefix takes the namespace's own name, and the rest is canonical.
func (s *site) canonicalTitle(title string) string {
	title = normalizeTitle(title)
	if prefix, rest, ok := strings.Cut(title, ":"); ok {
		if id, ok := s.aliases[strings.ToLower(strings.TrimSpace(prefix))]; ok && id != nsMain {
			name := prefix
			if ns, ok := s.Namespaces[id]; ok && ns.Name != "" {
				name = ns.Name
			}
			return name + ":" + s.canonical(rest)
		}
	}
	return s.canonical(title)
}

// namespaceName is a namespace's local name, "Main" for the main namespace.
func (s *site) namespaceName(id int) string {
	if id == nsMain {
		return "Main"
	}
	if ns, ok := s.Namespaces[id]; ok && ns.Name != "" {
		return ns.Name
	}
	return fmt.Sprintf("Namespace %d", id)
}

// categoryName strips the category namespace prefix, in any of its names, from a title.
func (s *site) categoryName(title string) string {
	title = normalizeTitle(title)
	if prefix, rest, ok := strings.Cut(title, ":"); ok {
		if id, ok := s.aliases[strings.ToLower(strings.TrimSpace(prefix))]; ok && id == nsCategory {
			return s.canonical(rest)
		}
	}
	return s.canonical(title)
}

// categoryTitle is the full title of a category, with the wiki's own prefix.
func (s *site) categoryTitle(name string) string {
	prefix := "Category"
	if ns, ok := s.Namespaces[nsCategory]; ok && ns.Name != "" {
		prefix = ns.Name
	}
	return prefix + ":" + s.canonical(name)
}

// categoryPrefixes are every name the category namespace goes by.
func (s *site) categoryPrefixes() []string {
	var out []string
	for name, id := range s.aliases {
		if id == nsCategory {
			out = append(out, name)
		}
	}
	return out
}

// pageURL is the address of a page on the wiki's web interface.
func (s *site) pageURL(title string) string {
	path := strings.ReplaceAll(s.canonicalTitle(title), " ", "_")
	escaped := strings.ReplaceAll(url.QueryEscape(path), "+", "%20")
	// MediaWiki keeps these readable in its own links.
	for _, keep := range []string{":", "/", "(", ")", ",", "!", "*", "@", "$", ";", "~"} {
		escaped = strings.ReplaceAll(escaped, url.QueryEscape(keep), keep)
	}
	return s.Server + strings.Replace(s.Article, "$1", escaped, 1)
}
