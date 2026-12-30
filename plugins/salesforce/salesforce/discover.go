package salesforce

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// maxExcerpt bounds the part of a Knowledge article's body kept as its documentation.
	maxExcerpt = 2000
	// maxDescription bounds a description built from an article's body when it has no summary.
	maxDescription = 500
)

// builder turns what was read into assets and edges.
type builder struct {
	config   *Config
	instance *url.URL
	result   *pluginsdk.DiscoveryResult
	// objects are the catalogued objects by lower-case API name; objectOrder keeps the order read.
	objects     map[string]*objectDescribe
	objectOrder []string
	seen        map[string]bool
	edges       map[string]bool
	// public holds the MRNs of the articles in the public knowledge base.
	public map[string]bool
}

func newBuilder(config *Config, instance *url.URL) *builder {
	return &builder{
		config:   config,
		instance: instance,
		result:   &pluginsdk.DiscoveryResult{},
		objects:  map[string]*objectDescribe{},
		seen:     map[string]bool{},
		edges:    map[string]bool{},
		public:   map[string]bool{},
	}
}

// link is a page of the org's Lightning Experience.
func (b *builder) link(path string) string {
	u := *b.instance
	u.Path = path
	return u.String()
}

// column is one field as the schema view shows it, with the Salesforce values it adds.
type column struct {
	pluginsdk.Column
	Label             string   `json:"label,omitempty"`
	Length            int      `json:"length,omitempty"`
	Formula           string   `json:"formula,omitempty"`
	ExternalID        bool     `json:"external_id,omitempty"`
	Unique            bool     `json:"unique,omitempty"`
	PicklistValues    []string `json:"picklist_values,omitempty"`
	PicklistTruncated bool     `json:"picklist_truncated,omitempty"`
	ReferenceTo       []string `json:"reference_to,omitempty"`
	Relationship      string   `json:"relationship,omitempty"`
}

// textTypes are the field types whose length is a number of characters.
var textTypes = []string{"string", "textarea", "url", "email", "phone", "encryptedstring", "combobox"}

func (b *builder) columns(d *objectDescribe) []column {
	cols := make([]column, 0, len(d.Fields))
	for _, f := range d.Fields {
		col := column{
			Column: pluginsdk.Column{
				Name:        f.Name,
				DataType:    f.Type,
				Nullable:    f.Nillable,
				PrimaryKey:  f.Type == "id",
				ForeignKey:  f.Type == "reference",
				Description: oneLine(str(f.InlineHelpText)),
			},
			Label:      oneLine(f.Label),
			Formula:    strings.TrimSpace(str(f.CalculatedFormula)),
			ExternalID: f.ExternalID,
			Unique:     f.Unique,
		}
		if slices.Contains(textTypes, f.Type) && f.Length > 0 {
			col.Length = f.Length
		}
		for _, v := range f.PicklistValues {
			if !v.Active {
				continue
			}
			if len(col.PicklistValues) == b.config.MaxPicklistValues {
				col.PicklistTruncated = true
				break
			}
			col.PicklistValues = append(col.PicklistValues, v.Value)
		}
		if f.Type == "reference" && len(f.ReferenceTo) > 0 {
			col.ReferenceTo = slices.Clone(f.ReferenceTo)
			col.Relationship = "lookup"
			if f.RelationshipOrder != nil {
				col.Relationship = "master_detail"
			}
		}
		cols = append(cols, col)
	}
	return cols
}

func (b *builder) addObject(d *objectDescribe) {
	key := strings.ToLower(d.Name)
	if b.objects[key] != nil {
		return
	}
	b.objects[key] = d
	b.objectOrder = append(b.objectOrder, key)

	link := b.link("/lightning/setup/ObjectManager/" + d.Name + "/Details/view")
	metadata := map[string]any{"object_name": d.Name, "custom": d.Custom, "url": link}
	putIf(metadata, "label", oneLine(d.Label))
	putIf(metadata, "label_plural", oneLine(d.LabelPlural))
	putIf(metadata, "key_prefix", str(d.KeyPrefix))
	if b.config.IncludeRecordTypes {
		var types []string
		for _, rt := range d.RecordTypeInfos {
			if rt.Active && !rt.Master && rt.DeveloperName != "" {
				types = append(types, rt.DeveloperName)
			}
		}
		if len(types) > 0 {
			metadata["record_types"] = types
		}
	}
	if asset := b.add(objectType, d.Name, b.config.objectMRN(d.Name), "", link, metadata); asset != nil {
		_ = pluginsdk.SetColumns(asset, b.columns(d))
	}
}

// linkRelationships records each lookup and master-detail field between two catalogued objects as an edge from the object pointed to, which is depended on, to the object holding the field. A field pointing at an object outside the run, such as User, is left out rather than sent as a dangling edge.
func (b *builder) linkRelationships() {
	for _, key := range b.objectOrder {
		d := b.objects[key]
		for _, f := range d.Fields {
			if f.Type != "reference" {
				continue
			}
			for _, target := range f.ReferenceTo {
				parent, ok := b.objects[strings.ToLower(target)]
				if !ok || parent == d {
					continue
				}
				b.edge(b.config.objectMRN(parent.Name), b.config.objectMRN(d.Name), "DEPENDS_ON")
			}
		}
	}
}

// articleRecord is one row of the Knowledge query.
// publicField says whether an article is in the public knowledge base, which anyone can read. Field-level security may hide it.
const publicField = "IsVisibleInPkb"

type articleRecord struct {
	ID                 string  `json:"Id"`
	KnowledgeArticleID string  `json:"KnowledgeArticleId"`
	ArticleNumber      string  `json:"ArticleNumber"`
	Title              string  `json:"Title"`
	Summary            *string `json:"Summary"`
	Public             bool    `json:"IsVisibleInPkb"`
	URLName            string  `json:"UrlName"`
	Owner              *struct {
		Name string `json:"Name"`
	} `json:"Owner"`
	Categories *struct {
		Records []struct {
			DataCategoryGroupName string `json:"DataCategoryGroupName"`
			DataCategoryName      string `json:"DataCategoryName"`
		} `json:"records"`
	} `json:"DataCategorySelections"`
}

// bodyField picks the field an article's body is read from: the configured one, else the object's first custom rich text field, else none.
func bodyField(c *Config, d *objectDescribe) (string, error) {
	if c.KnowledgeBodyField != "" {
		f := d.field(c.KnowledgeBodyField)
		if f == nil {
			return "", fmt.Errorf("knowledge_body_field: %s has no field %s", d.Name, c.KnowledgeBodyField)
		}
		return f.Name, nil
	}
	for _, f := range d.Fields {
		if f.Custom && f.Type == "textarea" && f.ExtraTypeInfo == "richtextarea" {
			return f.Name, nil
		}
	}
	return "", nil
}

// readKnowledge catalogues the latest published version of each article in the configured language. An org without the article object fails the run, since the config asked for articles.
func (b *builder) readKnowledge(ctx context.Context, c *client, global []globalObject) error {
	object := b.config.KnowledgeObject
	if !slices.ContainsFunc(global, func(o globalObject) bool { return strings.EqualFold(o.Name, object) }) {
		return fmt.Errorf("the org has no %s object: turn on Lightning Knowledge, set knowledge_object, or turn off include_knowledge", object)
	}
	d, err := c.describe(ctx, object)
	if err != nil {
		return err
	}
	body, err := bodyField(b.config, d)
	if err != nil {
		return err
	}
	fields := []string{"Id", "KnowledgeArticleId", "ArticleNumber", "Title", "Summary", "UrlName", "Owner.Name"}
	if body != "" {
		fields = append(fields, body)
	}
	if d.field(publicField) != nil {
		fields = append(fields, publicField)
	}
	soql := "SELECT " + strings.Join(fields, ", ") +
		", (SELECT DataCategoryGroupName, DataCategoryName FROM DataCategorySelections ORDER BY DataCategoryGroupName, DataCategoryName)" +
		" FROM " + d.Name + " WHERE PublishStatus = 'Online' AND IsLatestVersion = true"
	if b.config.KnowledgeLanguage != "" {
		soql += " AND Language = " + soqlString(b.config.KnowledgeLanguage)
	}
	soql += " ORDER BY KnowledgeArticleId"
	records, err := queryAll[json.RawMessage](ctx, c, soql)
	if err != nil {
		return err
	}
	for _, raw := range records {
		var r articleRecord
		if err := json.Unmarshal(raw, &r); err != nil {
			return fmt.Errorf("decoding an article: %w", err)
		}
		text := ""
		if body != "" {
			var fields map[string]any
			if err := json.Unmarshal(raw, &fields); err != nil {
				return fmt.Errorf("decoding an article: %w", err)
			}
			text, _ = fields[body].(string)
		}
		b.addArticle(d.Name, r, text)
	}
	return nil
}

func (b *builder) addArticle(object string, r articleRecord, body string) {
	if !idPattern.MatchString(r.KnowledgeArticleID) || !idPattern.MatchString(r.ID) {
		return
	}
	link := b.link("/lightning/r/" + object + "/" + r.ID + "/view")
	metadata := map[string]any{"article_id": r.KnowledgeArticleID, "url": link}
	putIf(metadata, "article_number", oneLine(r.ArticleNumber))
	putIf(metadata, "url_name", oneLine(r.URLName))
	if r.Owner != nil {
		putIf(metadata, "owner", oneLine(r.Owner.Name))
	}
	if r.Categories != nil {
		var cats []string
		for _, s := range r.Categories.Records {
			if s.DataCategoryGroupName != "" && s.DataCategoryName != "" {
				cats = append(cats, oneLine(s.DataCategoryGroupName)+":"+oneLine(s.DataCategoryName))
			}
		}
		if len(cats) > 0 {
			metadata["data_categories"] = cats
		}
	}
	name := oneLine(r.Title)
	if name == "" {
		name = firstNonEmpty(oneLine(r.ArticleNumber), r.KnowledgeArticleID)
	}
	text := plainText(body)
	description := oneLine(str(r.Summary))
	if description == "" && (r.Public || b.config.IncludeLimited) {
		description = excerpt(text, maxDescription)
	}
	mrn := b.config.articleMRN(r.KnowledgeArticleID)
	b.public[mrn] = r.Public
	if b.add(documentType, name, mrn, description, link, metadata) != nil && text != "" {
		b.result.Documentation = append(b.result.Documentation, pluginsdk.Documentation{MRN: mrn, Content: excerpt(text, maxExcerpt), Source: provider})
	}
}

type reportRecord struct {
	ID            string  `json:"Id"`
	Name          string  `json:"Name"`
	DeveloperName string  `json:"DeveloperName"`
	FolderName    *string `json:"FolderName"`
	Format        string  `json:"Format"`
	Description   *string `json:"Description"`
}

type dashboardRecord struct {
	ID            string  `json:"Id"`
	Title         string  `json:"Title"`
	DeveloperName string  `json:"DeveloperName"`
	FolderName    *string `json:"FolderName"`
	Description   *string `json:"Description"`
}

type reportDescribe struct {
	ReportMetadata struct {
		ReportType struct {
			Type  string `json:"type"`
			Label string `json:"label"`
		} `json:"reportType"`
	} `json:"reportMetadata"`
}

type dashboardDescribe struct {
	Components []struct {
		ReportID *string `json:"reportId"`
	} `json:"components"`
}

// readReports catalogues reports, with the objects their report type reads, and dashboards, with the reports their components show. Each describe is one Analytics API request.
func (b *builder) readReports(ctx context.Context, c *client) error {
	reports, err := queryAll[reportRecord](ctx, c, "SELECT Id, Name, DeveloperName, FolderName, Format, Description FROM Report ORDER BY Id")
	if err != nil {
		return err
	}
	// catalogued maps a report's 18-character ID, and its 15-character form, to its MRN, since a dashboard component may name either.
	catalogued := map[string]string{}
	for _, r := range reports {
		if !idPattern.MatchString(r.ID) {
			continue
		}
		var desc reportDescribe
		if err := c.get(ctx, c.dataPath("/analytics/reports/"+r.ID+"/describe"), nil, &desc); err != nil {
			return fmt.Errorf("describing report %s: %w", r.ID, err)
		}
		link := b.link("/lightning/r/Report/" + r.ID + "/view")
		metadata := map[string]any{"report_id": r.ID, "url": link}
		putIf(metadata, "developer_name", r.DeveloperName)
		putIf(metadata, "folder", oneLine(str(r.FolderName)))
		putIf(metadata, "format", r.Format)
		rt := desc.ReportMetadata.ReportType
		putIf(metadata, "report_type", rt.Type)
		putIf(metadata, "report_type_label", oneLine(rt.Label))
		mrn := b.config.reportMRN(r.ID)
		b.add(reportType, firstNonEmpty(oneLine(r.Name), r.DeveloperName, r.ID), mrn, str(r.Description), link, metadata)
		catalogued[r.ID], catalogued[r.ID[:15]] = mrn, mrn
		for _, o := range reportTypeObjects(rt.Type) {
			if d, ok := b.objects[strings.ToLower(o)]; ok {
				b.edge(b.config.objectMRN(d.Name), mrn, "FEEDS")
			}
		}
	}

	dashboards, err := queryAll[dashboardRecord](ctx, c, "SELECT Id, Title, DeveloperName, FolderName, Description FROM Dashboard ORDER BY Id")
	if err != nil {
		return err
	}
	for _, d := range dashboards {
		if !idPattern.MatchString(d.ID) {
			continue
		}
		var desc dashboardDescribe
		if err := c.get(ctx, c.dataPath("/analytics/dashboards/"+d.ID+"/describe"), nil, &desc); err != nil {
			return fmt.Errorf("describing dashboard %s: %w", d.ID, err)
		}
		link := b.link("/lightning/r/Dashboard/" + d.ID + "/view")
		metadata := map[string]any{"dashboard_id": d.ID, "url": link}
		putIf(metadata, "developer_name", d.DeveloperName)
		putIf(metadata, "folder", oneLine(str(d.FolderName)))
		mrn := b.config.dashboardMRN(d.ID)
		b.add(dashboardType, firstNonEmpty(oneLine(d.Title), d.DeveloperName, d.ID), mrn, str(d.Description), link, metadata)
		for _, comp := range desc.Components {
			if report, ok := catalogued[str(comp.ReportID)]; ok {
				b.edge(report, mrn, "FEEDS")
			}
		}
	}
	return nil
}

var (
	dropElements = regexp.MustCompile(`(?is)<(script|style)\b.*?</(script|style)\s*>`)
	tags         = regexp.MustCompile(`(?s)<[^>]*>`)
)

// plainText turns rich text into plain text on one line.
func plainText(body string) string {
	text := dropElements.ReplaceAllString(body, " ")
	text = tags.ReplaceAllString(text, " ")
	return oneLine(html.UnescapeString(text))
}

// excerpt caps text at n bytes on a word boundary.
func excerpt(text string, n int) string {
	if len(text) <= n {
		return text
	}
	cut := capText(text, n)
	if i := strings.LastIndex(cut, " "); i > n/2 {
		cut = cut[:i]
	}
	return cut + "…"
}

func (b *builder) edge(source, target, kind string) {
	key := source + " " + kind + " " + target
	if source == target || b.edges[key] {
		return
	}
	b.edges[key] = true
	b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: kind})
}

// add appends an asset, once per MRN, and returns it, or nil when the MRN was already added.
func (b *builder) add(assetType, name, mrn, description, link string, metadata map[string]any) *pluginsdk.Asset {
	if b.seen[mrn] {
		return nil
	}
	b.seen[mrn] = true
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(b.config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
		ExternalLinks: []pluginsdk.AssetExternalLink{{Name: "Salesforce", Icon: "salesforce", URL: link}},
	}
	if d := oneLine(description); d != "" {
		asset.Description = &d
	}
	b.result.Assets = append(b.result.Assets, asset)
	return &b.result.Assets[len(b.result.Assets)-1]
}

func putIf(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
