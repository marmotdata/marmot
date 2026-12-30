package figma

import (
	"net/http"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInviteOnlyProjectsAreLeftOut(t *testing.T) {
	const project, button = "mrn://asset/project/figma@prod/2001", "mrn://asset/component-set/figma@prod/setbutton"
	setLink := func(link string) func(*fake) {
		return func(f *fake) { f.audience["2001"], f.files["LIB1"]["link_access"] = "", link }
	}
	for name, tc := range map[string]struct {
		change     func(*fake)
		extra      map[string]any
		gone, open bool
	}{
		"open to the organization":      {change: func(*fake) {}, open: true},
		"a project for everyone":        {change: func(f *fake) { setLink("inherit")(f); f.audience["2001"] = "plan_view" }, open: true},
		"a project for the workspace":   {change: func(f *fake) { setLink("inherit")(f); f.audience["2001"] = "workspace_view" }},
		"invite only":                   {change: func(f *fake) { f.audience["2001"] = inviteOnly }, gone: true},
		"invite only but named":         {change: func(f *fake) { f.audience["2001"] = inviteOnly }, extra: map[string]any{"projects": []any{"2001", "2002"}}, open: true},
		"invite only, asked, but named": {change: func(f *fake) { setLink("inherit")(f); f.audience["2001"] = inviteOnly }, extra: map[string]any{"projects": []any{"2001", "2002"}}},
		"invite only but included":      {change: func(f *fake) { f.audience["2001"] = inviteOnly }, extra: map[string]any{"include_limited": true}, open: true},
		"a file open by its link":       {change: setLink("org_view"), open: true},
		"a file that asks its project":  {change: setLink("inherit")},
		"an audience nobody knows":      {change: func(f *fake) { setLink("inherit")(f); f.audience["2001"] = "someone" }},
		"a token that may not ask": {change: func(f *fake) {
			setLink("inherit")(f)
			f.fail["/v2/teams/1001/folders"] = http.StatusForbidden
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			tc.change(f)
			result := discover(t, f, tc.extra)
			assets := byMRN(result)
			assert.Contains(t, assets, "mrn://asset/project/figma@prod/2002")
			if tc.gone {
				assert.NotContains(t, assets, project)
				assert.NotContains(t, assets, button)
				assert.Empty(t, result.Documentation)
				assert.NotContains(t, f.paths(), "GET /v1/projects/2001/files")
				return
			}
			assert.Contains(t, assets, project)
			assert.Equal(t, button, result.Documentation[0].MRN)
			assert.Equal(t, tc.open, assets[button].Description != nil)
			if tc.open {
				assert.Len(t, result.Documentation, 1)
				assert.Equal(t, []pluginsdk.Statistic{{AssetMRN: button, MetricName: "marmot.text.open", Value: 1}}, result.Statistics)
				assert.NotContains(t, assets[button].Metadata, "text_closed_reason")
			} else {
				assert.Empty(t, result.Statistics)
				assert.Contains(t, assets[button].Metadata["text_closed_reason"], "include_limited")
			}
		})
	}
}

func TestAnOutageWhileAskingFailsTheRun(t *testing.T) {
	f := newFake(t)
	f.fail["/v2/teams/1001/folders"] = http.StatusInternalServerError
	_, err := f.source().Discover(t.Context(), pluginsdk.RawConfig{"token": testToken, "teams": []any{"1001"}})
	require.ErrorContains(t, err, "who may open the projects of Figma team 1001")
}
