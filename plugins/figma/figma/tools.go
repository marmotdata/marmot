package figma

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may read and change, on top of what the token itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Files []string `json:"files,omitempty" label:"Files tools may use" description:"Keys of the library files whose components tools may read and whose dev resources they may add and remove. Empty allows nothing."`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	if len(c.Files) > maxConfigListSize {
		return fmt.Errorf("tools.files takes at most %d file keys", maxConfigListSize)
	}
	for _, k := range c.Files {
		if !fileKeyPattern.MatchString(k) {
			return fmt.Errorf("tools.files: %q is not a Figma file key", k)
		}
	}
	return nil
}

func (c *ToolsConfig) allowed(fileKey string) bool {
	return slices.Contains(c.Files, fileKey)
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindComponent   pluginsdk.TargetKind = "figma/component"
	kindDevResource pluginsdk.TargetKind = "figma/devresource"
	kindFile        pluginsdk.TargetKind = "figma/file"
)

// Tool names and bounds.
const (
	toolGetComponent      = "get_component"
	toolAddDevResource    = "add_dev_resource"
	toolDeleteDevResource = "delete_dev_resource"

	fileKeyChars       = `[A-Za-z0-9]{1,64}`
	componentKeyChars  = `[A-Za-z0-9]{1,128}`
	devResourceIDChars = `[A-Za-z0-9:_.-]{1,128}`
	maxLinkNameLength  = 255
	maxLinkURLLength   = 1024
	maxDescriptionOut  = 8192
	// maxLinksOut bounds the links get_component returns, so its output stays under the SDK's cap.
	maxLinksOut = 100
)

var (
	fileKeyParam = pluginsdk.ToolParam{
		Name: "file_key", Description: "Key of the library file, the part of its URL after /design/ or /file/", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: fileKeyChars,
	}
	componentKeyParam = pluginsdk.ToolParam{
		Name: "component_key", Description: "Key of a published component or component set in that file", Type: pluginsdk.ParamString, Required: true, MaxLength: 128, Pattern: componentKeyChars,
	}
)

// ToolSpecs is the plugin's tool manifest. The writes add and remove Dev Mode links on published components and component sets, each only in a file the runner allows; neither changes a design, a component or a style. The read returns one component and changes nothing.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolAddDevResource,
			Version:     1,
			Title:       "Link a component to code",
			Description: "Adds a Dev Mode resource to a published component or component set in an allowed file: a named link to a URL such as the component's code, story or ticket. Undone by deleting the link.",
			Targets:     []pluginsdk.TargetKind{kindComponent},
			Params: []pluginsdk.ToolParam{
				fileKeyParam,
				componentKeyParam,
				{Name: "name", Description: "Name the link shows in Dev Mode, such as Button.tsx", Type: pluginsdk.ParamString, Required: true, MaxLength: maxLinkNameLength},
				{Name: "url", Description: "Address the link opens, starting with https://", Type: pluginsdk.ParamString, Required: true, MaxLength: maxLinkURLLength},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteDevResource,
		},
		{
			Name:        toolDeleteDevResource,
			Version:     1,
			Title:       "Remove a link to code",
			Description: "Deletes one Dev Mode resource from a published component or component set in an allowed file. Undone by adding a link with the same name and URL to the same component.",
			Targets:     []pluginsdk.TargetKind{kindDevResource},
			Params: []pluginsdk.ToolParam{
				fileKeyParam,
				{Name: "dev_resource_id", Description: "ID of the dev resource, as get_component returns it", Type: pluginsdk.ParamString, Required: true, MaxLength: 128, Pattern: devResourceIDChars},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAddDevResource,
		},
		{
			Name:          toolGetComponent,
			Version:       1,
			Title:         "Read a component",
			Description:   "Returns one published component or component set of an allowed file: name, description, page, frame, component set, when it was created and last published, and its Dev Mode resources with their IDs, names and URLs. Names, descriptions and links are text people wrote.",
			Targets:       []pluginsdk.TargetKind{kindComponent},
			Params:        []pluginsdk.ToolParam{fileKeyParam, componentKeyParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a file the runner's config does not let tools use.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrState refuses a change the target's state does not allow, such as adding a link the component already has.
	ErrState = errors.New("not in a state that allows this")
)

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" from "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrState):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusBadRequest:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}

// engine plans and executes the plugin's tools.
type engine struct {
	c      *client
	config *Config
}

func (s *Source) newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	c, err := s.newAPIClient(ctx, config, fmt.Sprintf("marmot-plugin-figma/tools (origin %s)", origin))
	if err != nil {
		return nil, err
	}
	return &engine{c: c, config: config}, nil
}

// PlanTool previews a write without changing anything.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, false); err != nil {
		return nil, err
	}
	e, err := s.newEngine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	before, after, err := marshalPair(p.before, p.after)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolPlan{
		Target: p.target, TargetKind: p.kind, Summary: p.summary,
		Before: before, After: after, Precondition: p.precondition, Warnings: p.warnings,
	}, nil
}

// ExecuteTool runs the read, or a write only if its target is still in the state its plan saw. Figma has no conditional writes, so the check is a fresh read just before the write.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	spec, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true)
	if err != nil {
		return nil, err
	}
	e, err := s.newEngine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	if spec.ReadOnly() {
		result, err := e.getComponent(ctx, req)
		return result, wireError(err)
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	if p.precondition != req.Precondition {
		return nil, wireError(fmt.Errorf("%s %w", p.target, ErrStale))
	}
	afterState, undo, err := p.run(ctx)
	if err != nil {
		return nil, wireError(err)
	}
	before, after, err := marshalPair(p.before, afterState)
	if err != nil {
		// The change has happened; failing now would report it as not.
		before, after = nil, nil
	}
	return &pluginsdk.ToolResult{
		Target: p.target, TargetKind: p.kind, Summary: p.summary,
		Before: before, After: after, Undo: undo, Warnings: p.warnings,
	}, nil
}

func marshalPair(before, after any) (json.RawMessage, json.RawMessage, error) {
	b, err := json.Marshal(before)
	if err != nil {
		return nil, nil, err
	}
	a, err := json.Marshal(after)
	if err != nil {
		return nil, nil, err
	}
	return b, a, nil
}

// prepared is what a write would do, worked out against live state.
type prepared struct {
	target       string
	kind         pluginsdk.TargetKind
	summary      string
	before       any
	after        any
	precondition string
	warnings     []string
	// run makes the change; only ExecuteTool calls it.
	run func(ctx context.Context) (after any, undo *pluginsdk.ToolRequest, err error)
}

func (e *engine) prepare(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	switch req.Tool {
	case toolAddDevResource:
		return e.addDevResource(ctx, req)
	case toolDeleteDevResource:
		return e.deleteDevResource(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

// scopedFile refuses a file the runner does not allow, before anything is read.
func (e *engine) scopedFile(fileKey string) error {
	if !e.config.Tools.allowed(fileKey) {
		return fmt.Errorf("file %s is %w: allow it in tools.files", fileKey, ErrOutOfScope)
	}
	return nil
}

// findComponent returns the published component or component set with this key in the file, and which of the two it is.
func (e *engine) findComponent(ctx context.Context, fileKey, key string) (*component, string, error) {
	lib, err := readLibrary(ctx, e.c, fileKey)
	if err != nil {
		return nil, "", err
	}
	for i := range lib.Components {
		if lib.Components[i].Key == key {
			return &lib.Components[i], componentType, nil
		}
	}
	for i := range lib.Sets {
		if lib.Sets[i].Key == key {
			return &lib.Sets[i], componentSetType, nil
		}
	}
	return nil, "", status.Errorf(codes.NotFound, "file %s publishes no component or component set with key %s", fileKey, key)
}

// componentByNode returns the published component or component set at this node of the file.
func (e *engine) componentByNode(ctx context.Context, fileKey, nodeID string) (*component, error) {
	lib, err := readLibrary(ctx, e.c, fileKey)
	if err != nil {
		return nil, err
	}
	for _, list := range [][]component{lib.Components, lib.Sets} {
		for i := range list {
			if list[i].NodeID == nodeID {
				return &list[i], nil
			}
		}
	}
	return nil, nil
}

// linkSummary is a dev resource as tools show it.
type linkSummary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

func nodeLinks(all []devResource, nodeID string) []linkSummary {
	var out []linkSummary
	for _, r := range all {
		if r.NodeID == nodeID {
			out = append(out, linkSummary{ID: r.ID, Name: oneLine(r.Name), URL: strings.TrimSpace(r.URL)})
		}
	}
	slices.SortFunc(out, func(a, b linkSummary) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// linksState digests a node's links, so a write refuses to run when they changed after its plan.
func linksState(links []linkSummary) string {
	h := sha256.New()
	for _, l := range links {
		fmt.Fprintf(h, "%s\x00%s\x00%s\x00", l.ID, l.Name, l.URL)
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// checkLinkURL accepts an absolute http or https URL on one line, without credentials.
func checkLinkURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || oneLine(s) != s {
		return "", status.Errorf(codes.InvalidArgument, "url %q must be an http or https address without credentials", capText(oneLine(raw), 200))
	}
	return s, nil
}

func (e *engine) addDevResource(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	fileKey, key := req.StringParam("file_key"), req.StringParam("component_key")
	if err := e.scopedFile(fileKey); err != nil {
		return nil, err
	}
	link, err := checkLinkURL(req.StringParam("url"))
	if err != nil {
		return nil, err
	}
	name := oneLine(req.StringParam("name"))
	if name == "" {
		return nil, status.Error(codes.InvalidArgument, "name must not be empty")
	}
	cp, kind, err := e.findComponent(ctx, fileKey, key)
	if err != nil {
		return nil, err
	}
	all, err := readDevResources(ctx, e.c, fileKey)
	if err != nil {
		return nil, err
	}
	links := nodeLinks(all, cp.NodeID)
	if slices.ContainsFunc(links, func(l linkSummary) bool { return l.URL == link }) {
		return nil, fmt.Errorf("%s %q already links to %s: %w", strings.ToLower(kind), oneLine(cp.Name), link, ErrState)
	}
	p := &prepared{
		target:       "component/" + cp.Key,
		kind:         kindComponent,
		summary:      fmt.Sprintf("Link %s %q in file %s to %s as %q", strings.ToLower(kind), oneLine(cp.Name), fileKey, link, name),
		before:       map[string]any{"dev_resources": links},
		after:        map[string]any{"name": name, "url": link},
		precondition: "node:" + cp.NodeID + "/links:" + linksState(links),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		body := map[string]any{"dev_resources": []map[string]string{{"name": name, "url": link, "file_key": fileKey, "node_id": cp.NodeID}}}
		var out struct {
			LinksCreated []devResource `json:"links_created"`
			Errors       []struct {
				Error string `json:"error"`
			} `json:"errors"`
		}
		if err := e.c.write(ctx, http.MethodPost, "/v1/dev_resources", body, &out); err != nil {
			return nil, nil, err
		}
		if len(out.LinksCreated) == 0 {
			msg := "no reason given"
			if len(out.Errors) > 0 {
				msg = capText(oneLine(out.Errors[0].Error), maxErrorMessage)
			}
			return nil, nil, fmt.Errorf("Figma created no dev resource: %s", msg)
		}
		created := out.LinksCreated[0]
		undo := &pluginsdk.ToolRequest{Tool: toolDeleteDevResource, Params: map[string]any{"file_key": fileKey, "dev_resource_id": created.ID}}
		return linkSummary{ID: created.ID, Name: oneLine(created.Name), URL: created.URL}, undo, nil
	}
	return p, nil
}

func (e *engine) deleteDevResource(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	fileKey, id := req.StringParam("file_key"), req.StringParam("dev_resource_id")
	if err := e.scopedFile(fileKey); err != nil {
		return nil, err
	}
	all, err := readDevResources(ctx, e.c, fileKey)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(all, func(r devResource) bool { return r.ID == id })
	if i < 0 {
		return nil, status.Errorf(codes.NotFound, "file %s has no dev resource %s", fileKey, id)
	}
	res := all[i]
	cp, err := e.componentByNode(ctx, fileKey, res.NodeID)
	if err != nil {
		return nil, err
	}
	if cp == nil {
		// The undo adds the link back to a component by key, so only links on published components can be removed.
		return nil, fmt.Errorf("dev resource %s is on node %s, which is not a published component or component set, so it is %w", id, res.NodeID, ErrOutOfScope)
	}
	link := linkSummary{ID: res.ID, Name: oneLine(res.Name), URL: strings.TrimSpace(res.URL)}
	p := &prepared{
		target:       "dev_resource/" + res.ID,
		kind:         kindDevResource,
		summary:      fmt.Sprintf("Remove the link %q to %s from %q in file %s", link.Name, link.URL, oneLine(cp.Name), fileKey),
		before:       link,
		precondition: "component:" + cp.Key + "/link:" + linksState([]linkSummary{link}),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		if err := e.c.write(ctx, http.MethodDelete, filePath(fileKey)+"/dev_resources/"+url.PathEscape(res.ID), nil, nil); err != nil {
			return nil, nil, err
		}
		params := map[string]any{"file_key": fileKey, "component_key": cp.Key, "name": capText(link.Name, maxLinkNameLength), "url": link.URL}
		var undo *pluginsdk.ToolRequest
		if link.Name != "" && len(link.URL) <= maxLinkURLLength {
			undo = &pluginsdk.ToolRequest{Tool: toolAddDevResource, Params: params}
		}
		return map[string]string{"deleted": res.ID}, undo, nil
	}
	return p, nil
}

// componentOut is what get_component returns.
type componentOut struct {
	Key          string        `json:"key"`
	Kind         string        `json:"kind"`
	Name         string        `json:"name"`
	Description  string        `json:"description,omitempty"`
	FileKey      string        `json:"file_key"`
	NodeID       string        `json:"node_id"`
	Page         string        `json:"page,omitempty"`
	Frame        string        `json:"frame,omitempty"`
	ComponentSet string        `json:"component_set,omitempty"`
	CreatedAt    string        `json:"created_at,omitempty"`
	UpdatedAt    string        `json:"updated_at,omitempty"`
	DevResources []linkSummary `json:"dev_resources"`
	// MoreDevResources says the component has more links than the output holds.
	MoreDevResources bool `json:"more_dev_resources,omitempty"`
}

// getComponent answers the read tool. Names, descriptions and links are written by people, so the output is marked untrusted.
func (e *engine) getComponent(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	fileKey, key := req.StringParam("file_key"), req.StringParam("component_key")
	if err := e.scopedFile(fileKey); err != nil {
		return nil, err
	}
	cp, kind, err := e.findComponent(ctx, fileKey, key)
	if err != nil {
		return nil, err
	}
	all, err := readDevResources(ctx, e.c, fileKey)
	if err != nil {
		return nil, err
	}
	out := componentOut{
		Key: cp.Key, Kind: kind, Name: oneLine(cp.Name), Description: capText(strings.TrimSpace(stripControl(cp.Description)), maxDescriptionOut),
		FileKey: fileKey, NodeID: cp.NodeID, CreatedAt: cp.CreatedAt, UpdatedAt: cp.UpdatedAt, DevResources: nodeLinks(all, cp.NodeID),
	}
	if out.DevResources == nil {
		out.DevResources = []linkSummary{}
	}
	if len(out.DevResources) > maxLinksOut {
		out.DevResources, out.MoreDevResources = out.DevResources[:maxLinksOut], true
	}
	if f := cp.ContainingFrame; f != nil {
		out.Page, out.Frame = oneLine(f.PageName), oneLine(f.Name)
		if f.ContainingComponentSet != nil {
			out.ComponentSet = oneLine(f.ContainingComponentSet.Name)
		}
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	target := "component/" + cp.Key
	return &pluginsdk.ToolResult{Target: target, TargetKind: kindComponent, Summary: "Read " + target, Output: raw, Untrusted: true}, nil
}
