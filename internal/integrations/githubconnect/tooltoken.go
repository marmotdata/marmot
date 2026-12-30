package githubconnect

import (
	"context"
	"net/http"
)

// Reason is why a connection gives a tool call no token.
type Reason string

const (
	// ReasonConnectAgain is a connection that no longer works, or one from before connections named who made them.
	ReasonConnectAgain Reason = "connect_again"
	// ReasonPersonLost is a private repository that whoever connected GitHub can no longer read.
	ReasonPersonLost Reason = "person_lost"
	// ReasonNotConnected is a repository that is not part of the connection.
	ReasonNotConnected Reason = "not_connected"
	// ReasonNotChosen is a private repository nobody chose for tools.
	ReasonNotChosen Reason = "not_chosen"
	// ReasonAppLacks is an App that does not ask for a permission the tool needs, and ReasonNotAccepted an account that has not accepted it yet.
	ReasonAppLacks    Reason = "app_lacks"
	ReasonNotAccepted Reason = "not_accepted"
	// ReasonUnsupported is a provider that gives tools no tokens, or a tool that is given none.
	ReasonUnsupported Reason = "unsupported"
	// ReasonOnlyReads is a tool that makes changes, which a connection never allows.
	ReasonOnlyReads Reason = "only_reads"
	// ReasonLimited is GitHub, or Marmot on its behalf, taking no more for a while.
	ReasonLimited Reason = "limited"
	// ReasonNoAnswer is GitHub not answering, or answering that something is wrong there.
	ReasonNoAnswer Reason = "no_answer"
)

// Passes reports whether a reason goes away by itself, so that asking again later is all there is to do.
func (r Reason) Passes() bool { return r == ReasonLimited || r == ReasonNoAnswer }

// ToolCall is one call of a GitHub tool, as the server sent it.
type ToolCall struct {
	Pipeline, Tool string
	// Owner is the pipeline's own setting and Repo the name the call asks for.
	Owner, Repo string
	// Chosen are the ids of the private repositories somebody chose for tools.
	Chosen []int64
}

// ToolToken is a token for one tool call.
type ToolToken struct {
	Token
	// Revoke ends the token and returns at once. Calling it again does nothing.
	Revoke func()
}

// ToolRepository is a repository of a connection, for somebody to choose from.
type ToolRepository struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Private bool   `json:"private"`
}

// ToolsNow is what somebody switched on for a pipeline: the tools that read, and the private repositories they may read.
type ToolsNow struct {
	Tools  []string
	Chosen []ToolRepository
}

// ToolProblem is why some of what is switched on reads nothing, or less. Repo is the repository it is about, by name, empty for all of them.
type ToolProblem struct {
	*Error
	Repo string
}

// ToolProvider is a Provider whose tokens can be narrowed to one repository and one tool.
type ToolProvider interface {
	// CheckTool fails with an *Error for a call that would be given no token. Beside no error, less says what the call has to do without, nil when that is nothing.
	CheckTool(ctx context.Context, grant string, call ToolCall) (less *Error, err error)
	// ToolToken gives the call a token of its own.
	ToolToken(ctx context.Context, grant string, call ToolCall) (*ToolToken, error)
	// ToolRepositories lists what a connection covers that tools could read.
	ToolRepositories(ctx context.Context, grant string) ([]ToolRepository, error)
	// ToolProblems says what is in the way of what is switched on, before anybody asks for it.
	ToolProblems(ctx context.Context, grant string, now ToolsNow) []ToolProblem
}

func refusal(reason Reason, message string) *Error {
	return &Error{Op: "tool token", Status: http.StatusForbidden, Message: message, Reason: reason}
}

// connectionOf is the grant in a decrypted config that signs in through a connection, held to the same API address as Inject.
func connectionOf(config map[string]any) (string, error) {
	var grant string
	for _, k := range configKeys(config, ConnectionKey) {
		s, ok := config[k].(string)
		if !ok || (grant != "" && s != "" && s != grant) {
			return "", refusal(ReasonConnectAgain, "the GitHub connection cannot be read; connect to GitHub again")
		}
		if s != "" {
			grant = s
		}
	}
	if grant == "" || grant == mask {
		return "", refusal(ReasonConnectAgain, "the pipeline holds no GitHub connection; connect to GitHub again")
	}
	if !talksToGitHub(config) {
		return "", refusal(ReasonUnsupported, errOtherAPI.Error())
	}
	return grant, nil
}

// setting is a text setting in whichever spelling the plugin would read, or false when two spellings disagree.
func setting(config map[string]any, name string) (string, bool) {
	var out string
	for i, k := range configKeys(config, name) {
		s, ok := config[k].(string)
		if !ok || (i > 0 && s != out) {
			return "", false
		}
		out = s
	}
	return out, true
}

func (p *Providers) toolProvider(grant string) (ToolProvider, error) {
	pr := p.For(grant)
	if pr == nil {
		return nil, refusal(ReasonConnectAgain, "this Marmot cannot use the GitHub connection; connect to GitHub again")
	}
	tp, ok := pr.(ToolProvider)
	if !ok {
		return nil, refusal(ReasonUnsupported, "this kind of GitHub connection cannot be limited to one repository, so tools cannot use it; use an access token instead")
	}
	return tp, nil
}

func (p *Providers) toolCall(config map[string]any, call ToolCall) (ToolProvider, string, ToolCall, error) {
	grant, err := connectionOf(config)
	if err != nil {
		return nil, "", call, err
	}
	var ok bool
	if call.Owner, ok = setting(config, ownerKey); !ok || call.Owner == "" {
		return nil, "", call, refusal(ReasonNotConnected, "the pipeline names no GitHub owner")
	}
	tp, err := p.toolProvider(grant)
	return tp, grant, call, err
}

// CheckTool fails with an *Error for a call that would be given no token on a pipeline with this decrypted config, which says who the owner is. less is ToolProvider's.
func (p *Providers) CheckTool(ctx context.Context, config map[string]any, call ToolCall) (less *Error, err error) {
	tp, grant, call, err := p.toolCall(config, call)
	if err != nil {
		return nil, err
	}
	return tp.CheckTool(ctx, grant, call)
}

// ToolToken gives one call on a pipeline with this decrypted config a token of its own.
func (p *Providers) ToolToken(ctx context.Context, config map[string]any, call ToolCall) (*ToolToken, error) {
	tp, grant, call, err := p.toolCall(config, call)
	if err != nil {
		return nil, err
	}
	return tp.ToolToken(ctx, grant, call)
}

// ToolRepositories lists the repositories a decrypted config's connection covers.
func (p *Providers) ToolRepositories(ctx context.Context, config map[string]any) ([]ToolRepository, error) {
	grant, err := connectionOf(config)
	if err != nil {
		return nil, err
	}
	tp, err := p.toolProvider(grant)
	if err != nil {
		return nil, err
	}
	return tp.ToolRepositories(ctx, grant)
}

// ToolProblems says what is in the way of what is switched on for a pipeline with this decrypted config. It is nil for a connection that gives nothing, which ToolRepositories says.
func (p *Providers) ToolProblems(ctx context.Context, config map[string]any, now ToolsNow) []ToolProblem {
	grant, err := connectionOf(config)
	if err != nil {
		return nil
	}
	tp, err := p.toolProvider(grant)
	if err != nil {
		return nil
	}
	return tp.ToolProblems(ctx, grant, now)
}

// SetToolToken puts a call's token in its own copy of a config, in place of the connection.
func SetToolToken(config map[string]any, token, appSlug string) {
	SetConfigKey(config, TokenKey, token)
	DeleteConfigKey(config, ConnectionKey)
	DeleteConfigKey(config, appSlugKey)
	if appSlug != "" {
		config[appSlugKey] = appSlug
	}
}
