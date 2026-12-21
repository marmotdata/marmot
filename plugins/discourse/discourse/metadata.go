package discourse

// Asset types.
const (
	categoryType = "Category"
	tagType      = "Tag"
	tagGroupType = "Tag Group"
	groupType    = "Group"
	topicType    = "Topic"
)

// CategoryFields represents Discourse category metadata fields
// +marmot:metadata
type CategoryFields struct {
	CategoryID     int64  `json:"category_id" metadata:"category_id" description:"Discourse category ID, which stays the same when the category is renamed"`
	Slug           string `json:"slug" metadata:"slug" description:"The category's slug, as it appears in its address"`
	Parent         string `json:"parent" metadata:"parent" description:"Name of the parent category, for a subcategory"`
	ReadRestricted bool   `json:"read_restricted" metadata:"read_restricted" description:"Whether only some groups may read the category"`
	URL            string `json:"url" metadata:"url" description:"Link to the category"`
}

// TagFields represents Discourse tag metadata fields
// +marmot:metadata
type TagFields struct {
	Tag string `json:"tag" metadata:"tag" description:"The tag's name"`
	URL string `json:"url" metadata:"url" description:"Link to the tag's topic list"`
}

// TagGroupFields represents Discourse tag group metadata fields
// +marmot:metadata
type TagGroupFields struct {
	TagGroupID  int64  `json:"tag_group_id" metadata:"tag_group_id" description:"Discourse tag group ID"`
	ParentTag   string `json:"parent_tag" metadata:"parent_tag" description:"The tag a topic must have before it can take the group's tags, when the group has one"`
	OnePerTopic bool   `json:"one_per_topic" metadata:"one_per_topic" description:"Whether a topic may take only one of the group's tags"`
}

// GroupFields represents Discourse group metadata fields
// +marmot:metadata
type GroupFields struct {
	GroupID    int64    `json:"group_id" metadata:"group_id" description:"Discourse group ID"`
	Group      string   `json:"group" metadata:"group" description:"The group's name, as used in @-mentions"`
	FullName   string   `json:"full_name" metadata:"full_name" description:"The group's full name, when it has one"`
	Visibility string   `json:"visibility" metadata:"visibility" description:"Who may see the group: public, logged_on_users, members, staff or owners"`
	Members    []string `json:"members" metadata:"members" description:"Display names of the group's members, when member listing is on, up to the configured limit"`
	URL        string   `json:"url" metadata:"url" description:"Link to the group's page"`
}

// TopicFields represents Discourse topic metadata fields
// +marmot:metadata
type TopicFields struct {
	TopicID    int64    `json:"topic_id" metadata:"topic_id" description:"Discourse topic ID, which stays the same when the topic is renamed or moved"`
	Title      string   `json:"title" metadata:"title" description:"The topic's title"`
	Category   string   `json:"category" metadata:"category" description:"Name of the category holding the topic"`
	CategoryID int64    `json:"category_id" metadata:"category_id" description:"ID of the category holding the topic"`
	Tags       []string `json:"tags" metadata:"tags" description:"The topic's tags"`
	Wiki       bool     `json:"wiki" metadata:"wiki" description:"Whether the topic's first post is a wiki post anyone allowed may edit"`
	Pinned     bool     `json:"pinned" metadata:"pinned" description:"Whether the topic is pinned in its category or site-wide"`
	Banner     bool     `json:"banner" metadata:"banner" description:"Whether the topic is the site's banner"`
	Closed     bool     `json:"closed" metadata:"closed" description:"Whether the topic is closed to new replies"`
	Archived   bool     `json:"archived" metadata:"archived" description:"Whether the topic is archived"`
	CreatedAt  string   `json:"created_at" metadata:"created_at" description:"When the topic was created"`
	URL        string   `json:"url" metadata:"url" description:"Link to the topic"`
}
