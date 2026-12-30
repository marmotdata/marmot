package figma

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// closedReason says what opens a text when Figma does not tell the token who may open its file.
const closedReason = "Figma does not tell this token who may open the file's project. Give the token the folders:read scope, or use one that sees only what everyone may and turn on include_limited."

// openMark is the statistic that tells Marmot that everybody may read the texts of an asset. It keeps those without it closed to search and assistants.
const openMark = "marmot.text.open"

const inviteOnly = "invite_only"

// openAudiences are the audiences of a project that take in everyone in the plan, or in the workspace that the team belongs to.
var openAudiences = []string{"plan_view", "plan_edit", "workspace_view", "workspace_edit"}

// openLinks are the link settings that let everyone in the organization open a file, whatever its project says.
var openLinks = []string{"view", "edit", "org_view", "org_edit"}

// audiences reads who may open each project of a team, by project ID. Version 2 of the API calls a project a folder. It is empty when the token may not read that.
func audiences(ctx context.Context, c *client, teamID string) (map[string]string, error) {
	var out struct {
		Folders []struct {
			ID       string `json:"id"`
			Audience string `json:"sharing_audience_control"`
		} `json:"folders"`
	}
	err := c.get(ctx, "/v2/teams/"+url.PathEscape(teamID)+"/folders", nil, &out)
	switch statusOf(err) {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading who may open the projects of Figma team %s: %w", teamID, err)
	}
	of := map[string]string{}
	for _, f := range out.Folders {
		of[f.ID] = f.Audience
	}
	return of, nil
}

// letGo names the invite-only projects that were left out. Marmot keeps what a run finds none of, unless the run names it: an attach-only asset that no other source describes is withdrawn with what it held. It carries the MRN alone.
func (b *builder) letGo(ctx context.Context) {
	if len(b.left) == 0 {
		return
	}
	log.Info().Int("projects", len(b.left)).Msg("Left out invite-only projects. Turn on include_limited to catalog them")
	if !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	for _, id := range b.left {
		mrn := b.config.AssetMRN(projectType, provider, id)
		b.result.Assets = append(b.result.Assets, pluginsdk.Asset{MRN: &mrn, Type: projectType, Providers: []string{provider}, AttachOnly: true})
	}
}

// sayWhoMaySee marks the texts that everybody may see, and says on the asset of any other what opens it.
func (b *builder) sayWhoMaySee() {
	closed := map[string]bool{}
	for _, d := range b.result.Documentation {
		if b.open[d.MRN] {
			b.result.Statistics = append(b.result.Statistics, pluginsdk.Statistic{AssetMRN: d.MRN, MetricName: openMark, Value: 1})
		} else {
			closed[d.MRN] = true
		}
	}
	if len(closed) == 0 {
		return
	}
	for i := range b.result.Assets {
		if closed[*b.result.Assets[i].MRN] {
			b.result.Assets[i].Metadata["text_closed_reason"] = closedReason
		}
	}
	log.Warn().Int("texts", len(closed)).Msg("Search and assistants leave some descriptions closed, as Figma does not tell this token who may open their files. The metadata of each asset says what opens it")
}

// projectOpen reports whether everyone may open what a project holds. A project that the config names counts as open.
func (b *builder) projectOpen(id, audience string) bool {
	return b.config.IncludeLimited || slices.Contains(b.config.Projects, id) || slices.Contains(openAudiences, audience)
}
