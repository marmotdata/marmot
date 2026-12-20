package dremio

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// entity is a catalog object as GET /catalog/{id} returns it: a source, space, home, folder or dataset. Fields that only some kinds carry are empty for the others.
type entity struct {
	EntityType     string         `json:"entityType"`
	ID             string         `json:"id"`
	Name           string         `json:"name"`
	Path           []string       `json:"path"`
	Tag            string         `json:"tag"`
	Type           string         `json:"type"`
	CreatedAt      string         `json:"createdAt"`
	Config         map[string]any `json:"config"`
	Children       []child        `json:"children"`
	NextPageToken  string         `json:"nextPageToken"`
	Fields         []field        `json:"fields"`
	SQL            string         `json:"sql"`
	SQLContext     []string       `json:"sqlContext"`
	DatasetVersion string         `json:"datasetVersion"`
	Format         *struct {
		Type string `json:"type"`
	} `json:"format"`
	AccelerationRefreshPolicy map[string]any `json:"accelerationRefreshPolicy"`
	Owner                     *struct {
		OwnerID   string `json:"ownerId"`
		OwnerType string `json:"ownerType"`
	} `json:"owner"`
}

// fullPath is the entity's path; sources and spaces carry only a name.
func (e *entity) fullPath() []string {
	if len(e.Path) > 0 {
		return e.Path
	}
	if e.Name != "" {
		return []string{e.Name}
	}
	return nil
}

// child is an entry in a container's children.
type child struct {
	ID            string   `json:"id"`
	Path          []string `json:"path"`
	Type          string   `json:"type"`
	ContainerType string   `json:"containerType"`
	DatasetType   string   `json:"datasetType"`
}

type field struct {
	Name          string    `json:"name"`
	Type          fieldType `json:"type"`
	IsPartitioned bool      `json:"isPartitioned"`
	IsSorted      bool      `json:"isSorted"`
}

type fieldType struct {
	Name      string  `json:"name"`
	Precision *int    `json:"precision"`
	Scale     *int    `json:"scale"`
	SubSchema []field `json:"subSchema"`
}

// String renders a type as Dremio writes it in SQL, such as DECIMAL(10, 2), LIST<VARCHAR> or STRUCT<a: INTEGER>.
func (t fieldType) String() string {
	switch {
	case t.Name == "DECIMAL" && t.Precision != nil && t.Scale != nil:
		return fmt.Sprintf("DECIMAL(%d, %d)", *t.Precision, *t.Scale)
	case t.Name == "LIST" && len(t.SubSchema) == 1:
		return "LIST<" + t.SubSchema[0].Type.String() + ">"
	case (t.Name == "STRUCT" || t.Name == "MAP") && len(t.SubSchema) > 0:
		parts := make([]string, len(t.SubSchema))
		for i, f := range t.SubSchema {
			parts[i] = f.Name + ": " + f.Type.String()
		}
		return t.Name + "<" + strings.Join(parts, ", ") + ">"
	}
	return t.Name
}

// listRoots returns the top-level containers: sources, spaces and home spaces.
func (c *client) listRoots(ctx context.Context) ([]child, error) {
	var out struct {
		Data []child `json:"data"`
	}
	if err := c.get(ctx, c.v3("/catalog"), &out); err != nil {
		return nil, fmt.Errorf("listing Dremio's sources and spaces: %w", err)
	}
	return out.Data, nil
}

// childrenPage is how many children are asked for at a time.
const childrenPage = 500

// entityByID reads one catalog object with every one of its children, page by page.
func (c *client) entityByID(ctx context.Context, id string) (*entity, error) {
	var first *entity
	token := ""
	for {
		path := fmt.Sprintf("%s?maxChildren=%d", c.v3("/catalog/"+url.PathEscape(id)), childrenPage)
		if token != "" {
			path += "&pageToken=" + url.QueryEscape(token)
		}
		var e entity
		if err := c.get(ctx, path, &e); err != nil {
			return nil, err
		}
		if first == nil {
			first = &e
		} else {
			first.Children = append(first.Children, e.Children...)
		}
		if e.NextPageToken == "" || e.NextPageToken == token {
			break
		}
		token = e.NextPageToken
	}
	first.NextPageToken = ""
	return first, nil
}

// entityByPath reads a catalog object by its full path, without its children.
func (c *client) entityByPath(ctx context.Context, path []string) (*entity, error) {
	var e entity
	if err := c.get(ctx, c.v3("/catalog/by-path/"+pathSegments(path))+"?maxChildren=0", &e); err != nil {
		return nil, err
	}
	return &e, nil
}

// wiki returns an object's wiki text, or "" when it has none.
func (c *client) wiki(ctx context.Context, id string) (string, error) {
	var out struct {
		Text string `json:"text"`
	}
	err := c.get(ctx, c.v3("/catalog/"+url.PathEscape(id)+"/collaboration/wiki"), &out)
	if isNotFound(err) {
		return "", nil
	}
	return out.Text, err
}

// tags returns a dataset's tags.
func (c *client) tags(ctx context.Context, id string) ([]string, error) {
	var out struct {
		Tags []string `json:"tags"`
	}
	err := c.get(ctx, c.v3("/catalog/"+url.PathEscape(id)+"/collaboration/tag"), &out)
	if isNotFound(err) {
		return nil, nil
	}
	return out.Tags, err
}

// parent is a dataset a view reads.
type parent struct {
	Path    []string
	Virtual bool
}

// parents returns the datasets a view reads. The lineage graph endpoint answers on Dremio Cloud and Dremio Enterprise; Dremio OSS does not serve it, so there the view's parents come from the dataset API the Dremio console uses.
func (c *client) parents(ctx context.Context, view *entity) ([]parent, error) {
	var graph struct {
		Parents []struct {
			Path        []string `json:"path"`
			Type        string   `json:"type"`
			DatasetType string   `json:"datasetType"`
		} `json:"parents"`
	}
	err := c.get(ctx, c.v3("/catalog/"+url.PathEscape(view.ID)+"/graph"), &graph)
	if err == nil {
		out := make([]parent, 0, len(graph.Parents))
		for _, p := range graph.Parents {
			out = append(out, parent{Path: p.Path, Virtual: p.DatasetType == "VIRTUAL" || p.DatasetType == "VIRTUAL_DATASET"})
		}
		return out, nil
	}
	if !endpointMissing(err) || c.cloud() || view.DatasetVersion == "" {
		return nil, err
	}
	var v2 []struct {
		FullPath    []string `json:"fullPath"`
		DatasetType string   `json:"datasetType"`
	}
	path := "/apiv2/dataset/" + url.PathEscape(dottedPath(view.fullPath())) + "/version/" + url.PathEscape(view.DatasetVersion) + "/parents"
	if err := c.get(ctx, path, &v2); err != nil {
		return nil, err
	}
	out := make([]parent, 0, len(v2))
	for _, p := range v2 {
		out = append(out, parent{Path: p.FullPath, Virtual: p.DatasetType == "VIRTUAL_DATASET"})
	}
	return out, nil
}

// reflection is a reflection as the reflection API returns it.
type reflection struct {
	ID             string `json:"id"`
	Type           string `json:"type"`
	Name           string `json:"name"`
	Tag            string `json:"tag"`
	DatasetID      string `json:"datasetId"`
	Enabled        bool   `json:"enabled"`
	ReflectionMode string `json:"reflectionMode"`
	Status         struct {
		Config              string      `json:"config"`
		Refresh             string      `json:"refresh"`
		Availability        string      `json:"availability"`
		CombinedStatus      string      `json:"combinedStatus"`
		FailureCount        json.Number `json:"failureCount"`
		LastFailureMessage  string      `json:"lastFailureMessage"`
		LastDataFetch       string      `json:"lastDataFetch"`
		ExpiresAt           string      `json:"expiresAt"`
		LastRefreshFinished string      `json:"lastRefreshFinished"`
	} `json:"status"`
}

func (r reflection) failures() int64 {
	n, _ := r.Status.FailureCount.Int64()
	return n
}

// datasetReflections lists one dataset's reflections.
func (c *client) datasetReflections(ctx context.Context, datasetID string) ([]reflection, error) {
	var out struct {
		Data []reflection `json:"data"`
	}
	if err := c.get(ctx, c.v3("/dataset/"+url.PathEscape(datasetID)+"/reflection"), &out); err != nil {
		return nil, err
	}
	return out.Data, nil
}

// maxWatchedDatasets caps how many datasets one watched source, space or folder expands to.
const maxWatchedDatasets = 2000

// datasetsUnder returns the datasets at or below a path: the dataset itself, or every dataset in a source, space or folder.
func (c *client) datasetsUnder(ctx context.Context, path []string) ([]child, error) {
	e, err := c.entityByPath(ctx, path)
	if err != nil {
		return nil, err
	}
	if e.EntityType == "dataset" {
		return []child{{ID: e.ID, Path: e.fullPath(), Type: "DATASET"}}, nil
	}
	var out []child
	var walk func(id string) error
	walk = func(id string) error {
		ent, err := c.entityByID(ctx, id)
		if err != nil {
			return err
		}
		for _, ch := range ent.Children {
			switch ch.Type {
			case "DATASET":
				if len(out) >= maxWatchedDatasets {
					return fmt.Errorf("%s holds more than %d datasets; watch narrower paths", dottedPath(path), maxWatchedDatasets)
				}
				out = append(out, ch)
			case "CONTAINER":
				if err := walk(ch.ID); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return out, walk(e.ID)
}

var plainSegment = regexp.MustCompile(`^[A-Za-z0-9_$@-]+$`)

// dottedPath writes a path the way Dremio shows it, levels joined by dots, with a level that holds anything but letters, digits, _, $, @ and - wrapped in double quotes.
func dottedPath(path []string) string {
	parts := make([]string, len(path))
	for i, p := range path {
		if plainSegment.MatchString(p) {
			parts[i] = p
		} else {
			parts[i] = quoteIdent(p)
		}
	}
	return strings.Join(parts, ".")
}

// quoteIdent double-quotes a name for Dremio SQL.
func quoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// qualifiedName is a dataset's path as a SQL reference with every level quoted.
func qualifiedName(path []string) string {
	parts := make([]string, len(path))
	for i, p := range path {
		parts[i] = quoteIdent(p)
	}
	return strings.Join(parts, ".")
}

// splitDotted parses a dotted path as Dremio writes it, with double-quoted levels, back into its levels. It returns false for text that is not a well-formed path.
func splitDotted(s string) ([]string, bool) {
	var parts []string
	var cur strings.Builder
	quoted, inQuotes, started := false, false, false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case inQuotes && ch == '"':
			if i+1 < len(s) && s[i+1] == '"' {
				cur.WriteByte('"')
				i++
				continue
			}
			inQuotes = false
		case inQuotes:
			cur.WriteByte(ch)
		case ch == '"' && !started:
			inQuotes, quoted, started = true, true, true
		case ch == '.':
			if !started {
				return nil, false
			}
			parts = append(parts, cur.String())
			cur.Reset()
			quoted, started = false, false
		case ch == '"':
			return nil, false
		default:
			if quoted {
				return nil, false
			}
			cur.WriteByte(ch)
			started = true
		}
	}
	if inQuotes || !started {
		return nil, false
	}
	return append(parts, cur.String()), true
}

// splitDatasetList parses a list of dotted paths as sys.jobs_recent writes queried_datasets, such as "[a.b, \"c.d\".e]".
func splitDatasetList(s string) ([][]string, bool) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "[") || !strings.HasSuffix(s, "]") {
		return nil, false
	}
	s = s[1 : len(s)-1]
	if strings.TrimSpace(s) == "" {
		return nil, true
	}
	var out [][]string
	inQuotes, start := false, 0
	for i := 0; i <= len(s); i++ {
		if i < len(s) && s[i] == '"' {
			inQuotes = !inQuotes
			continue
		}
		if i == len(s) || (!inQuotes && s[i] == ',') {
			p, ok := splitDotted(strings.TrimSpace(s[start:i]))
			if !ok {
				return nil, false
			}
			out = append(out, p)
			start = i + 1
		}
	}
	return out, !inQuotes
}

func samePath(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// hasPrefix reports whether path starts with prefix.
func hasPrefix(path, prefix []string) bool {
	return len(prefix) <= len(path) && samePath(path[:len(prefix)], prefix)
}
