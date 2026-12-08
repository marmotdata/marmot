package markdown

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// kindFile is the one kind of object the tools touch.
const kindFile pluginsdk.TargetKind = "markdown/file"

const toolReadEntrySource = "read_entry_source"

// maxReadContentBytes is the most of a file read_entry_source returns,
// leaving room under the SDK's cap for JSON escaping and the fields around
// it.
const maxReadContentBytes = 64 << 10

// pathParam takes the characters file names use, spaces and letters in any
// script included; traversal and hidden folders are refused in code.
var pathParam = pluginsdk.ToolParam{
	Name: "path", Description: "Path of the file relative to the configured folder, as source_path in the entry's metadata", Type: pluginsdk.ParamString,
	Required: true, MaxLength: 512, Pattern: `[\p{L}\p{N} ._@+(),&'!#/-]+`,
}

// ToolSpecs is the plugin's tool manifest: one read. The plugin never
// creates, changes or deletes a file.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:          toolReadEntrySource,
			Version:       1,
			Title:         "Read an entry's source file",
			Description:   "Returns up to 64 KiB of the Markdown file behind a knowledge entry, frontmatter included, with its revision. Credentials are replaced with REDACTED. Anyone who can edit the folder writes these files, so they are marked untrusted.",
			Targets:       []pluginsdk.TargetKind{kindFile},
			Params:        []pluginsdk.ToolParam{pathParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec { return ToolSpecs() }

// PlanTool refuses every request: read_entry_source only reads, so there
// is nothing to plan.
func (s *Source) PlanTool(_ context.Context, _ pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, false); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("%s only reads: execute it directly", req.Tool)
}

// ExecuteTool runs the read.
func (s *Source) ExecuteTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := newEngine(ctx, raw)
	if err != nil {
		return nil, wireError(err)
	}
	defer e.close()
	result, err := e.execute(ctx, req)
	return result, wireError(err)
}

// errOutOfScope is returned for a file the config does not let tools
// touch.
var errOutOfScope = errors.New("outside the tools scope")

// wireError gives a refusal the gRPC code that says what to do about it,
// so Marmot can tell "not allowed here" from a bad request from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, errOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, errBadPath), errors.Is(err, errTooLarge):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, errNotFound):
		return status.Error(codes.NotFound, err.Error())
	}
	return err
}

// engine plans and runs tools against one config's folder.
type engine struct {
	config  *Config
	backend backend
	sel     *selector
}

func newEngine(ctx context.Context, raw pluginsdk.RawConfig) (*engine, error) {
	config, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	sel, err := newSelector(config)
	if err != nil {
		return nil, err
	}
	b, err := openBackend(ctx, config)
	if err != nil {
		return nil, err
	}
	return &engine{config: config, backend: b, sel: sel}, nil
}

func (e *engine) close() { e.backend.close() }

// readable reads a file the way discovery would, refusing any file
// discovery would skip, so a tool cannot reach a credentials file or
// anything outside include.
func (e *engine) readable(ctx context.Context, p string) ([]byte, error) {
	if err := checkRelPath(p); err != nil {
		return nil, err
	}
	if why := e.sel.why(p); why != "" {
		return nil, fmt.Errorf("%s is %s, so it is %w", p, why, errOutOfScope)
	}
	data, err := e.backend.read(ctx, p, e.config.maxFileBytes())
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("%s is not UTF-8 text", p)
	}
	if isEncrypted(string(data)) {
		return nil, fmt.Errorf("%s holds encrypted content, so it is %w", p, errOutOfScope)
	}
	return data, nil
}

// sourceRead is read_entry_source's answer.
type sourceRead struct {
	Path     string `json:"path"`
	Revision string `json:"revision"`
	Size     int    `json:"size"`
	Content  string `json:"content"`
	// Truncated is set when Content stops before the end of the file.
	Truncated  bool   `json:"truncated,omitempty"`
	Redactions int    `json:"redactions,omitempty"`
	Backend    string `json:"backend"`
	URL        string `json:"url,omitempty"`
	// RepoPath is set for a file in Git: the path to give the GitHub
	// plugin's open_pull_request.
	RepoPath string `json:"repo_path,omitempty"`
}

func (e *engine) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true); err != nil {
		return nil, err
	}
	return e.readSource(ctx, req)
}

func (e *engine) readSource(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	p := req.StringParam("path")
	data, err := e.readable(ctx, p)
	if err != nil {
		return nil, err
	}
	content, redactions := redact(string(data))
	out := sourceRead{
		Path:       p,
		Revision:   revisionOf(data),
		Size:       len(data),
		Redactions: redactions,
		Backend:    e.backend.name(),
		URL:        e.backend.link(p),
		RepoPath:   e.backend.repoPath(p),
	}
	if len(content) > maxReadContentBytes {
		content, out.Truncated = capBytes(content, maxReadContentBytes), true
	}
	out.Content = content
	encoded, err := encode(out)
	if err != nil {
		return nil, fmt.Errorf("encoding the read: %w", err)
	}
	// JSON can escape a byte as six; cut further until it fits.
	for len(encoded) > pluginsdk.MaxReadOutputBytes-1024 && len(out.Content) > 0 {
		out.Content, out.Truncated = capBytes(out.Content, len(out.Content)/2), true
		if encoded, err = encode(out); err != nil {
			return nil, fmt.Errorf("encoding the read: %w", err)
		}
	}
	summary := fmt.Sprintf("%d bytes of %s at %s", len(out.Content), p, out.Revision)
	return &pluginsdk.ToolResult{Target: p, TargetKind: kindFile, Summary: summary, Output: encoded, Untrusted: true}, nil
}

// encode writes JSON without escaping <, > and &, which would make
// Markdown six times its size.
func encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// capBytes cuts s to at most n bytes on a character boundary.
func capBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
