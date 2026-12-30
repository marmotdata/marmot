package markdown

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// EntryFields documents the metadata each entry carries. Marmot's plugin
// interface has no fields for an entry's status, details, owners, links or
// review date yet, so they travel under "knowledge" in the asset's
// metadata, shaped like Marmot's own knowledge save request, until it does.
type EntryFields struct {
	Kind          string           `json:"kind" metadata:"knowledge.kind" description:"The entry's kind, such as runbook or decision; also its asset type"`
	Status        string           `json:"status" metadata:"knowledge.status" description:"One of the kind's statuses, from frontmatter or the kind's default"`
	Fields        map[string]any   `json:"fields,omitempty" metadata:"knowledge.fields" description:"The kind's details, checked against the kind as Marmot checks them"`
	Links         []map[string]any `json:"links,omitempty" metadata:"knowledge.links" description:"Assets the entry applies to, documents or relates to: each a relation and a target MRN or asset name"`
	ReviewBy      string           `json:"review_by,omitempty" metadata:"knowledge.review_by" description:"When an owner should check the entry is still true, YYYY-MM-DD"`
	EffectiveFrom string           `json:"effective_from,omitempty" metadata:"knowledge.effective_from" description:"When the entry comes into force, YYYY-MM-DD"`
	Supersedes    string           `json:"supersedes,omitempty" metadata:"knowledge.supersedes" description:"MRN of the entry this one replaces"`
	Problems      []string         `json:"problems,omitempty" metadata:"knowledge.problems" description:"What in the file Marmot would refuse, and was left out"`

	// Owners sits beside the asset's other metadata, where the GitHub
	// plugin puts CODEOWNERS, since owners belong to the asset rather than
	// its knowledge record.
	Owners []string `metadata:"owners" description:"Owners as written in frontmatter, such as team:Billing or alice@example.com"`

	SourcePath     string `metadata:"source_path" description:"The file's path relative to the configured folder"`
	SourceBackend  string `metadata:"source_backend" description:"local, s3 or git"`
	SourceRevision string `metadata:"source_revision" description:"sha256 of the file as read, the revision read_entry_source returns"`
	SourceURL      string `metadata:"source_url" description:"Where people read the file"`
	RepoPath       string `metadata:"repo_path" description:"The file's path in its Git repository, for an edit proposed with the GitHub plugin"`
	Redactions     int    `metadata:"redactions" description:"How many credentials were replaced with REDACTED"`
}

// Relations an entry can have to an asset, as Marmot names them, and the
// frontmatter keys that set each.
var relationKeys = []struct{ key, relation string }{
	{"applies_to", "applies_to"},
	{"documents", "documents"},
	{"related_to", "related_to"},
}

const (
	maxLinks       = 100
	maxOwners      = 20
	maxTags        = 50
	maxRenamedFrom = 5
	maxTitle       = 200
)

// frontmatterKeys are the keys the plugin reads itself; any other key that
// names a detail of the entry's kind is taken as that detail, and the rest
// (Hugo settings, other tools' attributes) are left alone.
var frontmatterKeys = []string{
	"kind", "status", "title", "summary", "description", "owners", "owner", "tags",
	"applies_to", "documents", "related_to", "review_by", "effective_from", "in_force_from",
	"supersedes", "replaces", "id", "renamed_from", "fields", "marmot",
}

// entry is one file made into a knowledge entry.
type entry struct {
	path    string
	id      string
	asset   pluginsdk.Asset
	writeup string
	// supersedes is the frontmatter value, resolved once every entry is known.
	supersedes string
	knowledge  map[string]any
}

// discoverEntries reads the selected files and builds an entry from each
// one that has a kind. A file that cannot be parsed is skipped with a warning
// rather than failing the run: one broken page should not keep the rest of
// a handbook out of the catalog. One that is there and cannot be read is
// named as not read, so Marmot keeps the entry it had.
func discoverEntries(ctx context.Context, c *Config, b backend) ([]*entry, []pluginsdk.NotRead, error) {
	sel, err := newSelector(c)
	if err != nil {
		return nil, nil, err
	}
	files, err := b.list(ctx)
	if err != nil {
		return nil, nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].path < files[j].path })

	var entries []*entry
	var unread []unreadFile
	byMRN := map[string]string{}
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if why := sel.why(f.path); why != "" {
			log.Debug().Str("path", f.path).Str("reason", why).Msg("Skipping file")
			continue
		}
		if f.size > c.maxFileBytes() {
			log.Warn().Str("path", f.path).Int64("bytes", f.size).Msg("Skipping file larger than max_file_bytes")
			continue
		}
		data, err := b.read(ctx, f.path, c.maxFileBytes())
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, nil, err
			}
			log.Warn().Err(err).Str("path", f.path).Msg("Skipping file that could not be read")
			if !errors.Is(err, errNotFound) && !errors.Is(err, errTooLarge) && !errors.Is(err, errNotRegular) && !errors.Is(err, errBadPath) {
				unread = append(unread, unreadFile{f.path, err})
			}
			continue
		}
		e, err := buildEntry(c, b, f.path, data)
		if err != nil {
			log.Warn().Err(err).Str("path", f.path).Msg("Skipping file")
			continue
		}
		if e == nil {
			continue
		}
		mrn := *e.asset.MRN
		if other, ok := byMRN[mrn]; ok {
			// Two files that differ only in case, or share an id, would be
			// one asset; the first by path keeps it.
			log.Warn().Str("path", f.path).Str("other", other).Str("mrn", mrn).Msg("Skipping file whose identity another file already has; give one an id")
			continue
		}
		byMRN[mrn] = f.path
		entries = append(entries, e)
	}
	resolveSupersedes(entries)
	return entries, notRead(c, unread), nil
}

// unreadFile is a file that is there and could not be read.
type unreadFile struct {
	path string
	err  error
}

// maxNamedUnread bounds the unread files named one by one, as Marmot shows about that many reasons.
const maxNamedUnread = 19

// notRead names the entries of the files that could not be read. The kind in an entry's MRN is in the file, so each file is named under every kind. An entry that has an id cannot be told by its path: Marmot keeps it too, as it keeps whatever it does not find while a part is not read.
func notRead(c *Config, files []unreadFile) []pluginsdk.NotRead {
	var out []pluginsdk.NotRead
	name := func(p, reason string) {
		for _, k := range kinds {
			mrn := c.AssetMRN(k.assetType, providerMarkdown, append([]string{c.collection()}, identity(p, "")...)...)
			out = append(out, pluginsdk.NotRead{Under: mrn, Reason: reason})
		}
	}
	const whatToDo = "Give whoever runs the plugin read access, or list such files under exclude."
	for i, f := range files {
		if i == maxNamedUnread {
			name(f.path, fmt.Sprintf("%d more files could not be read. %s", len(files)-i, whatToDo))
			break
		}
		why := f.err
		// The path in it can be the temporary folder's
		var at *fs.PathError
		if errors.As(why, &at) {
			why = at.Err
		}
		name(f.path, fmt.Sprintf("The file %s could not be read: %s. %s", f.path, why, whatToDo))
	}
	return out
}

// buildEntry makes one file into an entry, or returns nil for a file that
// is not meant to be one.
func buildEntry(c *Config, b backend, p string, data []byte) (*entry, error) {
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("not UTF-8 text")
	}
	raw := string(data)
	if isEncrypted(raw) {
		return nil, fmt.Errorf("encrypted content is never catalogued")
	}
	// Redacted before parsing, so a credential in frontmatter is caught too.
	text, redactions := redact(raw)
	doc, err := parseDocument(text)
	if err != nil {
		return nil, err
	}
	fm := doc.frontmatter
	if fm == nil {
		if !c.IncludeWithoutFrontmatter {
			log.Debug().Str("path", p).Msg("Skipping file without frontmatter")
			return nil, nil
		}
		fm = map[string]any{}
	}
	if v, ok := fm["marmot"].(bool); ok && !v {
		return nil, nil
	}
	k, ok, err := resolveKind(c, p, fm)
	if err != nil {
		return nil, err
	}
	if !ok {
		log.Debug().Str("path", p).Msg("Skipping file with no kind")
		return nil, nil
	}

	var problems []string
	var owned []string
	statusValue := k.defaultStatus
	if s, ok := scalarString(fm["status"]); ok && strings.TrimSpace(s) != "" {
		if v, ok := k.statusOf(s); ok {
			statusValue = v
		} else {
			problems = append(problems, fmt.Sprintf("status %q is not a %s status; use one of %s", s, k.id, strings.Join(k.statusValues(), ", ")))
		}
	}

	details := map[string]any{}
	if nested, ok := fm["fields"].(map[string]any); ok {
		for key, v := range nested {
			details[key] = v
		}
	} else if fm["fields"] != nil {
		problems = append(problems, "fields must be a mapping of the kind's details")
	}
	for key, v := range fm {
		if slices.Contains(frontmatterKeys, key) {
			continue
		}
		if _, ok := k.field(key); ok {
			details[key] = v
		}
	}
	fields, fieldProblems := k.cleanFields(statusValue, details)
	problems = append(problems, fieldProblems...)

	knowledge := map[string]any{"kind": k.id, "status": statusValue}
	if len(fields) > 0 {
		knowledge["fields"] = fields
	}
	for _, d := range []struct {
		out  string
		keys []string
	}{
		{"review_by", []string{"review_by"}},
		{"effective_from", []string{"effective_from", "in_force_from"}},
	} {
		for _, key := range d.keys {
			if fm[key] == nil {
				continue
			}
			s, _ := scalarString(fm[key])
			if v, ok := normaliseDate(s); ok {
				knowledge[d.out] = v
			} else {
				problems = append(problems, fmt.Sprintf("%s must be a date written as YYYY-MM-DD", key))
			}
			break
		}
	}
	if owners := stringList(fm["owners"], fm["owner"]); len(owners) > 0 {
		if len(owners) > maxOwners {
			problems = append(problems, fmt.Sprintf("only the first %d owners are kept", maxOwners))
			owners = owners[:maxOwners]
		}
		owned = owners
	}
	var links []map[string]any
	for _, r := range relationKeys {
		for _, target := range stringList(fm[r.key]) {
			links = append(links, map[string]any{"relation": r.relation, "target": target})
		}
	}
	if len(links) > maxLinks {
		problems = append(problems, fmt.Sprintf("only the first %d links are kept; match the rest with a rule in Marmot", maxLinks))
		links = links[:maxLinks]
	}
	if len(links) > 0 {
		knowledge["links"] = links
	}

	id, _ := scalarString(fm["id"])
	id = strings.Trim(strings.TrimSpace(id), "/")
	segments := identity(p, id)
	provider := providerMarkdown
	collection := c.collection()
	mrn := c.AssetMRN(k.assetType, provider, append([]string{collection}, segments...)...)

	// The MRN carries the kind's type, so the same file under any other
	// kind, or at a path it was renamed from, is the same entry moved:
	// Marmot keeps its id, owners and knowledge record.
	var previous []string
	previousPaths := [][]string{segments}
	renamed := stringList(fm["renamed_from"])
	if len(renamed) > maxRenamedFrom {
		problems = append(problems, fmt.Sprintf("only the first %d renamed_from paths are kept", maxRenamedFrom))
		renamed = renamed[:maxRenamedFrom]
	}
	for _, old := range renamed {
		if checkRelPath(strings.Trim(old, "/")) != nil {
			problems = append(problems, fmt.Sprintf("renamed_from %q is not a path in the folder", old))
			continue
		}
		previousPaths = append(previousPaths, identity(strings.Trim(old, "/"), ""))
	}
	for _, segs := range previousPaths {
		for _, other := range kinds {
			m := c.AssetMRN(other.assetType, provider, append([]string{collection}, segs...)...)
			if m != mrn {
				previous = append(previous, m)
			}
		}
	}

	title, _ := scalarString(fm["title"])
	title = strings.TrimSpace(title)
	writeup := doc.body
	if title == "" && doc.title != "" {
		title = doc.title
		writeup = stripLeadingTitle(doc.body, doc.title)
	}
	if title == "" {
		title = strings.TrimSuffix(path.Base(p), path.Ext(p))
	}
	title = capRunes(title, maxTitle)
	summary, _ := scalarString(fm["summary"])
	if strings.TrimSpace(summary) == "" {
		summary, _ = scalarString(fm["description"])
	}
	summary = capRunes(strings.TrimSpace(summary), maxText)
	if summary == "" {
		summary = doc.summary
	}

	if len(problems) > 0 {
		knowledge["problems"] = problems
		log.Warn().Str("path", p).Strs("problems", problems).Msg("Some of the file's knowledge details were left out")
	}

	metadata := map[string]any{
		"knowledge":       knowledge,
		"source_path":     p,
		"source_backend":  b.name(),
		"source_revision": revisionOf([]byte(raw)),
	}
	link := b.link(p)
	if link != "" {
		metadata["source_url"] = link
	}
	if rp := b.repoPath(p); rp != "" {
		metadata["repo_path"] = rp
	}
	if len(owned) > 0 {
		metadata["owners"] = owned
	}
	if redactions > 0 {
		metadata["redactions"] = redactions
		log.Warn().Str("path", p).Int("count", redactions).Msg("Replaced credentials in the file with REDACTED")
	}

	tags := stringList(fm["tags"])
	for i, t := range tags {
		tags[i] = strings.TrimPrefix(t, "#")
	}
	tags = uniqueStrings(append(tags, pluginsdk.InterpolateTags(c.Tags, metadata)...))
	if len(tags) > maxTags {
		tags = tags[:maxTags]
	}

	var externalLinks []pluginsdk.AssetExternalLink
	if link != "" {
		externalLinks = append(externalLinks, pluginsdk.AssetExternalLink{Name: "Source", Icon: "mdi:file-document-outline", URL: link})
	}
	if u, ok := fields["url"].(string); ok && k.id == "reference" {
		externalLinks = append(externalLinks, pluginsdk.AssetExternalLink{Name: "Document", Icon: "mdi:open-in-new", URL: u})
	}
	for _, l := range c.ExternalLinks {
		externalLinks = append(externalLinks, pluginsdk.AssetExternalLink(l))
	}

	e := &entry{
		path:      p,
		id:        id,
		writeup:   strings.TrimSpace(writeup),
		knowledge: knowledge,
		asset: pluginsdk.Asset{
			Name:          &title,
			MRN:           &mrn,
			Type:          k.assetType,
			Providers:     []string{provider},
			Metadata:      metadata,
			Tags:          tags,
			ExternalLinks: externalLinks,
			PreviousMRNs:  previous,
		},
	}
	if summary != "" {
		e.asset.Description = &summary
	}
	for _, key := range []string{"supersedes", "replaces"} {
		if s, ok := scalarString(fm[key]); ok && strings.TrimSpace(s) != "" {
			e.supersedes = strings.TrimSpace(s)
			break
		}
	}
	return e, nil
}

// resolveKind takes the kind from frontmatter, then kind_mapping, then
// default_kind. A kind written in frontmatter that Marmot does not have is
// an error rather than a fall-through, since the author clearly meant one.
func resolveKind(c *Config, p string, fm map[string]any) (kind, bool, error) {
	if fm["kind"] != nil {
		s, _ := scalarString(fm["kind"])
		k, ok := kindOf(s)
		if !ok {
			return kind{}, false, fmt.Errorf("kind %q is not one Marmot has; use one of %s", s, strings.Join(kindIDs(), ", "))
		}
		return k, true, nil
	}
	for _, r := range c.KindMapping {
		g, err := compileGlob(r.Pattern)
		if err != nil {
			return kind{}, false, err
		}
		if g.match(p) {
			k, _ := kindOf(r.Kind)
			return k, true, nil
		}
	}
	if c.DefaultKind != "" {
		k, _ := kindOf(c.DefaultKind)
		return k, true, nil
	}
	return kind{}, false, nil
}

// identity is the path, or the id when set, without the file extension,
// split into the levels of the entry's MRN name.
func identity(p, id string) []string {
	if id != "" {
		return []string{id}
	}
	p = strings.TrimSuffix(p, path.Ext(p))
	return strings.Split(p, "/")
}

// resolveSupersedes points each entry's supersedes at the MRN of the entry
// it names by path, path without .md, or id. An MRN is kept as written;
// anything else is reported, since Marmot needs to know which entry.
func resolveSupersedes(entries []*entry) {
	index := map[string]string{}
	for _, e := range entries {
		mrn := *e.asset.MRN
		index[e.path] = mrn
		index[strings.TrimSuffix(e.path, path.Ext(e.path))] = mrn
		if e.id != "" {
			index[e.id] = mrn
		}
	}
	for _, e := range entries {
		if e.supersedes == "" {
			continue
		}
		ref := strings.Trim(e.supersedes, "/")
		switch mrn, ok := index[ref]; {
		case strings.HasPrefix(e.supersedes, "mrn://"):
			e.knowledge["supersedes"] = e.supersedes
		case ok && mrn != *e.asset.MRN:
			e.knowledge["supersedes"] = mrn
		default:
			problems, _ := e.knowledge["problems"].([]string)
			e.knowledge["problems"] = append(problems, fmt.Sprintf("supersedes %q is not another entry in this folder or an MRN", e.supersedes))
		}
	}
}

// stringList flattens frontmatter values that may each be a string or a
// list of strings into one trimmed, de-duplicated list.
func stringList(values ...any) []string {
	var out []string
	for _, v := range values {
		for _, item := range listOf(v) {
			if s, ok := scalarString(item); ok {
				out = append(out, strings.TrimSpace(s))
			}
		}
	}
	return uniqueStrings(out)
}
