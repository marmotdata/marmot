package dropbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The tools search and read documents, only under the folders tools.folders lists. They only read: no tool changes, shares, moves or deletes anything.

// kindFile is the target kind, for policy to scope tools by what they touch.
const kindFile pluginsdk.TargetKind = "dropbox/file"

// Tool names.
const (
	toolSearchFiles = "search_files"
	toolReadFile    = "read_file"
)

const (
	defaultSearchLimit = 20
	maxSearchLimit     = 50
	maxSearchQuery     = 200
	// maxSearchPages bounds how far a search reads on in place of the files it leaves out.
	maxSearchPages = 5
	// maxToolText caps the text read_file returns, well inside the SDK's bound on a read's output once encoded.
	maxToolText = 64 << 10
)

// folderParamPattern is a folder path as a tool or trigger parameter takes it.
const folderParamPattern = `/|(/[^/\x00-\x1f\x7f]+)+`

// ToolSpecs is the plugin's tool manifest.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolSearchFiles, Version: 1, Title: "Search files",
			Description: "Searches the files under the folders tools may read, by name and content, and returns each match's ID, name, path, extension and last change. Names are written by Dropbox users.",
			Targets:     []pluginsdk.TargetKind{kindFile},
			Params: []pluginsdk.ToolParam{
				{Name: "query", Description: "Words to search for", Type: pluginsdk.ParamString, Required: true, MaxLength: maxSearchQuery},
				{Name: "folder", Description: "Search only under this folder, one tools may read, such as /Policies. Leave empty to search under all of them", Type: pluginsdk.ParamString, MaxLength: 1024, Pattern: folderParamPattern},
				{Name: "limit", Description: "How many files to return, from 1 to 50. Defaults to 20", Type: pluginsdk.ParamInt, Min: 1, Max: maxSearchLimit},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolReadFile, Version: 1, Title: "Read a file",
			Description: "Returns the text of a Markdown, plain text or Paper document under a folder tools may read, up to 64 KiB, and says whether it was cut. The text is written by Dropbox users.",
			Targets:     []pluginsdk.TargetKind{kindFile},
			Params: []pluginsdk.ToolParam{
				{Name: "file_id", Description: "ID of the Dropbox file, such as id:a4ayc_80_OEAAAAAAAAAXw, as search_files returns it", Type: pluginsdk.ParamString, Required: true, MaxLength: 131, Pattern: `id:[A-Za-z0-9_-]{1,128}`},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
	}
}

var (
	// ErrOutOfScope is returned for a folder or file the tools config does not allow.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotFound is returned for a file or folder that is not there and, in the same words, for one that discovery leaves out.
	ErrNotFound = errors.New("not there to be read through Marmot. If you can open it in Dropbox, the connection may lack a permission: it needs files.metadata.read, files.content.read and sharing.read, and an account the folder is shared with. Marmot also leaves out what only some people may see")
	// ErrNotReady is returned when the target is not in a state the tool can act on.
	ErrNotReady = errors.New("not in a state this tool can act on")
)

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec { return ToolSpecs() }

// PlanTool is refused: every tool only reads, and a read has no plan.
func (s *Source) PlanTool(_ context.Context, _ pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	return nil, status.Error(codes.InvalidArgument, "tool "+req.Tool+" only reads and has no plan")
}

// ExecuteTool runs a read.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, wireError(err)
	}
	if len(config.Tools.Folders) == 0 {
		return nil, wireError(fmt.Errorf("%w: tools.folders allows no folder", ErrOutOfScope))
	}
	c, err := newClient(ctx, config, s, "marmot-plugin-dropbox ("+req.Origin+")")
	if err != nil {
		return nil, wireError(err)
	}
	if config.TeamSpace {
		if err := c.usePathRoot(ctx); err != nil {
			return nil, wireError(err)
		}
	}
	e := &engine{config: config, client: c}
	if e.limits, err = newLimits(ctx, config, c, config.Tools.Folders); err != nil {
		return nil, wireError(err)
	}
	var result *pluginsdk.ToolResult
	switch req.Tool {
	case toolSearchFiles:
		result, err = e.search(ctx, req)
	case toolReadFile:
		result, err = e.read(ctx, req)
	default:
		err = status.Error(codes.InvalidArgument, "unknown tool "+req.Tool)
	}
	return result, wireError(err)
}

type engine struct {
	config *Config
	client *client
	limits *limits
}

func notFound(kind, id string) error { return fmt.Errorf("%s %s: %w", kind, id, ErrNotFound) }

func notThere(err error) bool {
	return statusOf(err) == http.StatusConflict && strings.HasPrefix(summaryOf(err), "path/not_found")
}

// openFolder refuses a folder that is not there, or that discovery leaves out, unless the settings name it.
func (e *engine) openFolder(ctx context.Context, folder string) error {
	p := normalisePath(folder)
	if strings.ToLower(p) == e.limits.nearest(strings.ToLower(p)) {
		return nil
	}
	f, err := getMetadata(ctx, e.client, p)
	if err != nil && !notThere(err) {
		return err
	}
	if err != nil || f.Tag != "folder" {
		return notFound("folder", folder)
	}
	out, err := e.limits.leavesOut(ctx, f)
	if err == nil && out {
		return notFound("folder", folder)
	}
	return err
}

// inScope reports whether a lower-case path lies in or under a folder in folders.
func inScope(folders []string, pathLower string) bool {
	if pathLower == "" {
		return false
	}
	for _, f := range folders {
		allowed := strings.ToLower(normalisePath(f))
		if allowed == "" || pathLower == allowed || strings.HasPrefix(pathLower, allowed+"/") {
			return true
		}
	}
	return false
}

// folderAllowed reports whether a folder path is one of folders or lies under one; the root is allowed only when folders allows the whole account.
func folderAllowed(folders []string, folder string) bool {
	p := strings.ToLower(normalisePath(folder))
	if p != "" {
		return inScope(folders, p)
	}
	for _, f := range folders {
		if normalisePath(f) == "" {
			return true
		}
	}
	return false
}

// searchPage is how many matches come at once, whatever the caller asks for, so an answer does not depend on how many are left out.
const (
	searchPage   = 100
	stoppedEarly = "The search stopped early, so there may be more. Make the query narrower to see it."
)

type match struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Path      string `json:"path"`
	Extension string `json:"extension,omitempty"`
	Modified  string `json:"modified,omitempty"`
	URL       string `json:"url"`
}

func (e *engine) search(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	folders := e.config.Tools.Folders
	if f := req.StringParam("folder"); f != "" {
		if !folderAllowed(folders, f) {
			return nil, fmt.Errorf("%w: folder %s is not under a folder in tools.folders", ErrOutOfScope, f)
		}
		if err := e.openFolder(ctx, f); err != nil {
			return nil, err
		}
		folders = []string{f}
	}
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultSearchLimit
	}
	query := strings.TrimSpace(req.StringParam("query"))
	if query == "" {
		return nil, status.Error(codes.InvalidArgument, "give words to search for")
	}
	matches := []match{}
	var warnings []string
	seen, atOnce := map[string]bool{}, int64(folderReaders)
	for _, f := range folders {
		options := map[string]any{"max_results": searchPage, "file_status": "active", "filename_only": false}
		if p := normalisePath(f); p != "" {
			options["path"] = p
		}
		route, arg := "files/search_v2", map[string]any{"query": query, "options": options}
		for page := 1; ; page++ {
			var out struct {
				Matches []struct {
					Metadata struct {
						Metadata entry `json:"metadata"`
					} `json:"metadata"`
				} `json:"matches"`
				HasMore bool   `json:"has_more"`
				Cursor  string `json:"cursor"`
			}
			if err := e.client.rpc(ctx, route, arg, &out); err != nil {
				return nil, fmt.Errorf("searching: %w", err)
			}
			var hits []*entry
			for i := range out.Matches {
				it := &out.Matches[i].Metadata.Metadata
				if it.Tag == "file" && fileIDPattern.MatchString(it.ID) && !seen[it.ID] && inScope(e.config.Tools.Folders, it.PathLower) {
					seen[it.ID] = true
					hits = append(hits, it)
				}
			}
			// No more folders are looked up than for the places left, and more at a time only once some files were left out.
			for len(hits) > 0 && int64(len(matches)) < limit {
				some := hits[:min(int64(len(hits)), max(limit-int64(len(matches)), atOnce))]
				atOnce *= 2
				hits = hits[len(some):]
				if err := e.limits.readAbove(ctx, some); err != nil {
					return nil, err
				}
				for _, it := range some {
					leftOut, err := e.limits.leavesOut(ctx, it)
					if err != nil {
						return nil, err
					}
					if !leftOut && int64(len(matches)) < limit {
						matches = append(matches, match{ID: it.ID, Name: oneLine(it.Name), Path: oneLine(it.PathDisplay), Extension: it.extension(), Modified: it.ServerModified, URL: webURL("file", it.PathDisplay)})
					}
				}
			}
			if !out.HasMore || out.Cursor == "" || int64(len(matches)) >= limit {
				break
			}
			if page == maxSearchPages {
				warnings = []string{stoppedEarly}
				break
			}
			route, arg = "files/search/continue_v2", map[string]any{"cursor": out.Cursor}
		}
	}
	return &pluginsdk.ToolResult{
		Target: "search", TargetKind: kindFile,
		Summary:   fmt.Sprintf("%d files match", len(matches)),
		Output:    mustJSON(map[string]any{"files": matches}),
		Warnings:  warnings,
		Untrusted: true,
	}, nil
}

func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	id := req.StringParam("file_id")
	if !fileIDPattern.MatchString(id) {
		return nil, status.Error(codes.InvalidArgument, "file_id is not a Dropbox file ID")
	}
	f, err := getMetadata(ctx, e.client, id)
	if err != nil && !notThere(err) {
		return nil, err
	}
	if err != nil || f.Tag != "file" || f.ID != id || f.PathLower == "" {
		return nil, notFound("file", id)
	}
	if leftOut, err := e.limits.leavesOut(ctx, f); err != nil {
		return nil, err
	} else if leftOut {
		return nil, notFound("file", id)
	}
	if !inScope(e.config.Tools.Folders, f.PathLower) {
		return nil, fmt.Errorf("%w: file %s is not under a folder in tools.folders", ErrOutOfScope, id)
	}
	if !canReadText(f) {
		return nil, fmt.Errorf("%s is not a Markdown, plain text or Paper document: %w", oneLine(f.Name), ErrNotReady)
	}
	text, truncated, err := readText(ctx, e.client, f, maxToolText)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target: "file/" + id, TargetKind: kindFile,
		Summary:   fmt.Sprintf("Read %d bytes of text", len(text)),
		Output:    mustJSON(map[string]any{"id": id, "name": oneLine(f.Name), "path": oneLine(f.PathDisplay), "text": text, "truncated": truncated}),
		Untrusted: true,
	}, nil
}

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrNotReady), errors.Is(err, errConnectionNotExchanged):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	var v pluginsdk.ValidationErrors
	if errors.As(err, &v) {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusConflict:
		if strings.HasPrefix(summaryOf(err), "path/not_found") {
			return status.Error(codes.NotFound, err.Error())
		}
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}
