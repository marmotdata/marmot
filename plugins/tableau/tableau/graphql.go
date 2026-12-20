package tableau

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// The Metadata API queries. Each is named, so a fake can tell them apart by operationName, and each pages through one top-level connection with first and after. Nested lists are read whole: Tableau returns them complete or reports an error, which fails the run.

const tableFragment = `
fragment TableFields on DatabaseTable {
  id
  name
  schema
  fullName
  connectionType
  database {
    id
    name
    connectionType
    ... on DatabaseServer {
      hostName
      port
    }
  }
}`

const fieldsFragment = `
fragment FieldFields on Field {
  __typename
  id
  name
  description
  ... on ColumnField {
    dataType
    role
    columns {
      name
      table {
        __typename
        ... on DatabaseTable {
          id
        }
        ... on CustomSQLTable {
          id
          name
          query
          tables {
            ...TableFields
          }
        }
      }
    }
  }
  ... on CalculatedField {
    dataType
    role
    formula
  }
}`

const publishedDatasourcesQuery = `query MarmotPublishedDatasources($first: Int, $after: String) {
  publishedDatasourcesConnection(first: $first, after: $after) {
    nodes {
      id
      luid
      name
      description
      projectName
      vizportalUrlId
      hasExtracts
      isCertified
      createdAt
      updatedAt
      owner {
        username
        name
      }
      tags {
        name
      }
      fields {
        ...FieldFields
      }
      upstreamTables {
        ...TableFields
      }
      upstreamDatasources {
        id
      }
    }
    pageInfo {
      hasNextPage
      endCursor
    }
  }
}` + fieldsFragment + tableFragment

const workbooksQuery = `query MarmotWorkbooks($first: Int, $after: String) {
  workbooksConnection(first: $first, after: $after) {
    nodes {
      id
      luid
      name
      description
      projectName
      projectLuid
      vizportalUrlId
      createdAt
      updatedAt
      owner {
        username
        name
      }
      tags {
        name
      }
      upstreamDatasources {
        id
      }
      embeddedDatasources {
        id
        name
        hasExtracts
        createdAt
        updatedAt
        fields {
          ...FieldFields
        }
        upstreamTables {
          ...TableFields
        }
        upstreamDatasources {
          id
        }
      }
      sheets {
        id
        luid
        name
        path
        createdAt
        updatedAt
        upstreamDatasources {
          id
        }
        parentEmbeddedDatasources {
          id
        }
      }
      dashboards {
        id
        luid
        name
        path
        createdAt
        updatedAt
        sheets {
          id
        }
      }
    }
    pageInfo {
      hasNextPage
      endCursor
    }
  }
}` + fieldsFragment + tableFragment

// Metadata API shapes, holding only the fields the queries select.

type gqlUser struct {
	Username string `json:"username"`
	Name     string `json:"name"`
}

type gqlTag struct {
	Name string `json:"name"`
}

type gqlID struct {
	ID string `json:"id"`
}

type gqlDatabase struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	ConnectionType string `json:"connectionType"`
	HostName       string `json:"hostName"`
	Port           *int   `json:"port"`
}

type gqlTable struct {
	ID             string       `json:"id"`
	Name           string       `json:"name"`
	Schema         string       `json:"schema"`
	FullName       string       `json:"fullName"`
	ConnectionType string       `json:"connectionType"`
	Database       *gqlDatabase `json:"database"`
}

type gqlColumnTable struct {
	TypeName string     `json:"__typename"`
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Query    string     `json:"query"`
	Tables   []gqlTable `json:"tables"`
}

type gqlColumn struct {
	Name  string          `json:"name"`
	Table *gqlColumnTable `json:"table"`
}

type gqlField struct {
	TypeName    string      `json:"__typename"`
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Description string      `json:"description"`
	DataType    string      `json:"dataType"`
	Role        string      `json:"role"`
	Formula     string      `json:"formula"`
	Columns     []gqlColumn `json:"columns"`
}

type gqlPublishedDatasource struct {
	ID                  string     `json:"id"`
	LUID                string     `json:"luid"`
	Name                string     `json:"name"`
	Description         string     `json:"description"`
	ProjectName         string     `json:"projectName"`
	VizportalURLID      string     `json:"vizportalUrlId"`
	HasExtracts         bool       `json:"hasExtracts"`
	IsCertified         bool       `json:"isCertified"`
	CreatedAt           string     `json:"createdAt"`
	UpdatedAt           string     `json:"updatedAt"`
	Owner               *gqlUser   `json:"owner"`
	Tags                []gqlTag   `json:"tags"`
	Fields              []gqlField `json:"fields"`
	UpstreamTables      []gqlTable `json:"upstreamTables"`
	UpstreamDatasources []gqlID    `json:"upstreamDatasources"`
}

type gqlEmbeddedDatasource struct {
	ID                  string     `json:"id"`
	Name                string     `json:"name"`
	HasExtracts         bool       `json:"hasExtracts"`
	CreatedAt           string     `json:"createdAt"`
	UpdatedAt           string     `json:"updatedAt"`
	Fields              []gqlField `json:"fields"`
	UpstreamTables      []gqlTable `json:"upstreamTables"`
	UpstreamDatasources []gqlID    `json:"upstreamDatasources"`
}

type gqlSheet struct {
	ID                        string  `json:"id"`
	LUID                      string  `json:"luid"`
	Name                      string  `json:"name"`
	Path                      string  `json:"path"`
	CreatedAt                 string  `json:"createdAt"`
	UpdatedAt                 string  `json:"updatedAt"`
	UpstreamDatasources       []gqlID `json:"upstreamDatasources"`
	ParentEmbeddedDatasources []gqlID `json:"parentEmbeddedDatasources"`
}

type gqlDashboard struct {
	ID        string  `json:"id"`
	LUID      string  `json:"luid"`
	Name      string  `json:"name"`
	Path      string  `json:"path"`
	CreatedAt string  `json:"createdAt"`
	UpdatedAt string  `json:"updatedAt"`
	Sheets    []gqlID `json:"sheets"`
}

type gqlWorkbook struct {
	ID                  string                  `json:"id"`
	LUID                string                  `json:"luid"`
	Name                string                  `json:"name"`
	Description         string                  `json:"description"`
	ProjectName         string                  `json:"projectName"`
	ProjectLUID         string                  `json:"projectLuid"`
	VizportalURLID      string                  `json:"vizportalUrlId"`
	CreatedAt           string                  `json:"createdAt"`
	UpdatedAt           string                  `json:"updatedAt"`
	Owner               *gqlUser                `json:"owner"`
	Tags                []gqlTag                `json:"tags"`
	UpstreamDatasources []gqlID                 `json:"upstreamDatasources"`
	EmbeddedDatasources []gqlEmbeddedDatasource `json:"embeddedDatasources"`
	Sheets              []gqlSheet              `json:"sheets"`
	Dashboards          []gqlDashboard          `json:"dashboards"`
}

type pageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type connection[T any] struct {
	Nodes    []T      `json:"nodes"`
	PageInfo pageInfo `json:"pageInfo"`
}

// graphQLError is one entry of a GraphQL errors list.
type graphQLError struct {
	Message    string `json:"message"`
	Extensions struct {
		Code string `json:"code"`
	} `json:"extensions"`
}

// graphQL runs one Metadata API query. Any reported error fails it, partial data included: Tableau answers a query over its node limit with what it could read and an error, and sending that would empty fields the catalog holds.
func (c *client) graphQL(ctx context.Context, operation, query string, variables map[string]any, out any) error {
	body := map[string]any{"query": query, "variables": variables, "operationName": operation}
	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []graphQLError  `json:"errors"`
	}
	if err := c.do(ctx, http.MethodPost, c.baseURL+"/api/metadata/graphql", body, &envelope); err != nil {
		return fmt.Errorf("%s: %w", operation, err)
	}
	if len(envelope.Errors) > 0 {
		msgs := make([]string, 0, len(envelope.Errors))
		for _, e := range envelope.Errors {
			m := e.Message
			if e.Extensions.Code != "" {
				m = e.Extensions.Code + ": " + m
			}
			msgs = append(msgs, m)
		}
		return fmt.Errorf("%s: the Metadata API reported errors: %s", operation, strings.Join(msgs, "; "))
	}
	if len(envelope.Data) == 0 || string(envelope.Data) == "null" {
		return fmt.Errorf("%s: the Metadata API returned no data", operation)
	}
	if err := json.Unmarshal(envelope.Data, out); err != nil {
		return fmt.Errorf("%s: decoding: %w", operation, err)
	}
	return nil
}

// pages reads every page of one connection. field is the connection's name in the query's data.
func pages[T any](ctx context.Context, c *client, operation, query, field string, pageSize int) ([]T, error) {
	var all []T
	var after any
	for {
		var data map[string]connection[T]
		if err := c.graphQL(ctx, operation, query, map[string]any{"first": pageSize, "after": after}, &data); err != nil {
			return nil, err
		}
		conn, ok := data[field]
		if !ok {
			return nil, fmt.Errorf("%s: the Metadata API returned no %s", operation, field)
		}
		all = append(all, conn.Nodes...)
		if !conn.PageInfo.HasNextPage {
			return all, nil
		}
		if conn.PageInfo.EndCursor == "" {
			return nil, fmt.Errorf("%s: the Metadata API reported another page without a cursor", operation)
		}
		after = conn.PageInfo.EndCursor
	}
}

func (c *client) publishedDatasources(ctx context.Context, pageSize int) ([]gqlPublishedDatasource, error) {
	return pages[gqlPublishedDatasource](ctx, c, "MarmotPublishedDatasources", publishedDatasourcesQuery, "publishedDatasourcesConnection", pageSize)
}

func (c *client) workbooks(ctx context.Context, pageSize int) ([]gqlWorkbook, error) {
	return pages[gqlWorkbook](ctx, c, "MarmotWorkbooks", workbooksQuery, "workbooksConnection", pageSize)
}
