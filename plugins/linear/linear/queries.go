package linear

import (
	"context"
	"encoding/json"
)

type pageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type user struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
}

type team struct {
	ID            string `json:"id"`
	Key           string `json:"key"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	Visibility    string `json:"visibility"`
	CyclesEnabled bool   `json:"cyclesEnabled"`
	CreatedAt     string `json:"createdAt"`
}

type project struct {
	ID          string  `json:"id"`
	SlugID      string  `json:"slugId"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Content     string  `json:"content"`
	URL         string  `json:"url"`
	Progress    float64 `json:"progress"`
	StartDate   string  `json:"startDate"`
	TargetDate  string  `json:"targetDate"`
	CreatedAt   string  `json:"createdAt"`
	UpdatedAt   string  `json:"updatedAt"`
	Status      struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"status"`
	Lead  *user `json:"lead"`
	Teams struct {
		Nodes []struct {
			ID  string `json:"id"`
			Key string `json:"key"`
		} `json:"nodes"`
	} `json:"teams"`
}

type issue struct {
	ID            string   `json:"id"`
	Identifier    string   `json:"identifier"`
	Title         string   `json:"title"`
	Description   string   `json:"description"`
	URL           string   `json:"url"`
	PriorityLabel string   `json:"priorityLabel"`
	Estimate      *float64 `json:"estimate"`
	DueDate       string   `json:"dueDate"`
	CreatedAt     string   `json:"createdAt"`
	UpdatedAt     string   `json:"updatedAt"`
	State         struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"state"`
	Assignee *user `json:"assignee"`
	Creator  *user `json:"creator"`
	Labels   struct {
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"labels"`
	Project *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"project"`
	Cycle *struct {
		Number float64 `json:"number"`
	} `json:"cycle"`
}

type cycle struct {
	ID          string  `json:"id"`
	Number      float64 `json:"number"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	StartsAt    string  `json:"startsAt"`
	EndsAt      string  `json:"endsAt"`
	IsActive    bool    `json:"isActive"`
	Progress    float64 `json:"progress"`
}

// maxPages bounds any one listing, so a cursor that never ends cannot
// keep a run going.
const maxPages = 1000

// connection is one page of a GraphQL connection.
type connection[T any] struct {
	Nodes    []T      `json:"nodes"`
	PageInfo pageInfo `json:"pageInfo"`
}

// paginate runs query page by page. field picks the connection out of
// each page's data. It stops after limit nodes, or when the cursor ends
// or repeats.
func paginate[T any](ctx context.Context, c *client, query string, vars map[string]any, limit int, field func(map[string]json.RawMessage) json.RawMessage) ([]T, error) {
	var out []T
	after := ""
	for range maxPages {
		v := map[string]any{"first": pageSize}
		for k, val := range vars {
			v[k] = val
		}
		if after != "" {
			v["after"] = after
		}
		var data map[string]json.RawMessage
		if err := c.query(ctx, query, v, &data); err != nil {
			return out, err
		}
		var page connection[T]
		if raw := field(data); raw != nil {
			if err := json.Unmarshal(raw, &page); err != nil {
				return out, err
			}
		}
		out = append(out, page.Nodes...)
		if limit > 0 && len(out) >= limit {
			return out[:limit], nil
		}
		if !page.PageInfo.HasNextPage || page.PageInfo.EndCursor == "" || page.PageInfo.EndCursor == after {
			return out, nil
		}
		after = page.PageInfo.EndCursor
	}
	return out, nil
}

func top(name string) func(map[string]json.RawMessage) json.RawMessage {
	return func(data map[string]json.RawMessage) json.RawMessage { return data[name] }
}

const teamsQuery = `query Teams($first: Int!, $after: String) {
  teams(first: $first, after: $after) {
    nodes { id key name description visibility cyclesEnabled createdAt }
    pageInfo { hasNextPage endCursor }
  }
}`

func listTeams(ctx context.Context, c *client) ([]team, error) {
	return paginate[team](ctx, c, teamsQuery, nil, 0, top("teams"))
}

const projectsQuery = `query Projects($first: Int!, $after: String) {
  projects(first: $first, after: $after) {
    nodes {
      id slugId name description content url progress startDate targetDate createdAt updatedAt
      status { name type }
      lead { name displayName }
      teams(first: 20) { nodes { id key } }
    }
    pageInfo { hasNextPage endCursor }
  }
}`

func listProjects(ctx context.Context, c *client) ([]project, error) {
	return paginate[project](ctx, c, projectsQuery, nil, 0, top("projects"))
}

// openIssuesQuery leaves out completed and cancelled issues; issuesQuery
// takes them all. Both read the most recently updated first, so a limit
// keeps the live ones.
const issueFields = `
    nodes {
      id identifier title description url priorityLabel estimate dueDate createdAt updatedAt
      state { name type }
      assignee { name displayName }
      creator { name displayName }
      labels(first: 20) { nodes { name } }
      project { id name }
      cycle { number }
    }
    pageInfo { hasNextPage endCursor }`

const openIssuesQuery = `query Issues($first: Int!, $after: String, $team: ID!) {
  issues(first: $first, after: $after, orderBy: updatedAt, filter: {team: {id: {eq: $team}}, state: {type: {nin: ["completed", "canceled"]}}}) {` + issueFields + `
  }
}`

const issuesQuery = `query Issues($first: Int!, $after: String, $team: ID!) {
  issues(first: $first, after: $after, orderBy: updatedAt, filter: {team: {id: {eq: $team}}}) {` + issueFields + `
  }
}`

func listIssues(ctx context.Context, c *client, teamID string, closed bool, limit int) ([]issue, error) {
	q := openIssuesQuery
	if closed {
		q = issuesQuery
	}
	return paginate[issue](ctx, c, q, map[string]any{"team": teamID}, limit, top("issues"))
}

const cyclesQuery = `query Cycles($first: Int!, $after: String, $team: String!) {
  team(id: $team) {
    cycles(first: $first, after: $after, filter: {isPast: {eq: false}}) {
      nodes { id number name description startsAt endsAt isActive progress }
      pageInfo { hasNextPage endCursor }
    }
  }
}`

func listCycles(ctx context.Context, c *client, teamID string) ([]cycle, error) {
	return paginate[cycle](ctx, c, cyclesQuery, map[string]any{"team": teamID}, 0, func(data map[string]json.RawMessage) json.RawMessage {
		var t struct {
			Cycles json.RawMessage `json:"cycles"`
		}
		if json.Unmarshal(data["team"], &t) != nil {
			return nil
		}
		return t.Cycles
	})
}
