package productboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Entity types as Productboard's API names them.
const (
	apiProduct      = "product"
	apiComponent    = "component"
	apiFeature      = "feature"
	apiSubfeature   = "subfeature"
	apiObjective    = "objective"
	apiKeyResult    = "keyResult"
	apiRelease      = "release"
	apiReleaseGroup = "releaseGroup"
)

// Relationship types as Productboard's API names them.
const (
	relParent = "parent"
	relLink   = "link"
)

// wantedFields are the entity fields discovery asks for, in the order it asks. Owner, tags, health and every custom field value are never asked for, and are dropped as an answer is decoded if Productboard sends them anyway.
var wantedFields = []string{"name", "description", "status", "archived", "timeframe", "teams"}

// The structs below decode only what the plugin keeps. Owner emails, member references, custom field values and everything else Productboard sends are dropped as the answer is decoded, so they never reach an asset.

type reference struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Links struct {
		HTML *string `json:"html"`
	} `json:"links"`
}

type relationship struct {
	Type   string    `json:"type"`
	Target reference `json:"target"`
}

type relationships struct {
	Data  []relationship `json:"data"`
	Links struct {
		Next *string `json:"next"`
	} `json:"links"`
}

type named struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type timeframe struct {
	StartDate   string `json:"startDate"`
	EndDate     string `json:"endDate"`
	Granularity string `json:"granularity"`
}

type entityFields struct {
	Name string `json:"name"`
	// Description is HTML. It is kept raw because a beta header can turn it into a document reference, which the plugin never asks for and ignores.
	Description json.RawMessage `json:"description"`
	Status      *named          `json:"status"`
	Archived    *bool           `json:"archived"`
	Timeframe   *timeframe      `json:"timeframe"`
	Teams       []named         `json:"teams"`
}

type entity struct {
	ID            string        `json:"id"`
	Type          string        `json:"type"`
	Fields        entityFields  `json:"fields"`
	Relationships relationships `json:"relationships"`
	Links         struct {
		HTML *string `json:"html"`
	} `json:"links"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
}

func (e *entity) name() string {
	if n := oneLine(e.Fields.Name); n != "" {
		return n
	}
	return e.ID
}

func (e *entity) archived() bool { return e.Fields.Archived != nil && *e.Fields.Archived }

func (e *entity) status() string {
	if e.Fields.Status == nil {
		return ""
	}
	return capText(oneLine(e.Fields.Status.Name), 255)
}

func (e *entity) htmlURL() string {
	if e.Links.HTML == nil || !strings.HasPrefix(*e.Links.HTML, "https://") {
		return ""
	}
	return *e.Links.HTML
}

// description returns the description's HTML, or "" when there is none or it is not HTML text.
func (e *entity) description() string {
	var s string
	if len(e.Fields.Description) == 0 || json.Unmarshal(e.Fields.Description, &s) != nil {
		return ""
	}
	return s
}

// parent returns the entity's parent, or nil.
func (e *entity) parent() *reference {
	for i := range e.Relationships.Data {
		r := &e.Relationships.Data[i]
		if r.Type == relParent && uuidPattern.MatchString(r.Target.ID) {
			return &r.Target
		}
	}
	return nil
}

// links returns the entities this one has a plain link to.
func (e *entity) links() []reference {
	var out []reference
	for _, r := range e.Relationships.Data {
		if r.Type == relLink && uuidPattern.MatchString(r.Target.ID) {
			out = append(out, r.Target)
		}
	}
	return out
}

// normalise lower-cases the IDs an entity carries, so lookups never miss on case.
func (e *entity) normalise() {
	e.ID = strings.ToLower(e.ID)
	for i := range e.Relationships.Data {
		e.Relationships.Data[i].Target.ID = strings.ToLower(e.Relationships.Data[i].Target.ID)
	}
}

// configuration is what the workspace says one entity type has: its fields, standard and custom, by ID.
type configuration struct {
	Type   string `json:"type"`
	Fields map[string]struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"fields"`
}

func listConfigurations(ctx context.Context, c *client) (map[string]*configuration, error) {
	out := map[string]*configuration{}
	err := c.list(ctx, "/entities/configurations", nil, nil, func(raw json.RawMessage) error {
		var cfg configuration
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return fmt.Errorf("decoding a Productboard entity configuration: %w", err)
		}
		if cfg.Type != "" {
			out[cfg.Type] = &cfg
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading Productboard's entity configurations: %w", err)
	}
	return out, nil
}

// fieldsFor are the wanted fields the workspace configures for a type, since Productboard refuses a request for a field a type does not have.
func fieldsFor(cfg *configuration, wanted []string) []string {
	var out []string
	for _, f := range wanted {
		if _, ok := cfg.Fields[f]; ok {
			out = append(out, f)
		}
	}
	return out
}

// listEntities reads every entity of one type with the given fields, and the rest of any entity's relationships when Productboard pages them.
func listEntities(ctx context.Context, c *client, entityType string, fields []string) ([]entity, error) {
	q := url.Values{"type[]": {entityType}}
	if len(fields) > 0 {
		q["fields[]"] = fields
	}
	var all []entity
	err := c.list(ctx, "/entities", q, nil, func(raw json.RawMessage) error {
		var e entity
		if err := json.Unmarshal(raw, &e); err != nil {
			return fmt.Errorf("decoding a Productboard %s: %w", entityType, err)
		}
		if !uuidPattern.MatchString(e.ID) {
			return fmt.Errorf("Productboard listed a %s with ID %q, which is not an entity ID", entityType, e.ID)
		}
		all = append(all, e)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("listing Productboard %s entities: %w", entityType, err)
	}
	for i := range all {
		if err := completeRelationships(ctx, c, &all[i]); err != nil {
			return nil, err
		}
		all[i].normalise()
	}
	return all, nil
}

// completeRelationships reads the pages of an entity's relationships that its own answer left out.
func completeRelationships(ctx context.Context, c *client, e *entity) error {
	next, err := c.nextURL(e.Relationships.Links.Next)
	if err != nil || next == "" {
		return err
	}
	e.Relationships.Links.Next = nil
	return c.listFrom(ctx, next, nil, func(raw json.RawMessage) error {
		var r relationship
		if err := json.Unmarshal(raw, &r); err != nil {
			return fmt.Errorf("decoding a relationship of Productboard entity %s: %w", e.ID, err)
		}
		e.Relationships.Data = append(e.Relationships.Data, r)
		return nil
	})
}

// getEntity reads one entity with the given fields, or returns errNotFound when the token cannot see it.
func getEntity(ctx context.Context, c *client, id string, fields []string) (*entity, error) {
	q := url.Values{}
	if len(fields) > 0 {
		q["fields[]"] = fields
	}
	var out struct {
		Data entity `json:"data"`
	}
	if err := c.get(ctx, "/entities/"+id, q, &out); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, fmt.Errorf("entity %s is %w for this token", id, ErrNotFound)
		}
		return nil, err
	}
	if !strings.EqualFold(out.Data.ID, id) {
		return nil, fmt.Errorf("entity %s is %w for this token", id, ErrNotFound)
	}
	if err := completeRelationships(ctx, c, &out.Data); err != nil {
		return nil, err
	}
	out.Data.normalise()
	return &out.Data, nil
}

// jiraConnections reads which Jira issues each feature is connected to, through every Jira integration in the workspace, as feature ID to issue keys.
func jiraConnections(ctx context.Context, c *client) (map[string][]string, error) {
	var integrations []string
	err := c.list(ctx, "/jira-integrations", nil, nil, func(raw json.RawMessage) error {
		var in struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			return fmt.Errorf("decoding a Productboard Jira integration: %w", err)
		}
		if !uuidPattern.MatchString(in.ID) {
			return fmt.Errorf("Productboard listed a Jira integration with ID %q, which is not an ID", in.ID)
		}
		integrations = append(integrations, strings.ToLower(in.ID))
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("listing Productboard Jira integrations: %w", err)
	}
	out := map[string][]string{}
	for _, id := range integrations {
		err := c.list(ctx, "/jira-integrations/"+id+"/connections", nil, nil, func(raw json.RawMessage) error {
			var conn struct {
				ID     string `json:"id"`
				Fields struct {
					IssueKey string `json:"issueKey"`
				} `json:"fields"`
			}
			if err := json.Unmarshal(raw, &conn); err != nil {
				return fmt.Errorf("decoding a Productboard Jira connection: %w", err)
			}
			feature := strings.ToLower(conn.ID)
			key := strings.TrimSpace(conn.Fields.IssueKey)
			if uuidPattern.MatchString(feature) && jiraKeyPattern.MatchString(key) {
				out[feature] = append(out[feature], key)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("listing the connections of Productboard Jira integration %s: %w", id, err)
		}
	}
	return out, nil
}

// rfc3339 normalises a time Productboard sends to RFC 3339 seconds in UTC, or "" when it is not a time.
func rfc3339(s string) string {
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(s))
	if err != nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
