package box

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
)

// The types below decode only the fields the plugin uses. Box answers with more, such as an owner's login, a shared link's URL or a file's comment count, and those are never decoded, so they cannot reach the catalog. The requests also name their fields, so Box leaves most of them out to begin with.

// classificationTemplate is the key of the enterprise template that holds security classifications. Box gives it the same key in every enterprise.
const classificationTemplate = "securityClassification-6VMVochwUWo"

// classificationField is the template's only field, holding the label's key.
const classificationField = "Box__Security__Classification__Key"

// itemFields are the fields a folder listing and a folder read ask for. owned_by is decoded for its name alone, and shared_link for its access level alone.
const itemFields = "id,type,name,etag,description,extension,owned_by,classification,shared_link,item_status,path_collection"

// fileFields are the fields the tools and triggers read of one file: where it is and its label.
const fileFields = "id,type,name,etag,item_status,path_collection,parent,classification"

// user is a Box user as it appears inside another object: only the display name is kept.
type user struct {
	Name string `json:"name"`
}

type sharedLink struct {
	Access string `json:"access"`
}

type itemClassification struct {
	Name string `json:"name"`
}

type folderMini struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type pathCollection struct {
	Entries []folderMini `json:"entries"`
}

// item is a folder or file from a listing or a read.
type item struct {
	ID             string              `json:"id"`
	Type           string              `json:"type"`
	Name           string              `json:"name"`
	ETag           string              `json:"etag"`
	Description    string              `json:"description"`
	Extension      string              `json:"extension"`
	ItemStatus     string              `json:"item_status"`
	OwnedBy        *user               `json:"owned_by"`
	Classification *itemClassification `json:"classification"`
	SharedLink     *sharedLink         `json:"shared_link"`
	PathCollection *pathCollection     `json:"path_collection"`
	Parent         *folderMini         `json:"parent"`
}

func (i *item) owner() string {
	if i.OwnedBy == nil {
		return ""
	}
	return oneLine(i.OwnedBy.Name)
}

func (i *item) classification() string {
	if i.Classification == nil {
		return ""
	}
	return oneLine(i.Classification.Name)
}

func (i *item) sharedLinkAccess() string {
	if i.SharedLink == nil {
		return ""
	}
	switch i.SharedLink.Access {
	case "open", "company", "collaborators":
		return i.SharedLink.Access
	}
	return ""
}

// ancestors are the IDs of the folders above an item, outermost first, then its parent when Box gave only that.
func (i *item) ancestors() []string {
	var ids []string
	if i.PathCollection != nil {
		for _, e := range i.PathCollection.Entries {
			ids = append(ids, e.ID)
		}
	}
	if i.Parent != nil && i.Parent.ID != "" {
		ids = append(ids, i.Parent.ID)
	}
	return ids
}

// path is where an item sits, from its path collection and name, such as /All Files/Finance/Q4.
func (i *item) path() string {
	var parts []string
	if i.PathCollection != nil {
		for _, e := range i.PathCollection.Entries {
			parts = append(parts, oneLine(e.Name))
		}
	}
	parts = append(parts, oneLine(i.Name))
	return "/" + strings.Join(parts, "/")
}

// template is an enterprise metadata template.
type template struct {
	ID          string          `json:"id"`
	Scope       string          `json:"scope"`
	TemplateKey string          `json:"templateKey"`
	DisplayName string          `json:"displayName"`
	Hidden      bool            `json:"hidden"`
	Fields      []templateField `json:"fields"`
}

type templateField struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	Key         string `json:"key"`
	DisplayName string `json:"displayName"`
	Description string `json:"description"`
	Hidden      bool   `json:"hidden"`
	Options     []struct {
		ID           string `json:"id"`
		Key          string `json:"key"`
		StaticConfig struct {
			Classification struct {
				Definition string `json:"classificationDefinition"`
			} `json:"classification"`
		} `json:"staticConfig"`
	} `json:"options"`
}

func (f *templateField) optionKeys() []string {
	keys := make([]string, 0, len(f.Options))
	for _, o := range f.Options {
		keys = append(keys, o.Key)
	}
	return keys
}

// instance is a metadata instance applied to a file or folder: the template it comes from, its version and its values. Box writes the bookkeeping under keys starting with $ and the values under the template's field keys.
type instance struct {
	Template string
	Scope    string
	Version  int64
	Values   map[string]any
}

func (in *instance) UnmarshalJSON(raw []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	in.Values = map[string]any{}
	for k, v := range m {
		switch k {
		case "$template":
			_ = json.Unmarshal(v, &in.Template)
		case "$scope":
			_ = json.Unmarshal(v, &in.Scope)
		case "$version":
			_ = json.Unmarshal(v, &in.Version)
		default:
			if strings.HasPrefix(k, "$") {
				continue
			}
			var val any
			if err := json.Unmarshal(v, &val); err != nil {
				return err
			}
			in.Values[k] = val
		}
	}
	return nil
}

// enterprise reports whether the instance comes from an enterprise template, as opposed to Box's global properties or skills.
func (in *instance) enterprise() bool {
	return strings.HasPrefix(in.Scope, "enterprise")
}

func getItem(ctx context.Context, c *client, kind, id, fields string) (*item, error) {
	var it item
	if err := c.do(ctx, http.MethodGet, "/2.0/"+kind+"s/"+id+"?fields="+fields, nil, &it); err != nil {
		return nil, fmt.Errorf("reading %s %s: %w", kind, id, err)
	}
	return &it, nil
}

// listTemplates reads the enterprise's metadata templates.
func listTemplates(ctx context.Context, c *client) ([]template, error) {
	ts, err := listMarker[template](ctx, c, fmt.Sprintf("/2.0/metadata_templates/enterprise?limit=%d", pageSize))
	if err != nil {
		return nil, fmt.Errorf("listing the enterprise's metadata templates: %w", err)
	}
	return ts, nil
}

// getTemplate reads one enterprise template's schema.
func getTemplate(ctx context.Context, c *client, key string) (*template, error) {
	var t template
	if err := c.do(ctx, http.MethodGet, "/2.0/metadata_templates/enterprise/"+key+"/schema", nil, &t); err != nil {
		return nil, fmt.Errorf("reading metadata template %s: %w", key, err)
	}
	return &t, nil
}

// classificationOptions reads the enterprise's classification labels. An enterprise that never set up classification has no template, which Box answers with 404: it has no labels.
func classificationOptions(ctx context.Context, c *client) (*templateField, error) {
	t, err := getTemplate(ctx, c, classificationTemplate)
	if err != nil {
		if statusOf(err) == http.StatusNotFound {
			return &templateField{}, nil
		}
		return nil, err
	}
	for i := range t.Fields {
		if t.Fields[i].Key == classificationField {
			return &t.Fields[i], nil
		}
	}
	return &templateField{}, nil
}

// instances reads the metadata applied to a file or folder.
func instances(ctx context.Context, c *client, kind, id string) ([]instance, error) {
	var out struct {
		Entries []instance `json:"entries"`
	}
	if err := c.do(ctx, http.MethodGet, "/2.0/"+kind+"s/"+id+"/metadata", nil, &out); err != nil {
		return nil, fmt.Errorf("reading the metadata of %s %s: %w", kind, id, err)
	}
	return out.Entries, nil
}

// getInstance reads one enterprise template's instance on a file, or nil when the file has none.
func getInstance(ctx context.Context, c *client, fileID, key string) (*instance, error) {
	var in instance
	if err := c.do(ctx, http.MethodGet, "/2.0/files/"+fileID+"/metadata/enterprise/"+key, nil, &in); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, nil
		}
		return nil, fmt.Errorf("reading the %s metadata of file %s: %w", key, fileID, err)
	}
	return &in, nil
}

// collaboration is one collaboration on a folder. Only a group's name is decoded: a user's name and login are never read into the plugin.
type collaboration struct {
	AccessibleBy struct {
		Type string `json:"type"`
	} `json:"accessible_by"`
	Status string `json:"status"`
}

// groups reads the names of the groups that collaborate on a folder.
func groups(ctx context.Context, c *client, folderID string) ([]string, error) {
	var out struct {
		Entries []json.RawMessage `json:"entries"`
	}
	if err := c.do(ctx, http.MethodGet, "/2.0/folders/"+folderID+"/collaborations?fields=accessible_by,status", nil, &out); err != nil {
		return nil, fmt.Errorf("reading the collaborations of folder %s: %w", folderID, err)
	}
	seen := map[string]bool{}
	var names []string
	for _, raw := range out.Entries {
		var col collaboration
		if err := json.Unmarshal(raw, &col); err != nil {
			return nil, fmt.Errorf("reading the collaborations of folder %s: %w", folderID, err)
		}
		if col.AccessibleBy.Type != "group" || (col.Status != "" && col.Status != "accepted") {
			continue
		}
		// Decoded only now that it is known to be a group.
		var g struct {
			AccessibleBy struct {
				Name string `json:"name"`
			} `json:"accessible_by"`
		}
		_ = json.Unmarshal(raw, &g)
		if name := oneLine(g.AccessibleBy.Name); name != "" && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names, nil
}
