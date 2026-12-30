package discourse

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// openStatistic marks an asset whose texts everybody around it may read, which lets models and searches read them in Marmot. What only some may see, or nothing is known of, is left out before, so every text that is sent gets it.
const openStatistic = "marmot.text.open"

const (
	// maxSearchPages bounds one search, at 50 results a page.
	maxSearchPages = 200
	// maxListPages bounds one category's topic list, at 30 topics a page.
	maxListPages = 5000
	// maxGroupPages bounds the group list.
	maxGroupPages = 1000
)

var groupVisibility = map[int]string{0: "public", 1: "logged_on_users"}

// forum holds what one run read.
type forum struct {
	config *Config
	c      *client
	base   *url.URL

	categories []category
	byID       map[int64]*category
	tags       []tag
	hiddenTags map[string]bool
	// whispers says that the account may see replies only staff may.
	whispers bool
	// tagsRefused says whether the account may not read which tags are hidden.
	tagsRefused bool
	tagGroups   []tagGroup
	groups      []group
	members     map[string][]string
	topics      []*topic
	// left names the topics and tag groups left out because only some of the forum may see them. A hidden tag isn't in it, since its MRN holds its name.
	left []leftOut
	// leftOut counts what only some of the forum may see.
	leftOut int
}

func newForum(config *Config, c *client) *forum {
	return &forum{config: config, c: c, base: c.base, members: map[string][]string{}, hiddenTags: map[string]bool{}}
}

// host is the forum's host as the config names it, the first part of every MRN.
func (f *forum) host() string { return f.base.Host }

func (f *forum) link(path string) string { return f.base.String() + path }

func (f *forum) read(ctx context.Context) error {
	if err := f.readCategories(ctx); err != nil {
		return err
	}
	if f.config.IncludeTags {
		if err := f.readTags(ctx); err != nil {
			return err
		}
	} else {
		// Topics still carry their tags, so which are hidden is asked for all the same.
		if err := f.readTagGroups(ctx); err != nil && !refusedRead(err) {
			return err
		}
		f.tagGroups = nil
	}
	if f.config.IncludeGroups {
		if err := f.readGroups(ctx); err != nil {
			return err
		}
	}
	return f.readTopics(ctx)
}

func (f *forum) readCategories(ctx context.Context) error {
	var site siteInfo
	if err := f.c.get(ctx, "/site.json", nil, &site); err != nil {
		return fmt.Errorf("reading the categories: %w", err)
	}
	f.categories = site.Categories
	f.whispers = site.WhisperGroups != nil
	f.byID = map[int64]*category{}
	for i := range f.categories {
		f.byID[f.categories[i].ID] = &f.categories[i]
	}
	for i := range f.categories {
		if c := &f.categories[i]; !f.catalogued(c) {
			f.leftOut++
		}
	}
	return nil
}

// catalogued reports whether a category is kept: everyone may read it and what holds it, or the pipeline asks for restricted ones.
func (f *forum) catalogued(c *category) bool {
	if f.config.RestrictedTopics {
		return true
	}
	for depth := 0; c != nil && depth < len(f.categories); depth++ {
		if c.restricted() {
			return false
		}
		if c.ParentID == 0 {
			return true
		}
		c = f.byID[c.ParentID]
	}
	return false
}

// ref is how a pipeline names a category: its slug, and its parent's slug before it for a subcategory.
func (f *forum) ref(c *category) string {
	if p := f.byID[c.ParentID]; c.ParentID != 0 && p != nil {
		return p.Slug + "/" + c.Slug
	}
	return c.Slug
}

// matches reports whether a configured reference names the category.
func (f *forum) matches(r string, c *category) bool {
	return r == strings.ToLower(c.Slug) || r == strings.ToLower(f.ref(c))
}

// resolve finds the categories a list of references names. A reference to no category fails, so a mistyped slug is not mistaken for an empty category.
func (f *forum) resolve(field string, refs []string) ([]*category, error) {
	var out []*category
	for _, r := range refs {
		var found []*category
		for i := range f.categories {
			if f.matches(r, &f.categories[i]) {
				found = append(found, &f.categories[i])
			}
		}
		switch len(found) {
		case 0:
			return nil, fmt.Errorf("%s: the forum has no category %q that the account can see", field, r)
		case 1:
			out = append(out, found[0])
		default:
			return nil, fmt.Errorf("%s: more than one category has the slug %q; name it as parent/child", field, r)
		}
	}
	return out, nil
}

func (f *forum) readTags(ctx context.Context) error {
	var list tagList
	if err := f.c.get(ctx, "/tags.json", nil, &list); err != nil {
		if statusOf(err) == http.StatusNotFound {
			// Tagging is turned off on the forum.
			return nil
		}
		return fmt.Errorf("reading the tags: %w", err)
	}
	if err := f.readTagGroups(ctx); err != nil {
		return err
	}
	for _, t := range list.Tags {
		if f.hiddenTags[strings.ToLower(t.name())] {
			continue
		}
		// A tag used only on private messages would say what those messages are about.
		if !t.PMOnly && t.name() != "" {
			f.tags = append(f.tags, t)
		}
	}
	return nil
}

// readTagGroups reads the tag groups, and from them which tags only some may see.
func (f *forum) readTagGroups(ctx context.Context) error {
	var groups struct {
		TagGroups []tagGroup `json:"tag_groups"`
	}
	if err := f.c.get(ctx, "/tag_groups.json", nil, &groups); err != nil {
		if s := statusOf(err); s == http.StatusForbidden || s == http.StatusNotFound {
			return fmt.Errorf("reading the tag groups: %w; tag groups need a staff account's API key, or turn off include_tags", err)
		}
		return fmt.Errorf("reading the tag groups: %w", err)
	}
	// A tag is hidden when every group it is in is.
	hidden, shown := map[string]bool{}, map[string]bool{}
	for _, g := range groups.TagGroups {
		if g.open() {
			f.tagGroups = append(f.tagGroups, g)
		} else {
			f.leftOut++
			if f.config.IncludeTags {
				f.left = append(f.left, leftOut{f.mrn(tagGroupType, strconv.FormatInt(g.ID, 10)), tagGroupType})
			}
		}
		for _, t := range g.tags() {
			if g.open() {
				shown[strings.ToLower(t)] = true
			} else {
				hidden[strings.ToLower(t)] = true
			}
		}
	}
	// The list of tags may leave out those in groups, while topics still carry them.
	for name := range hidden {
		if !shown[name] {
			f.leftOut++
			f.hiddenTags[name] = true
		}
	}
	return nil
}

// readableTags returns what drops the tags only some may see from a topic's. An account that may not read the tag groups cannot tell which those are, so then every tag is dropped, or none with include_tags off.
func (f *forum) readableTags(ctx context.Context) (func([]string) []string, error) {
	err := f.readTagGroups(ctx)
	if refusedRead(err) {
		if !f.config.IncludeTags {
			return f.shownTags, nil
		}
		f.tagsRefused = true
		return func([]string) []string { return nil }, nil
	}
	return f.shownTags, err
}

func refusedRead(err error) bool {
	s := statusOf(err)
	return s == http.StatusForbidden || s == http.StatusNotFound
}

// shownTags are the tags without those only some may see.
func (f *forum) shownTags(tags []string) []string {
	return slices.DeleteFunc(slices.Clone(tags), func(tag string) bool { return f.hiddenTags[strings.ToLower(tag)] })
}

func (f *forum) readGroups(ctx context.Context) error {
	for page := 0; page < maxGroupPages; page++ {
		var p groupPage
		if err := f.c.get(ctx, "/groups.json", url.Values{"page": {strconv.Itoa(page)}}, &p); err != nil {
			return fmt.Errorf("reading the groups: %w", err)
		}
		if len(p.Groups) == 0 {
			break
		}
		for _, g := range p.Groups {
			if !open(g.VisibilityLevel) {
				continue
			}
			if !g.Automatic && !slices.ContainsFunc(f.groups, func(o group) bool { return o.ID == g.ID }) {
				f.groups = append(f.groups, g)
			}
		}
		if p.TotalRows > 0 && len(f.groups) >= p.TotalRows {
			break
		}
	}
	if !f.config.GroupMembers {
		return nil
	}
	for _, g := range f.groups {
		if !g.CanSeeMembers || !open(g.MembersLevel) {
			continue
		}
		names, err := f.readMembers(ctx, g.Name)
		if err != nil {
			return err
		}
		f.members[g.Name] = names
	}
	return nil
}

// readMembers lists a group's members by display name, in username order, up to max_group_members.
func (f *forum) readMembers(ctx context.Context, name string) ([]string, error) {
	var names []string
	for offset := 0; len(names) < f.config.MaxGroupMembers; {
		limit := min(50, f.config.MaxGroupMembers-len(names))
		var p memberPage
		q := url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}, "order": {"username"}, "asc": {"true"}}
		if err := f.c.get(ctx, "/groups/"+url.PathEscape(name)+"/members.json", q, &p); err != nil {
			return nil, fmt.Errorf("reading the members of group %s: %w", name, err)
		}
		for _, m := range p.Members {
			if len(names) < f.config.MaxGroupMembers {
				names = append(names, m.displayName())
			}
		}
		offset += len(p.Members)
		if len(p.Members) < limit || offset >= p.Meta.Total {
			break
		}
	}
	slices.Sort(names)
	return names, nil
}

// readTopics finds the topics worth cataloguing, then reads each one with its first post.
func (f *forum) readTopics(ctx context.Context) error {
	var ids []int64
	add := func(id int64) {
		if id != 0 && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if f.config.WikiTopics {
		if err := f.search(ctx, "in:wiki in:first", add); err != nil {
			return err
		}
	}
	if f.config.PinnedTopics {
		if err := f.search(ctx, "in:pinned", add); err != nil {
			return err
		}
		var b banner
		if err := f.c.get(ctx, "/site/banner.json", nil, &b); err != nil {
			return fmt.Errorf("reading the banner topic: %w", err)
		}
		add(b.topicID())
	}
	listed, err := f.resolve("topic_categories", f.config.TopicCategories)
	if err != nil {
		return err
	}
	inListed := map[int64]bool{}
	for _, c := range listed {
		inListed[c.ID] = true
		if err := f.listCategory(ctx, c, add); err != nil {
			return err
		}
	}

	definitions := map[int64]bool{}
	for _, c := range f.categories {
		if id := c.definitionTopic(); id != 0 {
			definitions[id] = true
		}
	}
	for _, id := range ids {
		if len(f.topics) >= f.config.MaxTopics {
			break
		}
		if definitions[id] {
			continue
		}
		var t topic
		if err := f.c.get(ctx, "/t/"+strconv.FormatInt(id, 10)+".json", nil, &t); err != nil {
			return fmt.Errorf("reading topic %d: %w", id, err)
		}
		if f.keep(&t, inListed) {
			f.topics = append(f.topics, &t)
		}
	}
	return nil
}

// keep reports whether a topic is catalogued: a listed public topic in a category the account can see, which is a wiki, pinned or banner topic, or is in a topic category with a wanted tag.
func (f *forum) keep(t *topic, inListed map[int64]bool) bool {
	c := f.byID[t.CategoryID]
	if !t.public() || c == nil {
		return false
	}
	if !f.catalogued(c) {
		f.leftOut++
		f.left = append(f.left, leftOut{f.mrn(topicType, strconv.FormatInt(t.ID, 10)), topicType})
		return false
	}
	first := t.firstPost()
	switch {
	case f.config.WikiTopics && first != nil && first.Wiki:
		return true
	case f.config.PinnedTopics && (t.pinned() || t.Archetype == "banner"):
		return true
	case inListed[t.CategoryID]:
		return len(f.config.TopicTags) == 0 || slices.ContainsFunc(t.Tags, func(tag string) bool { return slices.Contains(f.config.TopicTags, strings.ToLower(tag)) })
	}
	return false
}

// search pages through a search and adds each topic it finds.
func (f *forum) search(ctx context.Context, q string, add func(int64)) error {
	for page := 1; page <= maxSearchPages; page++ {
		var r searchResult
		if err := f.c.get(ctx, "/search.json", url.Values{"q": {q}, "page": {strconv.Itoa(page)}}, &r); err != nil {
			return fmt.Errorf("searching for %s topics: %w", q, err)
		}
		for _, t := range r.Topics {
			add(t.ID)
		}
		for _, p := range r.Posts {
			add(p.TopicID)
		}
		if len(r.Posts) == 0 || !r.more() {
			return nil
		}
	}
	return nil
}

// listCategory pages through a category's topics, its subcategories' left out, and adds those with a wanted tag.
func (f *forum) listCategory(ctx context.Context, c *category, add func(int64)) error {
	path := "/c/" + f.ref(c) + "/" + strconv.FormatInt(c.ID, 10) + "/l/latest.json"
	for page := 0; page < maxListPages; page++ {
		var l topicList
		if err := f.c.get(ctx, path, url.Values{"page": {strconv.Itoa(page)}, "no_subcategories": {"true"}}, &l); err != nil {
			return fmt.Errorf("listing the topics of category %s: %w", f.ref(c), err)
		}
		for _, t := range l.TopicList.Topics {
			if len(f.config.TopicTags) > 0 && !slices.ContainsFunc(t.Tags, func(tag string) bool { return slices.Contains(f.config.TopicTags, strings.ToLower(tag)) }) {
				continue
			}
			if t.CategoryID == c.ID {
				add(t.ID)
			}
		}
		if len(l.TopicList.Topics) == 0 || l.TopicList.MoreTopicsURL == "" {
			return nil
		}
	}
	return nil
}

func (f *forum) mrn(assetType string, part string) string {
	return f.config.AssetMRN(assetType, provider, f.host(), part)
}

func (f *forum) categoryURL(c *category) string {
	return f.link("/c/" + f.ref(c) + "/" + strconv.FormatInt(c.ID, 10))
}

func (f *forum) topicURL(id int64, slug string) string {
	if slug == "" {
		slug = "-"
	}
	return f.link("/t/" + slug + "/" + strconv.FormatInt(id, 10))
}

// topicLink is the ID of the topic a link in a post points at, when it points at this forum, or 0.
func (f *forum) topicLink(href string) int64 {
	u, err := url.Parse(strings.TrimSpace(href))
	if err != nil {
		return 0
	}
	if u.Host != "" && !strings.EqualFold(u.Host, f.base.Host) {
		return 0
	}
	if u.Scheme != "" && u.Scheme != "http" && u.Scheme != "https" {
		return 0
	}
	p := u.Path
	if u.Host != "" || strings.HasPrefix(p, f.base.Path+"/") {
		p = strings.TrimPrefix(p, f.base.Path)
	}
	rest, ok := strings.CutPrefix(p, "/t/")
	if !ok {
		return 0
	}
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	// /t/{id}, /t/{id}/{post}, /t/{slug}/{id} and /t/{slug}/{id}/{post}.
	if id, err := strconv.ParseInt(parts[0], 10, 64); err == nil && id > 0 {
		return id
	}
	if len(parts) >= 2 {
		if id, err := strconv.ParseInt(parts[1], 10, 64); err == nil && id > 0 {
			return id
		}
	}
	return 0
}

func (f *forum) build() *pluginsdk.DiscoveryResult {
	result := &pluginsdk.DiscoveryResult{}
	seenEdge := map[string]bool{}
	edge := func(from, to, kind string) {
		if from == "" || to == "" || from == to {
			return
		}
		key := from + "\x00" + to + "\x00" + kind
		if !seenEdge[key] {
			seenEdge[key] = true
			result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: from, Target: to, Type: kind})
		}
	}

	catMRN := map[int64]string{}
	for i := range f.categories {
		if !f.catalogued(&f.categories[i]) {
			continue
		}
		catMRN[f.categories[i].ID] = f.mrn(categoryType, strconv.FormatInt(f.categories[i].ID, 10))
	}
	for i := range f.categories {
		c := &f.categories[i]
		mrn := catMRN[c.ID]
		if mrn == "" {
			continue
		}
		result.Assets = append(result.Assets, f.categoryAsset(c, mrn))
		result.Statistics = append(result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: "topic_count", Value: float64(c.TopicCount)})
		if c.ParentID != 0 {
			edge(catMRN[c.ParentID], mrn, "CONTAINS")
		}
	}

	tagMRN := map[string]string{}
	for _, t := range f.tags {
		name := strings.ToLower(t.name())
		mrn := f.mrn(tagType, name)
		tagMRN[name] = mrn
		metadata := map[string]any{"tag": t.name(), "url": f.link("/tag/" + url.PathEscape(t.name()))}
		description := ""
		if t.Description != nil {
			description = capText(oneLine(*t.Description), maxDescription)
		}
		result.Assets = append(result.Assets, f.asset(tagType, t.name(), mrn, description, metadata["url"].(string), metadata))
	}
	for _, g := range f.tagGroups {
		mrn := f.mrn(tagGroupType, strconv.FormatInt(g.ID, 10))
		metadata := map[string]any{"tag_group_id": g.ID, "one_per_topic": g.OnePerTopic}
		if p := g.parent(); p != "" && !f.hiddenTags[strings.ToLower(p)] {
			metadata["parent_tag"] = p
		}
		result.Assets = append(result.Assets, f.asset(tagGroupType, oneLine(g.Name), mrn, "", "", metadata))
		for _, t := range g.tags() {
			edge(mrn, tagMRN[strings.ToLower(t)], "CONTAINS")
		}
	}

	for _, g := range f.groups {
		mrn := f.mrn(groupType, strings.ToLower(g.Name))
		link := f.link("/g/" + url.PathEscape(g.Name))
		metadata := map[string]any{"group_id": g.ID, "group": g.Name, "url": link}
		if v, ok := groupVisibility[*g.VisibilityLevel]; ok {
			metadata["visibility"] = v
		}
		if g.FullName != nil && strings.TrimSpace(*g.FullName) != "" {
			metadata["full_name"] = oneLine(*g.FullName)
		}
		if m, ok := f.members[g.Name]; ok && len(m) > 0 {
			metadata["members"] = m
		}
		description := ""
		if g.BioCooked != nil {
			description = parseCooked(*g.BioCooked).firstParagraph()
		}
		result.Assets = append(result.Assets, f.asset(groupType, g.Name, mrn, description, link, metadata))
	}

	topicMRN := map[int64]string{}
	for _, t := range f.topics {
		topicMRN[t.ID] = f.mrn(topicType, strconv.FormatInt(t.ID, 10))
	}
	for _, t := range f.topics {
		mrn := topicMRN[t.ID]
		first := t.firstPost()
		var body cooked
		if first != nil {
			body = parseCooked(first.Cooked)
		}
		result.Assets = append(result.Assets, f.topicAsset(t, first, body, mrn))
		edge(catMRN[t.CategoryID], mrn, "CONTAINS")
		for _, name := range t.Tags {
			edge(tagMRN[strings.ToLower(name)], mrn, "CONTAINS")
		}
		if first == nil {
			continue
		}
		if f.config.IncludeLinks {
			for _, href := range body.links() {
				if to := topicMRN[f.topicLink(href)]; to != "" {
					edge(mrn, to, "REFERENCES")
				}
			}
		}
		if f.config.IncludeContent {
			if md := body.markdown(); md != "" {
				result.Documentation = append(result.Documentation, pluginsdk.Documentation{MRN: mrn, Content: capText(md, maxContentBytes), Source: provider})
				result.Statistics = append(result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: openStatistic, Value: 1})
			}
		}
	}
	return result
}

func (f *forum) categoryAsset(c *category, mrn string) pluginsdk.Asset {
	link := f.categoryURL(c)
	metadata := map[string]any{
		"category_id":     c.ID,
		"slug":            c.Slug,
		"read_restricted": c.restricted(),
		"url":             link,
	}
	if p := f.byID[c.ParentID]; c.ParentID != 0 && p != nil {
		metadata["parent"] = oneLine(p.Name)
	}
	description := ""
	if c.DescriptionText != nil {
		description = capText(oneLine(*c.DescriptionText), maxDescription)
	}
	return f.asset(categoryType, oneLine(c.Name), mrn, description, link, metadata)
}

func (f *forum) topicAsset(t *topic, first *topicPost, body cooked, mrn string) pluginsdk.Asset {
	link := f.topicURL(t.ID, t.Slug)
	metadata := map[string]any{
		"topic_id":    t.ID,
		"title":       oneLine(t.Title),
		"category_id": t.CategoryID,
		"wiki":        first != nil && first.Wiki,
		"pinned":      t.pinned(),
		"banner":      t.Archetype == "banner",
		"closed":      t.Closed,
		"archived":    t.Archived,
		"url":         link,
	}
	if c := f.byID[t.CategoryID]; c != nil {
		metadata["category"] = oneLine(c.Name)
	}
	tags := f.shownTags(t.Tags)
	if len(tags) > 0 {
		slices.Sort(tags)
		metadata["tags"] = tags
	}
	if ts, err := time.Parse(time.RFC3339, t.CreatedAt); err == nil {
		metadata["created_at"] = ts.UTC().Format(time.RFC3339)
	}
	description := ""
	if first != nil {
		description = body.firstParagraph()
	}
	return f.asset(topicType, oneLine(t.Title), mrn, description, link, metadata)
}

func (f *forum) asset(assetType, name, mrn, description, link string, metadata map[string]any) pluginsdk.Asset {
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(f.config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
	if description != "" {
		asset.Description = &description
	}
	if link != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Discourse", Icon: "discourse", URL: link}}
	}
	return asset
}
