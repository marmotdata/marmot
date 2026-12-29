package discourse

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

// The shapes below decode only the fields the plugin uses, from the answers documented in Discourse's OpenAPI description (https://docs.discourse.org). Anything else a response carries, such as email addresses, is never decoded, so it cannot leave the plugin.

type category struct {
	ID              int64   `json:"id"`
	Name            string  `json:"name"`
	Slug            string  `json:"slug"`
	DescriptionText *string `json:"description_text"`
	ParentID        int64   `json:"parent_category_id"`
	ReadRestricted  *bool   `json:"read_restricted"`
	TopicCount      int64   `json:"topic_count"`
	TopicURL        *string `json:"topic_url"`
}

// restricted reports whether only some groups may read the category, which is so unless Discourse says that it isn't.
func (c *category) restricted() bool { return c.ReadRestricted == nil || *c.ReadRestricted }

// definitionTopic is the ID of the category's "About the category" topic, whose first post is the category's description, or 0.
func (c *category) definitionTopic() int64 {
	if c.TopicURL == nil {
		return 0
	}
	parts := strings.Split(strings.Trim(*c.TopicURL, "/"), "/")
	id, _ := strconv.ParseInt(parts[len(parts)-1], 10, 64)
	return id
}

type siteInfo struct {
	WhisperGroups []string   `json:"whispers_allowed_groups_names"`
	Categories    []category `json:"categories"`
}

// tagNames reads a topic's tags, which Discourse sends as names in older releases and as objects with a name in newer ones.
type tagNames []string

func (t *tagNames) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		*t = nil
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return err
	}
	out := make(tagNames, 0, len(items))
	for _, item := range items {
		var s string
		if json.Unmarshal(item, &s) == nil {
			out = append(out, s)
			continue
		}
		var o struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(item, &o); err != nil {
			return err
		}
		out = append(out, o.Name)
	}
	*t = out
	return nil
}

type tag struct {
	Name        string  `json:"name"`
	Text        string  `json:"text"`
	Description *string `json:"description"`
	PMOnly      bool    `json:"pm_only"`
}

func (t tag) name() string {
	if t.Name != "" {
		return t.Name
	}
	return t.Text
}

type tagList struct {
	Tags []tag `json:"tags"`
}

type tagGroup struct {
	ID          int64    `json:"id"`
	Name        string   `json:"name"`
	Tags        tagNames `json:"tags"`
	TagNames    []string `json:"tag_names"`
	ParentTag   tagNames `json:"parent_tag"`
	ParentName  string   `json:"parent_tag_name"`
	OnePerTopic bool     `json:"one_per_topic"`
	// Permissions is what each group may do with the tags, by group ID, where 0 stands for everyone. Older releases name that group.
	Permissions map[string]int `json:"permissions"`
}

// open reports whether everyone on the forum may see the group's tags.
func (g tagGroup) open() bool { return g.Permissions["0"] > 0 || g.Permissions["everyone"] > 0 }

func (g tagGroup) tags() []string {
	if len(g.Tags) > 0 {
		return g.Tags
	}
	return g.TagNames
}

func (g tagGroup) parent() string {
	if len(g.ParentTag) > 0 {
		return g.ParentTag[0]
	}
	return g.ParentName
}

type group struct {
	ID              int64   `json:"id"`
	Automatic       bool    `json:"automatic"`
	Name            string  `json:"name"`
	FullName        *string `json:"full_name"`
	VisibilityLevel *int    `json:"visibility_level"`
	MembersLevel    *int    `json:"members_visibility_level"`
	BioCooked       *string `json:"bio_cooked"`
	CanSeeMembers   bool    `json:"can_see_members"`
}

// open reports whether a level of who may see something is everyone or everyone signed in.
func open(level *int) bool { return level != nil && *level <= 1 }

type groupPage struct {
	Groups    []group `json:"groups"`
	TotalRows int     `json:"total_rows_groups"`
}

type member struct {
	Username string  `json:"username"`
	Name     *string `json:"name"`
}

// displayName is the member's full name, or their username when they have set none.
func (m member) displayName() string {
	if m.Name != nil && strings.TrimSpace(*m.Name) != "" {
		return oneLine(*m.Name)
	}
	return oneLine(m.Username)
}

type memberPage struct {
	Members []member `json:"members"`
	Meta    struct {
		Total int `json:"total"`
	} `json:"meta"`
}

// topicSummary is a topic as topic lists and search results give it.
type topicSummary struct {
	ID             int64    `json:"id"`
	Title          string   `json:"title"`
	Slug           string   `json:"slug"`
	CategoryID     int64    `json:"category_id"`
	Archetype      string   `json:"archetype"`
	Pinned         bool     `json:"pinned"`
	PinnedGlobally bool     `json:"pinned_globally"`
	Visible        bool     `json:"visible"`
	Closed         bool     `json:"closed"`
	Archived       bool     `json:"archived"`
	CreatedAt      string   `json:"created_at"`
	Tags           tagNames `json:"tags"`
	Posters        []struct {
		UserID      int64  `json:"user_id"`
		Description string `json:"description"`
	} `json:"posters"`
}

type topicList struct {
	Users []struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
	} `json:"users"`
	TopicList struct {
		Topics        []topicSummary `json:"topics"`
		MoreTopicsURL string         `json:"more_topics_url"`
	} `json:"topic_list"`
}

type searchPost struct {
	ID         int64  `json:"id"`
	TopicID    int64  `json:"topic_id"`
	PostNumber int    `json:"post_number"`
	Blurb      string `json:"blurb"`
}

type searchResult struct {
	Posts   []searchPost   `json:"posts"`
	Topics  []topicSummary `json:"topics"`
	Grouped struct {
		MoreFullPageResults any `json:"more_full_page_results"`
	} `json:"grouped_search_result"`
}

// more says whether another page of results follows.
func (r *searchResult) more() bool {
	switch v := r.Grouped.MoreFullPageResults.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	}
	return true
}

// topicPost is a post in a topic's post stream. Only the first post is ever kept.
type topicPost struct {
	ID         int64  `json:"id"`
	PostNumber int    `json:"post_number"`
	Cooked     string `json:"cooked"`
	Wiki       bool   `json:"wiki"`
}

// topic is a single topic as /t/{id}.json gives it.
type topic struct {
	ID                int64    `json:"id"`
	Title             string   `json:"title"`
	Slug              string   `json:"slug"`
	CategoryID        int64    `json:"category_id"`
	Archetype         string   `json:"archetype"`
	Visible           bool     `json:"visible"`
	Closed            bool     `json:"closed"`
	Archived          bool     `json:"archived"`
	PinnedGlobally    bool     `json:"pinned_globally"`
	PinnedAt          *string  `json:"pinned_at"`
	CreatedAt         string   `json:"created_at"`
	HighestPostNumber int      `json:"highest_post_number"`
	Tags              tagNames `json:"tags"`
	PostStream        struct {
		Posts []topicPost `json:"posts"`
	} `json:"post_stream"`
}

func (t *topic) firstPost() *topicPost {
	for i := range t.PostStream.Posts {
		if t.PostStream.Posts[i].PostNumber == 1 {
			return &t.PostStream.Posts[i]
		}
	}
	return nil
}

func (t *topic) pinned() bool { return t.PinnedGlobally || t.PinnedAt != nil && *t.PinnedAt != "" }

// public says whether the topic is an ordinary listed topic: never a private message, and never unlisted.
func (t *topic) public() bool {
	return (t.Archetype == "regular" || t.Archetype == "banner") && t.Visible
}

type banner struct {
	Key any `json:"key"`
}

// topicID is the banner topic's ID, or 0 when the site has no banner.
func (b banner) topicID() int64 {
	switch v := b.Key.(type) {
	case float64:
		return int64(v)
	case string:
		id, _ := strconv.ParseInt(v, 10, 64)
		return id
	}
	return 0
}
