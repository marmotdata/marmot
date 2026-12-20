package fabric

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// What one run reads, in the shapes the Fabric REST reference documents.

type workspace struct {
	ID             string `json:"id"`
	DisplayName    string `json:"displayName"`
	Description    string `json:"description"`
	Type           string `json:"type"`
	CapacityID     string `json:"capacityId"`
	CapacityRegion string `json:"capacityRegion"`
}

type sensitivityLabel struct {
	ID string `json:"id"`
}

type sqlEndpointProperties struct {
	ConnectionString string `json:"connectionString"`
	ID               string `json:"id"`
}

// itemProperties is the union of the properties the typed listings return for the items whose listing the plugin reads.
type itemProperties struct {
	OneLakeTablesPath     string                 `json:"oneLakeTablesPath"`
	OneLakeFilesPath      string                 `json:"oneLakeFilesPath"`
	SQLEndpointProperties *sqlEndpointProperties `json:"sqlEndpointProperties"`
	DefaultSchema         string                 `json:"defaultSchema"`
	ConnectionString      string                 `json:"connectionString"`
	CreatedDate           string                 `json:"createdDate"`
	CollationType         string                 `json:"collationType"`
	QueryServiceURI       string                 `json:"queryServiceUri"`
	IngestionServiceURI   string                 `json:"ingestionServiceUri"`
	ParentEventhouseID    string                 `json:"parentEventhouseItemId"`
	DatabaseType          string                 `json:"databaseType"`
}

type item struct {
	ID               string            `json:"id"`
	DisplayName      string            `json:"displayName"`
	Description      string            `json:"description"`
	Type             string            `json:"type"`
	WorkspaceID      string            `json:"workspaceId"`
	Properties       *itemProperties   `json:"properties"`
	SensitivityLabel *sensitivityLabel `json:"sensitivityLabel"`
}

type lakehouseTable struct {
	Type     string `json:"type"`
	Name     string `json:"name"`
	Location string `json:"location"`
	Format   string `json:"format"`
}

type oneLakeTarget struct {
	WorkspaceID string `json:"workspaceId"`
	ItemID      string `json:"itemId"`
	Path        string `json:"path"`
}

type storageTarget struct {
	Location string `json:"location"`
	Subpath  string `json:"subpath"`
	Bucket   string `json:"bucket"`
}

type shortcut struct {
	Path   string `json:"path"`
	Name   string `json:"name"`
	Target struct {
		Type               string         `json:"type"`
		OneLake            *oneLakeTarget `json:"oneLake"`
		AdlsGen2           *storageTarget `json:"adlsGen2"`
		AzureBlobStorage   *storageTarget `json:"azureBlobStorage"`
		AmazonS3           *storageTarget `json:"amazonS3"`
		GoogleCloudStorage *storageTarget `json:"googleCloudStorage"`
	} `json:"target"`
}

type mirroredTable struct {
	SourceObjectType string `json:"sourceObjectType"`
	SourceSchemaName string `json:"sourceSchemaName"`
	SourceTableName  string `json:"sourceTableName"`
}

// mirrorSource is what a mirrored database's definition and the connection it names say about the database it copies.
type mirrorSource struct {
	Type     string
	Server   string
	Database string
}

// workspaceSnapshot is everything read from one workspace.
type workspaceSnapshot struct {
	Workspace workspace
	Items     []item
	// Properties holds the typed listing entry of each item whose type has one, by lowercased ID.
	Properties     map[string]item
	Tables         map[string][]lakehouseTable
	Shortcuts      map[string][]shortcut
	MirroredTables map[string][]mirroredTable
	Invokes        map[string][]invocation
	Mirrors        map[string]mirrorSource
}

type snapshot struct {
	Workspaces []workspaceSnapshot
}

// typedListings are the item types whose own listing carries properties the generic item listing leaves out, with the path segment of that listing.
var typedListings = map[string]string{
	"Lakehouse":        "lakehouses",
	"Warehouse":        "warehouses",
	"MirroredDatabase": "mirroredDatabases",
	"Eventhouse":       "eventhouses",
	"KQLDatabase":      "kqlDatabases",
}

type reader struct {
	client *client
	config *Config
	poll   time.Duration
}

func (r *reader) workspaces(ctx context.Context) ([]workspace, error) {
	if len(r.config.Workspaces) == 0 {
		ws, err := listValues[workspace](ctx, r.client, http.MethodGet, "/workspaces", "value")
		if err != nil {
			return nil, fmt.Errorf("listing workspaces: %w", err)
		}
		return ws, nil
	}
	var out []workspace
	for _, id := range normaliseIDs(r.config.Workspaces) {
		var w workspace
		if _, err := r.client.do(ctx, http.MethodGet, "/workspaces/"+id, nil, &w); err != nil {
			return nil, fmt.Errorf("reading workspace %s: %w", id, err)
		}
		out = append(out, w)
	}
	return out, nil
}

func (r *reader) workspace(ctx context.Context, w workspace) (*workspaceSnapshot, error) {
	ws := lower(w.ID)
	if !uuidPattern.MatchString(ws) {
		return nil, fmt.Errorf("workspace %q has no valid ID", w.DisplayName)
	}
	s := &workspaceSnapshot{
		Workspace: w, Properties: map[string]item{}, Tables: map[string][]lakehouseTable{}, Shortcuts: map[string][]shortcut{},
		MirroredTables: map[string][]mirroredTable{}, Invokes: map[string][]invocation{}, Mirrors: map[string]mirrorSource{},
	}
	all, err := listValues[item](ctx, r.client, http.MethodGet, "/workspaces/"+ws+"/items", "value")
	if err != nil {
		return nil, fmt.Errorf("listing the items of workspace %s: %w", w.DisplayName, err)
	}
	present := map[string]bool{}
	for _, it := range all {
		if _, ok := itemTypes[it.Type]; ok && uuidPattern.MatchString(it.ID) {
			s.Items = append(s.Items, it)
			present[it.Type] = true
		}
	}
	for _, t := range sortedKeys(typedListings) {
		if !present[t] {
			continue
		}
		typed, err := listValues[item](ctx, r.client, http.MethodGet, "/workspaces/"+ws+"/"+typedListings[t], "value")
		if err != nil {
			return nil, fmt.Errorf("listing the %s of workspace %s: %w", typedListings[t], w.DisplayName, err)
		}
		for _, it := range typed {
			s.Properties[lower(it.ID)] = it
		}
	}
	for _, it := range s.Items {
		id := lower(it.ID)
		props := s.Properties[id].Properties
		switch it.Type {
		case "Lakehouse":
			// A schema-enabled lakehouse has a default schema, and the tables listing refuses it.
			if r.config.IncludeTables && (props == nil || props.DefaultSchema == "") {
				tables, err := listValues[lakehouseTable](ctx, r.client, http.MethodGet, "/workspaces/"+ws+"/lakehouses/"+id+"/tables?maxResults=100", "data")
				if err != nil {
					return nil, fmt.Errorf("listing the tables of lakehouse %s: %w", it.DisplayName, err)
				}
				s.Tables[id] = tables
			}
			if r.config.IncludeShortcuts {
				shortcuts, err := listValues[shortcut](ctx, r.client, http.MethodGet, "/workspaces/"+ws+"/items/"+id+"/shortcuts", "value")
				if err != nil {
					return nil, fmt.Errorf("listing the shortcuts of lakehouse %s: %w", it.DisplayName, err)
				}
				s.Shortcuts[id] = shortcuts
			}
		case "MirroredDatabase":
			if r.config.IncludeTables {
				tables, err := listValues[mirroredTable](ctx, r.client, http.MethodPost, "/workspaces/"+ws+"/mirroredDatabases/"+id+"/getTablesMirroringStatus", "data")
				if err != nil {
					return nil, fmt.Errorf("listing the tables of mirrored database %s: %w", it.DisplayName, err)
				}
				s.MirroredTables[id] = tables
			}
			if r.config.ReadDefinitions {
				src, err := r.mirrorSource(ctx, ws, id)
				if err != nil {
					return nil, fmt.Errorf("reading the definition of mirrored database %s: %w", it.DisplayName, err)
				}
				s.Mirrors[id] = src
			}
		case "DataPipeline":
			if r.config.ReadDefinitions {
				parts, err := r.definition(ctx, ws, id)
				if err != nil {
					return nil, fmt.Errorf("reading the definition of data pipeline %s: %w", it.DisplayName, err)
				}
				inv, err := pipelineInvocations(parts["pipeline-content.json"])
				if err != nil {
					return nil, fmt.Errorf("reading the definition of data pipeline %s: %w", it.DisplayName, err)
				}
				s.Invokes[id] = inv
			}
		}
	}
	return s, nil
}

// definition reads an item's definition through the generic item definition API and returns its parts by path, decoded.
func (r *reader) definition(ctx context.Context, ws, id string) (map[string][]byte, error) {
	var out struct {
		Definition struct {
			Parts []struct {
				Path        string `json:"path"`
				Payload     string `json:"payload"`
				PayloadType string `json:"payloadType"`
			} `json:"parts"`
		} `json:"definition"`
	}
	if err := r.client.longRunning(ctx, "/workspaces/"+ws+"/items/"+id+"/getDefinition", nil, &out, r.poll, definitionTimeout); err != nil {
		return nil, err
	}
	parts := map[string][]byte{}
	for _, p := range out.Definition.Parts {
		if p.PayloadType != "InlineBase64" {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(p.Payload)
		if err != nil {
			return nil, fmt.Errorf("part %s is not base64", p.Path)
		}
		parts[p.Path] = raw
	}
	return parts, nil
}

// mirrorSource reads a mirrored database's mirroring.json and, for a source whose database only its connection names, that connection.
func (r *reader) mirrorSource(ctx context.Context, ws, id string) (mirrorSource, error) {
	parts, err := r.definition(ctx, ws, id)
	if err != nil {
		return mirrorSource{}, err
	}
	var def struct {
		Properties struct {
			Source struct {
				Type           string `json:"type"`
				TypeProperties struct {
					Connection string `json:"connection"`
					Database   string `json:"database"`
				} `json:"typeProperties"`
			} `json:"source"`
		} `json:"properties"`
	}
	raw, ok := parts["mirroring.json"]
	if !ok {
		return mirrorSource{}, fmt.Errorf("the definition has no mirroring.json")
	}
	if err := json.Unmarshal(raw, &def); err != nil {
		return mirrorSource{}, fmt.Errorf("mirroring.json: %w", err)
	}
	src := mirrorSource{Type: def.Properties.Source.Type, Database: def.Properties.Source.TypeProperties.Database}
	conn := lower(def.Properties.Source.TypeProperties.Connection)
	if sourceNeedsConnection(src.Type) && uuidPattern.MatchString(conn) {
		var c struct {
			ConnectionDetails struct {
				Type string `json:"type"`
				Path string `json:"path"`
			} `json:"connectionDetails"`
		}
		if _, err := r.client.do(ctx, http.MethodGet, "/connections/"+url.PathEscape(conn), nil, &c); err != nil {
			return mirrorSource{}, fmt.Errorf("reading its connection %s: %w", conn, err)
		}
		// A SQL or PostgreSQL connection's path is server;database.
		server, database, _ := strings.Cut(c.ConnectionDetails.Path, ";")
		src.Server = strings.TrimSpace(server)
		if src.Database == "" {
			src.Database = strings.TrimSpace(database)
		}
	}
	return src, nil
}

// invocation is an item a pipeline activity runs or refreshes, with the asset type of that item.
type invocation struct {
	AssetType string
	ItemID    string
}

// activityTargets are the activity types that run or refresh another item, the asset type of that item and the typeProperties keys that may hold its ID.
var activityTargets = map[string]struct {
	assetType string
	keys      []string
}{
	"TridentNotebook":         {notebookType, []string{"notebookId"}},
	"SparkJobDefinition":      {sparkJobDefinitionType, []string{"sparkJobDefinitionId"}},
	"InvokePipeline":          {dataPipelineType, []string{"pipelineId"}},
	"ExecutePipeline":         {dataPipelineType, []string{"pipelineId"}},
	"RefreshDataflow":         {dataflowType, []string{"dataflowId"}},
	"PBISemanticModelRefresh": {semanticModelType, []string{"datasetId"}},
}

// pipelineInvocations walks a pipeline-content.json and returns the items its activities run or refresh, nested activities included. Activities that name an item by an expression rather than an ID give nothing.
func pipelineInvocations(raw []byte) ([]invocation, error) {
	if raw == nil {
		return nil, fmt.Errorf("the definition has no pipeline-content.json")
	}
	var doc struct {
		Properties struct {
			Activities []json.RawMessage `json:"activities"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("pipeline-content.json: %w", err)
	}
	var out []invocation
	var walk func(acts []json.RawMessage)
	walk = func(acts []json.RawMessage) {
		for _, a := range acts {
			var act struct {
				Type           string                     `json:"type"`
				TypeProperties map[string]json.RawMessage `json:"typeProperties"`
			}
			if json.Unmarshal(a, &act) != nil {
				continue
			}
			if t, ok := activityTargets[act.Type]; ok {
				for _, k := range t.keys {
					var id string
					if json.Unmarshal(act.TypeProperties[k], &id) == nil && uuidPattern.MatchString(id) {
						out = append(out, invocation{AssetType: t.assetType, ItemID: lower(id)})
						break
					}
				}
				// ExecutePipeline names the pipeline by reference.
				var ref struct {
					ReferenceName string `json:"referenceName"`
				}
				if act.Type == "ExecutePipeline" && json.Unmarshal(act.TypeProperties["pipeline"], &ref) == nil && uuidPattern.MatchString(ref.ReferenceName) {
					out = append(out, invocation{AssetType: dataPipelineType, ItemID: lower(ref.ReferenceName)})
				}
			}
			// Control flow activities hold their own activities.
			for _, k := range []string{"activities", "ifTrueActivities", "ifFalseActivities", "defaultActivities"} {
				var nested []json.RawMessage
				if json.Unmarshal(act.TypeProperties[k], &nested) == nil {
					walk(nested)
				}
			}
			var cases []struct {
				Activities []json.RawMessage `json:"activities"`
			}
			if json.Unmarshal(act.TypeProperties["cases"], &cases) == nil {
				for _, c := range cases {
					walk(c.Activities)
				}
			}
		}
	}
	walk(doc.Properties.Activities)
	return out, nil
}
