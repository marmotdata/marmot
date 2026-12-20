package powerbi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"time"
)

// The admin scanner API (WorkspaceInfo): list workspaces, ask for a scan of up to 100 of them, poll until it succeeds and read the result. Field names follow Microsoft's REST reference; encoding/json matches them without regard to case, as the reference's own samples mix UpstreamDataflows and upstreamDataflows.

// maxScanBatch is the most workspaces one getInfo call takes.
const maxScanBatch = 100

type modifiedWorkspace struct {
	ID string `json:"id"`
}

type scanRequest struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type scanResult struct {
	Workspaces          []workspace          `json:"workspaces"`
	DatasourceInstances []datasourceInstance `json:"datasourceInstances"`
}

type workspace struct {
	ID                    string      `json:"id"`
	Name                  string      `json:"name"`
	Description           string      `json:"description"`
	Type                  string      `json:"type"`
	State                 string      `json:"state"`
	IsOnDedicatedCapacity bool        `json:"isOnDedicatedCapacity"`
	CapacityID            string      `json:"capacityId"`
	Reports               []report    `json:"reports"`
	Dashboards            []dashboard `json:"dashboards"`
	Datasets              []dataset   `json:"datasets"`
	Dataflows             []dataflow  `json:"dataflows"`
	Datamarts             []datamart  `json:"datamarts"`
	// Items holds the arrays of Fabric items the scan returns beside the Power BI ones, such as Lakehouse or warehouses, by their key.
	Items map[string][]fabricItem `json:"-"`
}

// knownWorkspaceKeys are the keys of a scanned workspace that are not Fabric item arrays.
var knownWorkspaceKeys = []string{
	"id", "name", "description", "type", "state", "isondedicatedcapacity", "capacityid", "defaultdatasetstorageformat",
	"dataretrievalstate", "reports", "dashboards", "datasets", "dataflows", "datamarts", "users", "tags",
}

// UnmarshalJSON decodes the documented fields and keeps every other array of objects that each have an id and a name as Fabric items.
func (w *workspace) UnmarshalJSON(b []byte) error {
	type plain workspace
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		return err
	}
	for key, raw := range all {
		if slices.Contains(knownWorkspaceKeys, lower(key)) {
			continue
		}
		var items []fabricItem
		if json.Unmarshal(raw, &items) != nil || len(items) == 0 {
			continue
		}
		if slices.ContainsFunc(items, func(i fabricItem) bool { return i.ID == "" || i.Name == "" }) {
			continue
		}
		if p.Items == nil {
			p.Items = map[string][]fabricItem{}
		}
		p.Items[key] = items
	}
	*w = workspace(p)
	return nil
}

type fabricItem struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	State       string `json:"state"`
}

type endorsement struct {
	Endorsement string `json:"endorsement"`
	CertifiedBy string `json:"certifiedBy"`
}

type sensitivityLabel struct {
	LabelID string `json:"labelId"`
}

type datasourceUsage struct {
	DatasourceInstanceID string `json:"datasourceInstanceId"`
}

type dependentDataflow struct {
	TargetDataflowID string `json:"targetDataflowId"`
	GroupID          string `json:"groupId"`
}

type dependentDataset struct {
	TargetDatasetID string `json:"targetDatasetId"`
	GroupID         string `json:"groupId"`
}

type dependentDatamart struct {
	TargetDatamartID string `json:"targetDatamartId"`
	GroupID          string `json:"groupId"`
}

type report struct {
	ID                 string            `json:"id"`
	Name               string            `json:"name"`
	Description        string            `json:"description"`
	DatasetID          string            `json:"datasetId"`
	DatasetWorkspaceID string            `json:"datasetWorkspaceId"`
	ReportType         string            `json:"reportType"`
	CreatedDateTime    string            `json:"createdDateTime"`
	ModifiedDateTime   string            `json:"modifiedDateTime"`
	CreatedBy          string            `json:"createdBy"`
	ModifiedBy         string            `json:"modifiedBy"`
	AppID              string            `json:"appId"`
	Endorsement        *endorsement      `json:"endorsementDetails"`
	SensitivityLabel   *sensitivityLabel `json:"sensitivityLabel"`
}

type dashboard struct {
	ID                 string            `json:"id"`
	DisplayName        string            `json:"displayName"`
	IsReadOnly         bool              `json:"isReadOnly"`
	DataClassification string            `json:"dataClassification"`
	AppID              string            `json:"appId"`
	Tiles              []tile            `json:"tiles"`
	SensitivityLabel   *sensitivityLabel `json:"sensitivityLabel"`
}

type tile struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	ReportID  string `json:"reportId"`
	DatasetID string `json:"datasetId"`
}

type dataset struct {
	ID                   string              `json:"id"`
	Name                 string              `json:"name"`
	Description          string              `json:"description"`
	ConfiguredBy         string              `json:"configuredBy"`
	CreatedDate          string              `json:"createdDate"`
	TargetStorageMode    string              `json:"targetStorageMode"`
	ContentProviderType  string              `json:"contentProviderType"`
	Tables               []table             `json:"tables"`
	Expressions          []expression        `json:"expressions"`
	UpstreamDataflows    []dependentDataflow `json:"upstreamDataflows"`
	UpstreamDatasets     []dependentDataset  `json:"upstreamDatasets"`
	UpstreamDatamarts    []dependentDatamart `json:"upstreamDatamarts"`
	DatasourceUsages     []datasourceUsage   `json:"datasourceUsages"`
	SchemaRetrievalError string              `json:"schemaRetrievalError"`
	Endorsement          *endorsement        `json:"endorsementDetails"`
	SensitivityLabel     *sensitivityLabel   `json:"sensitivityLabel"`
}

type table struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	IsHidden    bool            `json:"isHidden"`
	Columns     []column        `json:"columns"`
	Measures    []measure       `json:"measures"`
	Source      []mashupSource  `json:"source"`
	Rows        json.RawMessage `json:"rows"`
}

type column struct {
	Name         string `json:"name"`
	DataType     string `json:"dataType"`
	IsHidden     bool   `json:"isHidden"`
	DataCategory string `json:"dataCategory"`
	FormatString string `json:"formatString"`
	SummarizeBy  string `json:"summarizeBy"`
}

type measure struct {
	Name         string `json:"name"`
	Expression   string `json:"expression"`
	Description  string `json:"description"`
	FormatString string `json:"formatString"`
	IsHidden     bool   `json:"isHidden"`
}

type mashupSource struct {
	Expression string `json:"expression"`
}

type expression struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Expression  string `json:"expression"`
}

type dataflow struct {
	ObjectID          string              `json:"objectId"`
	Name              string              `json:"name"`
	Description       string              `json:"description"`
	ConfiguredBy      string              `json:"configuredBy"`
	ModifiedBy        string              `json:"modifiedBy"`
	ModifiedDateTime  string              `json:"modifiedDateTime"`
	UpstreamDataflows []dependentDataflow `json:"upstreamDataflows"`
	UpstreamDatamarts []dependentDatamart `json:"upstreamDatamarts"`
	DatasourceUsages  []datasourceUsage   `json:"datasourceUsages"`
	Endorsement       *endorsement        `json:"endorsementDetails"`
	SensitivityLabel  *sensitivityLabel   `json:"sensitivityLabel"`
}

type datamart struct {
	ID                string              `json:"id"`
	Name              string              `json:"name"`
	Description       string              `json:"description"`
	Type              string              `json:"type"`
	State             string              `json:"state"`
	ConfiguredBy      string              `json:"configuredBy"`
	ModifiedBy        string              `json:"modifiedBy"`
	ModifiedDateTime  string              `json:"modifiedDateTime"`
	UpstreamDataflows []dependentDataflow `json:"upstreamDataflows"`
	UpstreamDatamarts []dependentDatamart `json:"upstreamDatamarts"`
	DatasourceUsages  []datasourceUsage   `json:"datasourceUsages"`
	Endorsement       *endorsement        `json:"endorsementDetails"`
	SensitivityLabel  *sensitivityLabel   `json:"sensitivityLabel"`
}

type datasourceInstance struct {
	DatasourceType    string            `json:"datasourceType"`
	ConnectionDetails connectionDetails `json:"connectionDetails"`
	DatasourceID      string            `json:"datasourceId"`
	GatewayID         string            `json:"gatewayId"`
}

type connectionDetails struct {
	Server   string `json:"server"`
	Database string `json:"database"`
	URL      string `json:"url"`
	Path     string `json:"path"`
	Kind     string `json:"kind"`
}

// listWorkspaces returns the ids of every workspace in the tenant, sorted, without personal workspaces unless asked and always without inactive ones.
func (c *client) listWorkspaces(ctx context.Context, includePersonal bool) ([]string, error) {
	q := url.Values{"excludeInActiveWorkspaces": {"true"}}
	if !includePersonal {
		q.Set("excludePersonalWorkspaces", "true")
	}
	var out []modifiedWorkspace
	if _, err := c.do(ctx, "GET", "/admin/workspaces/modified?"+q.Encode(), nil, &out); err != nil {
		return nil, fmt.Errorf("listing workspaces: %w", err)
	}
	ids := make([]string, 0, len(out))
	for _, w := range out {
		if w.ID != "" {
			ids = append(ids, w.ID)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// scan asks for a scan of up to 100 workspaces with lineage, datasource details, dataset schemas and expressions, waits for it and returns its result.
func (c *client) scan(ctx context.Context, ids []string, poll, timeout time.Duration) (*scanResult, error) {
	q := url.Values{
		"lineage":            {"true"},
		"datasourceDetails":  {"true"},
		"datasetSchema":      {"true"},
		"datasetExpressions": {"true"},
	}
	var req scanRequest
	if _, err := c.do(ctx, "POST", "/admin/workspaces/getInfo?"+q.Encode(), map[string]any{"workspaces": ids}, &req); err != nil {
		return nil, fmt.Errorf("starting a workspace scan: %w", err)
	}
	if !uuidPattern.MatchString(req.ID) {
		return nil, fmt.Errorf("starting a workspace scan: the response carried no scan id")
	}
	deadline := time.Now().Add(timeout)
	for {
		var status scanRequest
		if _, err := c.do(ctx, "GET", "/admin/workspaces/scanStatus/"+req.ID, nil, &status); err != nil {
			return nil, fmt.Errorf("checking scan %s: %w", req.ID, err)
		}
		switch status.Status {
		case "Succeeded":
			var result scanResult
			if _, err := c.do(ctx, "GET", "/admin/workspaces/scanResult/"+req.ID, nil, &result); err != nil {
				return nil, fmt.Errorf("reading scan %s: %w", req.ID, err)
			}
			return &result, nil
		case "Failed":
			msg := "no reason given"
			if status.Error != nil && status.Error.Message != "" {
				msg = status.Error.Message
			}
			return nil, fmt.Errorf("scan %s failed: %s", req.ID, msg)
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("scan %s did not finish within %s; raise scan_timeout_seconds", req.ID, timeout)
		}
		if err := c.sleep(ctx, poll); err != nil {
			return nil, err
		}
	}
}
