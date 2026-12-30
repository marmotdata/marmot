//go:build e2e

package harness

import (
	"net/http"
	"net/url"
	"testing"
)

// Asset is an asset as the API returns it.
type Asset struct {
	ID          string            `json:"id"`
	Name        *string           `json:"name"`
	MRN         *string           `json:"mrn"`
	Type        string            `json:"type"`
	Providers   []string          `json:"providers"`
	Description *string           `json:"description"`
	Schema      map[string]string `json:"schema"`
	Metadata    map[string]any    `json:"metadata"`
	Tags        []string          `json:"tags"`
	IsStub      bool              `json:"is_stub"`
	SizeBytes   *int64            `json:"size_bytes"`
}

// Resolve looks an MRN up and returns the asset id, or "" when nothing has that MRN.
func (c *Client) Resolve(t testing.TB, mrn string) string {
	t.Helper()
	r := c.Do(t, http.MethodGet, "/api/v1/mrn/resolve?mrn="+url.QueryEscape(mrn), nil)
	switch r.Status {
	case http.StatusOK:
		var out struct {
			ID string `json:"id"`
		}
		r.Decode(t, &out)
		return out.ID
	case http.StatusNotFound:
		return ""
	default:
		t.Fatalf("resolving %s: status %d: %s", mrn, r.Status, truncate(r.Body))
		return ""
	}
}

// Asset fetches an asset by id.
func (c *Client) Asset(t testing.TB, id string) *Asset {
	t.Helper()
	var a Asset
	c.JSON(t, http.MethodGet, "/api/v1/assets/"+id, nil, http.StatusOK, &a)
	return &a
}

// AssetByMRN resolves and fetches an asset, returning nil when the MRN is unknown.
func (c *Client) AssetByMRN(t testing.TB, mrn string) *Asset {
	t.Helper()
	id := c.Resolve(t, mrn)
	if id == "" {
		return nil
	}
	return c.Asset(t, id)
}

// LineageEdge is an edge from the lineage API.
type LineageEdge struct {
	Source        string       `json:"source"`
	Target        string       `json:"target"`
	Type          string       `json:"type"`
	ColumnLineage []ColumnEdge `json:"column_lineage"`
}

// ColumnEdge is one column-level edge.
type ColumnEdge struct {
	FromColumns []string `json:"from_columns"`
	ToColumn    string   `json:"to_column"`
	Transform   string   `json:"transform"`
	Confidence  float64  `json:"confidence"`
}

// Lineage is the graph around one asset.
type Lineage struct {
	Nodes []struct {
		ID    string `json:"id"`
		Depth int    `json:"depth"`
		Asset *Asset `json:"asset"`
	} `json:"nodes"`
	Edges []LineageEdge `json:"edges"`
}

// Lineage fetches the lineage graph around an asset to the given depth in both directions.
func (c *Client) Lineage(t testing.TB, assetID string, depth int) *Lineage {
	t.Helper()
	var l Lineage
	c.JSON(t, http.MethodGet, "/api/v1/lineage/assets/"+assetID+Q("limit", itoa(depth), "direction", "both"), nil, http.StatusOK, &l)
	return &l
}

func itoa(i int) string {
	const digits = "0123456789"
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var b []byte
	for i > 0 {
		b = append([]byte{digits[i%10]}, b...)
		i /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}
