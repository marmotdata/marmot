package box

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// discovery reads what the config names and turns it into assets, edges and documentation.
//
// Edges: a folder CONTAINS each folder and document in it, and each enterprise metadata template has a DEPENDS_ON edge to every document it is applied to, so a template's lineage shows what changing it would touch. There is one such edge per applied template, never more than the documents catalogued, which max_items bounds. Folders record their applied templates as metadata only, and classifications stay metadata on folders and documents: every classified item would otherwise hang off one of a handful of labels.
type discovery struct {
	config *Config
	client *client
	now    time.Time

	assets  []pluginsdk.Asset
	lineage []pluginsdk.LineageEdge
	docs    []pluginsdk.Documentation

	// templates maps an enterprise template's key to its display name, and templateMRNs to its MRN when the run catalogues it.
	templates    map[string]string
	templateMRNs map[string]string
	// seen holds the folders and files already catalogued, so overlapping folders are read once.
	seen      map[string]bool
	items     int
	truncated bool
}

func newDiscovery(config *Config, c *client) *discovery {
	return &discovery{config: config, client: c, now: time.Now(), templates: map[string]string{}, templateMRNs: map[string]string{}, seen: map[string]bool{}}
}

func (d *discovery) result() *pluginsdk.DiscoveryResult {
	r := &pluginsdk.DiscoveryResult{Assets: d.assets, Lineage: d.lineage, Documentation: d.docs}
	if d.truncated {
		reason := fmt.Sprintf("The run stopped at %d folders and documents, the pipeline's max_items. Raise it to read the rest.", d.config.MaxItems)
		r.NotRead = []pluginsdk.NotRead{{Type: folderType, Reason: reason}, {Type: documentType, Reason: reason}}
	}
	return r
}

func (d *discovery) run(ctx context.Context) error {
	// Template names are needed to name applied metadata, so the templates are read whenever either is wanted.
	if d.config.IncludeTemplates || (d.config.IncludeMetadata && len(d.config.Folders) > 0) {
		if err := d.addTemplates(ctx); err != nil {
			return err
		}
	}
	if d.config.IncludeClassifications {
		if err := d.addClassifications(ctx); err != nil {
			return err
		}
	}
	for _, id := range d.config.Folders {
		if err := d.walk(ctx, id); err != nil {
			return err
		}
	}
	if d.truncated {
		log.Warn().Int("max_items", d.config.MaxItems).Msg("Stopped listing folders and documents at max_items; raise it to catalog the rest")
	}
	return nil
}

func (d *discovery) edge(source, target, kind string) {
	if source != "" && target != "" && source != target {
		d.lineage = append(d.lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: kind})
	}
}

// addTemplates reads the enterprise's metadata templates and, with include_templates, catalogues each but the classification template, with its fields as columns.
func (d *discovery) addTemplates(ctx context.Context) error {
	templates, err := listTemplates(ctx, d.client)
	if err != nil {
		return err
	}
	for i := range templates {
		t := &templates[i]
		if !templateKeyPattern.MatchString(t.TemplateKey) || t.TemplateKey == classificationTemplate {
			continue
		}
		name := oneLine(t.DisplayName)
		if name == "" {
			name = t.TemplateKey
		}
		d.templates[t.TemplateKey] = name
		if !d.config.IncludeTemplates {
			continue
		}
		mrn := d.config.AssetMRN(templateType, provider, t.TemplateKey)
		d.templateMRNs[t.TemplateKey] = mrn
		var columns []map[string]any
		for j := range t.Fields {
			f := &t.Fields[j]
			col := map[string]any{
				"column_name":      f.Key,
				"data_type":        f.Type,
				"ordinal_position": j + 1,
				"is_nullable":      true,
			}
			if dn := oneLine(f.DisplayName); dn != "" && dn != f.Key {
				col["display_name"] = dn
			}
			if desc := oneLine(f.Description); desc != "" {
				col["comment"] = desc
			}
			if opts := f.optionKeys(); len(opts) > 0 {
				col["options"] = opts
			}
			if f.Hidden {
				col["hidden"] = true
			}
			columns = append(columns, col)
		}
		metadata := map[string]any{}
		putIf(metadata, "template_key", t.TemplateKey)
		putIf(metadata, "template_id", t.ID)
		putIf(metadata, "scope", t.Scope)
		putIf(metadata, "hidden", t.Hidden)
		putIf(metadata, "field_count", len(t.Fields))
		asset := d.asset(templateType, mrn, name, "", "", metadata)
		if len(columns) > 0 {
			asset.Schema = map[string]string{"columns": mustString(columns)}
		}
		d.assets = append(d.assets, asset)
	}
	return nil
}

// addClassifications catalogues each security classification label of the enterprise.
func (d *discovery) addClassifications(ctx context.Context) error {
	field, err := classificationOptions(ctx, d.client)
	if err != nil {
		return err
	}
	for _, o := range field.Options {
		key := oneLine(o.Key)
		if o.ID == "" || key == "" {
			continue
		}
		mrn := d.config.AssetMRN(classificationType, provider, o.ID)
		metadata := map[string]any{}
		putIf(metadata, "classification_id", o.ID)
		putIf(metadata, "key", key)
		d.assets = append(d.assets, d.asset(classificationType, mrn, key, o.StaticConfig.Classification.Definition, "", metadata))
	}
	return nil
}

// walk catalogues a configured folder and everything under it, breadth first, down to max_depth levels and up to max_items. A folder that cannot be listed fails the run.
func (d *discovery) walk(ctx context.Context, rootID string) error {
	root, err := getItem(ctx, d.client, "folder", rootID, itemFields)
	if err != nil {
		return err
	}
	if root.ID != rootID {
		return fmt.Errorf("Box answered folder %s with item %q", rootID, root.ID)
	}
	if d.seen["folder/"+rootID] {
		return nil
	}
	d.seen["folder/"+rootID] = true
	rootMRN, err := d.addFolder(ctx, root, root.path())
	if err != nil {
		return err
	}
	type folder struct {
		id, path, mrn string
		depth         int
	}
	queue := []folder{{id: rootID, path: root.path(), mrn: rootMRN}}
	for len(queue) > 0 {
		f := queue[0]
		queue = queue[1:]
		if f.depth >= d.config.MaxDepth {
			continue
		}
		children, err := listMarker[item](ctx, d.client, fmt.Sprintf("/2.0/folders/%s/items?usemarker=true&limit=%d&fields=%s", f.id, pageSize, itemFields))
		if err != nil {
			return fmt.Errorf("listing folder %s (%s): %w", f.id, f.path, err)
		}
		for i := range children {
			child := &children[i]
			if child.Type != "folder" && child.Type != "file" {
				continue
			}
			if child.Type == "file" && !d.config.IncludeFiles {
				continue
			}
			if child.ItemStatus != "" && child.ItemStatus != "active" {
				continue
			}
			if !idPattern.MatchString(child.ID) {
				return fmt.Errorf("Box returned the item ID %q, which is not one", child.ID)
			}
			kind := child.Type
			mrn := d.mrnOf(kind, child.ID)
			if d.seen[kind+"/"+child.ID] {
				// Reached again through an overlapping configured folder: the edge is kept, the item is not read twice.
				d.edge(f.mrn, mrn, "CONTAINS")
				continue
			}
			if d.items >= d.config.MaxItems {
				d.truncated = true
				return nil
			}
			d.items++
			d.seen[kind+"/"+child.ID] = true
			path := f.path + "/" + oneLine(child.Name)
			if kind == "folder" {
				if _, err := d.addFolder(ctx, child, path); err != nil {
					return err
				}
				queue = append(queue, folder{id: child.ID, path: path, mrn: mrn, depth: f.depth + 1})
			} else if err := d.addDocument(ctx, child, path); err != nil {
				return err
			}
			d.edge(f.mrn, mrn, "CONTAINS")
		}
	}
	return nil
}

func (d *discovery) mrnOf(kind, id string) string {
	if kind == "folder" {
		return d.config.AssetMRN(folderType, provider, id)
	}
	return d.config.AssetMRN(documentType, provider, id)
}

// applied reads the enterprise metadata applied to an item, without the classification instance, which the item's classification field already carries. It returns the template names, sorted, and the values by template key.
func (d *discovery) applied(ctx context.Context, kind, id string) ([]string, map[string]map[string]any, error) {
	if !d.config.IncludeMetadata {
		return nil, nil, nil
	}
	list, err := instances(ctx, d.client, kind, id)
	if err != nil {
		return nil, nil, err
	}
	var names []string
	values := map[string]map[string]any{}
	for i := range list {
		in := &list[i]
		if !in.enterprise() || in.Template == classificationTemplate || !templateKeyPattern.MatchString(in.Template) {
			continue
		}
		name := d.templates[in.Template]
		if name == "" {
			name = in.Template
		}
		names = append(names, name)
		values[in.Template] = in.Values
	}
	sort.Strings(names)
	return slices.Compact(names), values, nil
}

func (d *discovery) addFolder(ctx context.Context, it *item, path string) (string, error) {
	mrn := d.mrnOf("folder", it.ID)
	names, _, err := d.applied(ctx, "folder", it.ID)
	if err != nil {
		return "", err
	}
	var groupNames []string
	// The root of an account has no collaborations.
	if d.config.IncludeGroups && it.ID != "0" {
		if groupNames, err = groups(ctx, d.client, it.ID); err != nil {
			return "", err
		}
	}
	url := "https://app.box.com/folder/" + it.ID
	owner := it.owner()
	metadata := map[string]any{}
	putIf(metadata, "folder_id", it.ID)
	putIf(metadata, "path", path)
	putIf(metadata, "owner", owner)
	if owner != "" {
		metadata["owners"] = []string{owner}
	}
	putIf(metadata, "classification", it.classification())
	putIf(metadata, "metadata_templates", names)
	putIf(metadata, "shared_link_access", it.sharedLinkAccess())
	putIf(metadata, "groups", groupNames)
	putIf(metadata, "url", url)
	d.assets = append(d.assets, d.asset(folderType, mrn, oneLine(it.Name), it.Description, url, metadata))
	return mrn, nil
}

func (d *discovery) addDocument(ctx context.Context, it *item, path string) error {
	mrn := d.mrnOf("file", it.ID)
	names, values, err := d.applied(ctx, "file", it.ID)
	if err != nil {
		return err
	}
	ext := strings.ToLower(it.Extension)
	url := "https://app.box.com/file/" + it.ID
	owner := it.owner()
	metadata := map[string]any{}
	putIf(metadata, "file_id", it.ID)
	putIf(metadata, "extension", ext)
	putIf(metadata, "path", path)
	putIf(metadata, "owner", owner)
	if owner != "" {
		metadata["owners"] = []string{owner}
	}
	putIf(metadata, "classification", it.classification())
	putIf(metadata, "metadata_templates", names)
	putIf(metadata, "template_values", values)
	putIf(metadata, "shared_link_access", it.sharedLinkAccess())
	putIf(metadata, "url", url)
	d.assets = append(d.assets, d.asset(documentType, mrn, oneLine(it.Name), it.Description, url, metadata))

	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		d.edge(d.templateMRNs[k], mrn, "DEPENDS_ON")
	}

	if d.config.IncludeText && slices.Contains(d.config.TextExtensions, ext) {
		text, _, err := extractedText(ctx, d.client, it.ID, maxTextBytes)
		if err != nil {
			return err
		}
		if text != "" {
			d.docs = append(d.docs, pluginsdk.Documentation{MRN: mrn, Content: text, Source: provider})
		}
	}
	return nil
}

// asset builds one asset with the pipeline's tags and external links.
func (d *discovery) asset(assetType, mrn, name, description, link string, metadata map[string]any) pluginsdk.Asset {
	if name == "" {
		name = "Untitled"
	}
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(d.config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: d.now,
			Properties: metadata,
			Priority:   1,
		}},
	}
	if desc := oneLine(description); desc != "" {
		asset.Description = &desc
	}
	if strings.HasPrefix(link, "https://") {
		asset.ExternalLinks = append(asset.ExternalLinks, pluginsdk.AssetExternalLink{Name: "Open in Box", Icon: "mdi:open-in-new", URL: link})
	}
	for _, l := range d.config.ExternalLinks {
		asset.ExternalLinks = append(asset.ExternalLinks, pluginsdk.AssetExternalLink{Name: l.Name, Icon: l.Icon, URL: l.URL})
	}
	return asset
}
