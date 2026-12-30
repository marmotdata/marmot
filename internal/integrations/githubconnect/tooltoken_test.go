package githubconnect

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// toolPrefixProvider is a prefixProvider that also gives tools tokens.
type toolPrefixProvider struct {
	prefixProvider
	calls []ToolCall
}

func (p *toolPrefixProvider) CheckTool(_ context.Context, _ string, call ToolCall) (*Error, error) {
	p.calls = append(p.calls, call)
	return nil, nil
}

func (p *toolPrefixProvider) ToolProblems(context.Context, string, ToolsNow) []ToolProblem {
	return []ToolProblem{{Error: &Error{Reason: ReasonPersonLost}}}
}

func (p *toolPrefixProvider) ToolToken(_ context.Context, _ string, call ToolCall) (*ToolToken, error) {
	p.calls = append(p.calls, call)
	return &ToolToken{Token: Token{Value: "ghs_for-one-call"}, Revoke: func() {}}, nil
}

func (p *toolPrefixProvider) ToolRepositories(context.Context, string) ([]ToolRepository, error) {
	return []ToolRepository{{ID: 10, Name: "a", Private: true}}, nil
}

// Every road to a tool's token and to the names of repositories holds a config to the same rules.
func TestAToolCallIsGivenATokenOnlyForGitHubItself(t *testing.T) {
	ctx := context.Background()
	const grant = "mga1.cGF5bG9hZA.bWFj"
	for name, tc := range map[string]struct {
		config map[string]any
		reason Reason
		owner  string
	}{
		"as the form saves it":            {map[string]any{"connection": grant, "owner": "acme"}, "", "acme"},
		"with GitHub's own address":       {map[string]any{"connection": grant, "owner": "acme", "base_url": "https://api.github.com/"}, "", "acme"},
		"in another spelling":             {map[string]any{"Connection": grant, "OWNER": "acme"}, "", "acme"},
		"for another server":              {map[string]any{"connection": grant, "owner": "acme", "base_url": "https://git.example"}, ReasonUnsupported, ""},
		"for one spelt differently":       {map[string]any{"connection": grant, "owner": "acme", "ba\u017fe_url": "https://git.example"}, ReasonUnsupported, ""},
		"beside GitHub's address":         {map[string]any{"connection": grant, "owner": "acme", "base_url": "", "BASE_URL": "https://git.example"}, ReasonUnsupported, ""},
		"with an address that is no text": {map[string]any{"connection": grant, "owner": "acme", "base_url": 7}, ReasonUnsupported, ""},
		"with two grants":                 {map[string]any{"connection": grant, "Connection": "mga1.b3RoZXI.bWFj", "owner": "acme"}, ReasonConnectAgain, ""},
		"with the mask":                   {map[string]any{"connection": mask, "owner": "acme"}, ReasonConnectAgain, ""},
		"with no grant":                   {map[string]any{"owner": "acme"}, ReasonConnectAgain, ""},
		"with a grant of nobody's":        {map[string]any{"connection": "zzz1.a.b", "owner": "acme"}, ReasonConnectAgain, ""},
		"with one that cannot be limited": {map[string]any{"connection": testGrant, "owner": "acme"}, ReasonUnsupported, ""},
		"with two owners":                 {map[string]any{"connection": grant, "owner": "acme", "Owner": "octo"}, ReasonNotConnected, ""},
		"with no owner":                   {map[string]any{"connection": grant}, ReasonNotConnected, ""},
	} {
		t.Run(name, func(t *testing.T) {
			app := &toolPrefixProvider{prefixProvider: prefixProvider{prefix: "mga1."}}
			p := &Providers{App: app, Fallback: &prefixProvider{prefix: "mgg1."}}
			call := ToolCall{Pipeline: "gh", Tool: "read_file", Owner: "whoever-asks-says-so", Repo: "a", Chosen: []int64{10}}
			_, tokenErr := p.ToolToken(ctx, tc.config, call)
			_, checkErr := p.CheckTool(ctx, tc.config, call)
			if tc.reason == "" {
				require.NoError(t, tokenErr)
				require.NoError(t, checkErr)
				call.Owner = tc.owner
				assert.Equal(t, []ToolCall{call, call}, app.calls)
				return
			}
			for _, err := range []error{tokenErr, checkErr} {
				var refused *Error
				require.ErrorAs(t, err, &refused)
				assert.Equal(t, tc.reason, refused.Reason)
				assert.NotContains(t, refused.Message, "mga1.")
			}
			assert.Empty(t, app.calls)
			if tc.reason != ReasonNotConnected {
				_, err := p.ToolRepositories(ctx, tc.config)
				var refused *Error
				require.ErrorAs(t, err, &refused)
				assert.Equal(t, tc.reason, refused.Reason)
			}
		})
	}
}

func TestSetToolTokenLeavesThePluginOneSignIn(t *testing.T) {
	config := map[string]any{"connection": testGrant, "CONNECTION": testGrant, "TOKEN": "", "App_Slug": "someone-else", "owner": "acme"}
	SetToolToken(config, testToken, "")
	assert.Equal(t, map[string]any{"token": testToken, "owner": "acme"}, config)
	SetToolToken(config, testToken, "marmot-acme")
	assert.Equal(t, "marmot-acme", config["app_slug"])
}
