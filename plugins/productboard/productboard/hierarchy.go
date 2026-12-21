package productboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// hierarchy walks up the product hierarchy for tools and triggers, reading each entity's name and parent once.
type hierarchy struct {
	c     *client
	cache map[string]*entity
}

func newHierarchy(c *client) *hierarchy {
	return &hierarchy{c: c, cache: map[string]*entity{}}
}

// remember keeps an entity already read, so walking through it costs no request.
func (h *hierarchy) remember(e *entity) {
	if e != nil && uuidPattern.MatchString(e.ID) {
		h.cache[e.ID] = e
	}
}

func (h *hierarchy) get(ctx context.Context, id string) (*entity, error) {
	if e, ok := h.cache[id]; ok {
		return e, nil
	}
	e, err := getEntity(ctx, h.c, id, []string{"name"})
	if err != nil {
		return nil, err
	}
	h.cache[id] = e
	return e, nil
}

// chain returns e and every entity above it, up to its product, nearest first.
func (h *hierarchy) chain(ctx context.Context, e *entity) ([]*entity, error) {
	out := []*entity{e}
	cur := e
	for depth := 0; ; depth++ {
		if depth == maxParentDepth {
			return nil, fmt.Errorf("entity %s sits more than %d levels deep", e.ID, maxParentDepth)
		}
		p := cur.parent()
		if p == nil || cur.Type == apiProduct {
			return out, nil
		}
		next, err := h.get(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		if slices.Contains(out, next) {
			return nil, fmt.Errorf("entity %s has a loop above it", e.ID)
		}
		out = append(out, next)
		cur = next
	}
}

// productOf is the ID of the product at the top of a chain, or "".
func productOf(chain []*entity) string {
	if len(chain) > 0 && chain[len(chain)-1].Type == apiProduct {
		return chain[len(chain)-1].ID
	}
	return ""
}

// statusNames reads the statuses the workspace offers for an entity type, in Productboard's order.
func statusNames(ctx context.Context, c *client, entityType string) ([]string, error) {
	var out []string
	err := c.list(ctx, "/entities/fields/status/values", url.Values{"assignedEntityType[]": {entityType}}, nil, func(raw json.RawMessage) error {
		var v struct {
			Fields struct {
				Name                string   `json:"name"`
				AssignedEntityTypes []string `json:"assignedEntityTypes"`
			} `json:"fields"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("decoding a Productboard status: %w", err)
		}
		if len(v.Fields.AssignedEntityTypes) > 0 && !slices.Contains(v.Fields.AssignedEntityTypes, entityType) {
			return nil
		}
		if n := capText(oneLine(v.Fields.Name), maxStatusLength); n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading the %s statuses of the Productboard workspace: %w", entityType, err)
	}
	return out, nil
}

// matchStatus returns the workspace's own spelling of want, or "" when it offers no such status.
func matchStatus(statuses []string, want string) string {
	i := slices.IndexFunc(statuses, func(s string) bool { return strings.EqualFold(s, want) })
	if want == "" || i < 0 {
		return ""
	}
	return statuses[i]
}
