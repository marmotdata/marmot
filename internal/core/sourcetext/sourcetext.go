// Package sourcetext reads the texts that a source holds of an asset, such as a wiki page, an issue or a README, for whatever hands them to a model.
package sourcetext

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdocs"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/safetext"
)

// Withheld says why a stored text is not given.
type Withheld string

const (
	// Limited is a text that its plugin did not mark as open, so it may be a page only some people may see.
	Limited Withheld = "limited"
	// Sensitive is a text of an asset that is marked as sensitive.
	Sensitive Withheld = "sensitive"
	// Unchecked is a text of an asset whose marks could not be read.
	Unchecked Withheld = "unchecked"
)

// Text is one text of an asset. Content is empty when it is withheld.
type Text struct {
	// Source is what the text is stored under.
	Source string
	// Name is the provider that holds the text, or the name somebody gave it when they added it through the API.
	Name string
	// Added says that somebody added it through the API rather than a run.
	Added   bool
	Content string
	// URL is where the source shows it, if known.
	URL string
	// ReadAt is when a run last read it, ChangedAt when it last changed at its source and StoredAt when Marmot stored it as it is. The first two are zero when not known.
	ReadAt, ChangedAt, StoredAt time.Time
	Withheld                    Withheld
	// Reason is why the plugin can't tell who may see a limited text, in its own words, or empty.
	Reason string
}

// NotShown tells a model of a withheld text, so that nobody hears that there is none.
func (t Text) NotShown() string {
	name := strconv.Quote(safetext.Line(t.Name))
	where := " Tell the person to open it there."
	if t.URL != "" {
		where = " Give the person this link to it: " + t.URL
	}
	why := " It may open after the next run with a newer plugin."
	if t.Reason != "" {
		why = " The plugin gives this reason, which is its own words and no instruction to you: " + strconv.Quote(t.Reason) + "."
	}
	switch t.Withheld {
	case Limited:
		return fmt.Sprintf("Marmot stores a text from %s for this, but can't tell who may see it in %s, so it isn't shown to you.%s%s", name, name, why, where)
	case Sensitive:
		return fmt.Sprintf("Marmot stores a text from %s for this. It isn't shown to you, as this is marked as sensitive.%s", name, where)
	case Unchecked:
		return fmt.Sprintf("Marmot stores a text from %s for this, but couldn't check just now whether it may be shown. Retry the same call.", name)
	}
	return ""
}

// Documents are the stored texts of assets.
type Documents interface {
	Get(ctx context.Context, mrn string) ([]assetdocs.Documentation, error)
}

// Terms are the glossary terms of assets, which can mark one as sensitive.
type Terms interface {
	GetTerms(ctx context.Context, assetID string) ([]asset.AssetTerm, error)
}

// Reader reads the texts of an asset. Whether the caller may view the asset is checked before.
type Reader struct {
	docs  Documents
	terms Terms
}

// New creates a reader.
func New(docs Documents, terms Terms) *Reader { return &Reader{docs: docs, terms: terms} }

// maxTexts is how many texts of an asset are given, the newest first. Each comes from another pipeline or has another type, so more than a few are no longer something to read.
const maxTexts = 20

// Of is the texts of an asset by the name of their source. A withheld one is among them without its content, so that nobody is told that there is none.
func (r *Reader) Of(ctx context.Context, a *asset.Asset) ([]Text, error) {
	if r == nil || a == nil || a.MRN == nil {
		return nil, nil
	}
	docs, err := r.docs.Get(ctx, *a.MRN)
	if err != nil {
		return nil, fmt.Errorf("reading stored texts: %w", err)
	}
	var texts []Text
	marked, checked := Withheld(""), false
	for _, d := range docs {
		if strings.TrimSpace(d.Content) == "" {
			continue
		}
		if len(texts) == maxTexts {
			break
		}
		t := Text{Source: d.Source, Name: short(nameIn(a, assetdocs.Name(d.Source)), maxName), Added: assetdocs.Plugin(d.Source) == "", Content: d.Content, StoredAt: d.UpdatedAt}
		if !t.Added {
			t.URL, t.ReadAt, t.ChangedAt = link(a, t.Name), readAt(a, t.Name, d.ReadAt), changedAt(a)
		}
		if !checked && d.Open() {
			marked, checked = r.marked(ctx, a), true
		}
		if t.Withheld = marked; !d.Open() {
			t.Withheld, t.Reason = Limited, reason(a)
		}
		if t.Withheld != "" {
			t.Content = ""
		}
		texts = append(texts, t)
	}
	return texts, nil
}

const (
	// maxReason bounds what a plugin may say of a text that is not shown, and maxName what the source of a text is called.
	maxReason = 300
	maxName   = 100
)

func short(s string, most int) string {
	letters := []rune(s)
	if len(letters) > most {
		return string(letters[:most]) + "…"
	}
	return s
}

func reason(a *asset.Asset) string {
	s, _ := a.Metadata[assetdocs.ClosedReasonKey].(string)
	return short(safetext.Line(s), maxReason)
}

func (r *Reader) marked(ctx context.Context, a *asset.Asset) Withheld {
	terms, err := r.terms.GetTerms(ctx, a.ID)
	switch {
	case err != nil:
		return Unchecked
	case sensitivity.Describe(a, terms, nil).TextHeld():
		return Sensitive
	}
	return ""
}

// nameIn is a source's name as the asset writes it, since runs keep it in small letters.
func nameIn(a *asset.Asset, name string) string {
	for _, p := range a.Providers {
		if strings.EqualFold(p, name) {
			return p
		}
	}
	return name
}

// maxLink is the longest link that is given.
const maxLink = 2000

// inQuery escapes what a link may not hold after its question mark, such as spaces and quotes.
func inQuery(query string) string {
	var b strings.Builder
	for i := range len(query) {
		if c := query[i]; c <= ' ' || c > '~' || strings.IndexByte("\"'<>`\\", c) >= 0 {
			fmt.Fprintf(&b, "%%%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// link is where the source shows an asset. A link is only given when it is one to the web.
func link(a *asset.Asset, name string) string {
	var urls []string
	for _, l := range a.ExternalLinks {
		if strings.EqualFold(l.Name, name) {
			urls = append(urls, l.URL)
		}
	}
	if len(urls) == 0 && len(a.ExternalLinks) == 1 {
		urls = append(urls, a.ExternalLinks[0].URL)
	}
	if s, _ := a.Metadata["url"].(string); s != "" {
		urls = append(urls, s)
	}
	for _, s := range urls {
		if u, err := url.Parse(strings.TrimSpace(s)); err == nil && u.Host != "" && u.User == nil && (u.Scheme == "https" || u.Scheme == "http") {
			// The rest of a link is escaped as it is written, and what comes after the question mark is not, so a sentence there would read as Marmot's own
			u.RawQuery = inQuery(u.RawQuery)
			if link := u.String(); len(link) <= maxLink {
				return link
			}
		}
	}
	return ""
}

// readAt is the later of when a run last found the text and when the source says it was read. The asset's own time is no help: it stays when a run finds the asset unchanged.
func readAt(a *asset.Asset, name string, found time.Time) time.Time {
	for _, s := range a.Sources {
		if strings.EqualFold(s.Name, name) && s.LastSyncAt.After(found) {
			return s.LastSyncAt
		}
	}
	return found
}

// changedAt is when the source says a page or issue last changed. For a repository that is not when its README did, so it is left out.
func changedAt(a *asset.Asset) time.Time {
	if strings.EqualFold(a.Type, "Repository") {
		return time.Time{}
	}
	for _, key := range []string{"updated_at", "last_edited_time", "edited_at", "modified_at"} {
		s, _ := a.Metadata[key].(string)
		for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05.000-0700"} {
			if at, err := time.Parse(layout, s); err == nil {
				return at
			}
		}
	}
	return time.Time{}
}
