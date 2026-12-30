package notion

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

// closedReason says what opens a text read with a token that sees all its owner may, since Notion does not say who else may see a page.
const closedReason = "The token reads everything one person may see in Notion, and Notion does not say who else may see the page. Use the secret of an internal integration, which reads only the pages shared with it, or turn on include_limited if everyone may see what this person sees."

// openMark is the statistic that tells Marmot that everybody may read the texts of an asset. It keeps those without it closed to search and assistants.
const openMark = "marmot.text.open"

// chosenOnly reports whether the token was given its pages one by one. An internal integration belongs to the workspace and reads only what is shared with it, and through Connect to Notion a person picks the pages. A personal access token reads all that its owner may.
func chosenOnly(ctx context.Context, c *client, config *Config) (bool, error) {
	if config.IncludeLimited || config.Connection != "" {
		return true, nil
	}
	// Who the owner is, is not decoded.
	var me struct {
		Bot struct {
			Owner struct {
				Type string `json:"type"`
			} `json:"owner"`
		} `json:"bot"`
	}
	var refused *apiError
	if err := c.do(ctx, http.MethodGet, "/v1/users/me", nil, &me); errors.As(err, &refused) && refused.Status == http.StatusForbidden {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("reading what kind of token this is: %w", err)
	}
	return me.Bot.Owner.Type == "workspace", nil
}
