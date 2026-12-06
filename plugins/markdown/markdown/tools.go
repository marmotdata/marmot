package markdown

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what propose_edit may change, on top of what the
// SilverBullet token itself may do. It is the runner's own config, so a
// caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Paths        []string `json:"paths,omitempty" description:"Glob patterns of files propose_edit may change, relative to the folder, such as runbooks/**. Empty allows none; read_entry_source needs no entry here"`
	MaxFileBytes int      `json:"max_file_bytes,omitempty" description:"Largest file, in bytes, propose_edit may leave behind, up to 1 MiB" default:"262144"`
}

const (
	defaultToolMaxFileBytes = 256 << 10
	toolMaxFileBytesCeiling = 1 << 20
	// maxEdits is the manifest's number of edit slots. It is fixed so the
	// manifest's digest is too.
	maxEdits = 3
	// maxReadContentBytes is the most of a file read_entry_source returns,
	// leaving room under the SDK's cap for JSON escaping and the fields
	// around it.
	maxReadContentBytes = 64 << 10
)

func (c *ToolsConfig) validate() error {
	if _, err := compileGlobs(c.Paths); err != nil {
		return fmt.Errorf("tools.paths: %w", err)
	}
	if c.MaxFileBytes < 0 || c.MaxFileBytes > toolMaxFileBytesCeiling {
		return fmt.Errorf("tools.max_file_bytes must be between 1 and %d", toolMaxFileBytesCeiling)
	}
	return nil
}

// The nested tools section gets no defaults from the SDK, so zero means
// the default here.
func (c *ToolsConfig) maxFileBytes() int {
	if c.MaxFileBytes == 0 {
		return defaultToolMaxFileBytes
	}
	return c.MaxFileBytes
}

func (c *ToolsConfig) writable(p string) bool {
	globs, err := compileGlobs(c.Paths)
	return err == nil && anyMatch(globs, p)
}

// kindFile is the one kind of object the tools touch.
const kindFile pluginsdk.TargetKind = "markdown/file"

const (
	toolReadEntrySource = "read_entry_source"
	toolProposeEdit     = "propose_edit"
)

// pathParam takes the characters page names use, spaces and letters in any
// script included; traversal and hidden folders are refused in code.
var pathParam = pluginsdk.ToolParam{
	Name: "path", Description: "Path of the file relative to the configured folder, as source_path in the entry's metadata", Type: pluginsdk.ParamString,
	Required: true, MaxLength: 512, Pattern: `[\p{L}\p{N} ._@+(),&'!#/-]+`,
}

// ToolSpecs is the plugin's tool manifest: one read and one reversible
// write. The write only replaces exact passages of an existing file in a
// SilverBullet space; it never creates, renames or deletes a file, and
// never writes to Git, S3 or a local folder.
func ToolSpecs() []pluginsdk.ToolSpec {
	params := []pluginsdk.ToolParam{
		pathParam,
		{Name: "base_revision", Description: "The revision read_entry_source returned. When set, the edit is refused if the file has changed since that read", Type: pluginsdk.ParamString, MaxLength: 71, Pattern: `sha256:[0-9a-f]{64}`},
	}
	for i := 1; i <= maxEdits; i++ {
		params = append(params,
			pluginsdk.ToolParam{
				Name: fmt.Sprintf("old_%d", i), Description: fmt.Sprintf("Text edit %d replaces, which must occur exactly once in the file. It may span lines: to insert lines, give the line they follow and that line with the new ones after it", i),
				Type: pluginsdk.ParamString, Required: i == 1, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true,
			},
			pluginsdk.ToolParam{
				Name: fmt.Sprintf("new_%d", i), Description: fmt.Sprintf("Text that replaces old_%d, which may span lines. Empty removes it", i),
				Type: pluginsdk.ParamString, Required: i == 1, MaxLength: pluginsdk.MaxStringParamLength, Multiline: true,
			},
		)
	}
	return []pluginsdk.ToolSpec{
		{
			Name:          toolReadEntrySource,
			Version:       1,
			Title:         "Read an entry's source file",
			Description:   "Returns up to 64 KiB of the Markdown file behind a knowledge entry, frontmatter included, with its revision for propose_edit. Credentials are replaced with REDACTED. Anyone who can edit the folder writes these files, so they are marked untrusted.",
			Targets:       []pluginsdk.TargetKind{kindFile},
			Params:        []pluginsdk.ToolParam{pathParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:    toolProposeEdit,
			Version: 1,
			Title:   "Edit an entry's source file",
			Description: "Replaces up to three exact passages of an existing Markdown file in a SilverBullet space and saves it, only if the file is unchanged since the plan (and since base_revision, when given). Files in Git are changed through the GitHub plugin's open_pull_request instead. " +
				"Undone by the same tool with the passages swapped back, which restores the previous content exactly.",
			Targets:       []pluginsdk.TargetKind{kindFile},
			Params:        params,
			Reversibility: pluginsdk.ReversibilityReversible,
			// One existing file, restorable byte for byte, and only within
			// tools.paths.
			Risk:    pluginsdk.RiskBounded,
			Inverse: toolProposeEdit,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec { return ToolSpecs() }

// PlanTool previews an edit without changing anything.
func (s *Source) PlanTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := newEngine(ctx, raw)
	if err != nil {
		return nil, wireError(err)
	}
	defer e.close()
	plan, err := e.plan(ctx, req)
	return plan, wireError(err)
}

// ExecuteTool runs the read, or an edit against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := newEngine(ctx, raw)
	if err != nil {
		return nil, wireError(err)
	}
	defer e.close()
	result, err := e.execute(ctx, req)
	return result, wireError(err)
}

var (
	// errOutOfScope is returned for a file the config does not let tools
	// touch.
	errOutOfScope = errors.New("outside the tools scope")
	// errReadOnlyBackend is returned for an edit to a folder the plugin
	// only reads.
	errReadOnlyBackend = errors.New("read-only here")
)

// wireError gives a refusal the gRPC code that says what to do about it,
// so Marmot can tell "plan it again" from "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, errStale):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, errOutOfScope), errors.Is(err, errReadOnlyBackend):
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
	// Editable says whether propose_edit may change this file.
	Editable bool `json:"editable"`
}

func (e *engine) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true); err != nil {
		return nil, err
	}
	if req.Tool == toolReadEntrySource {
		return e.readSource(ctx, req)
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	if p.revision != req.Precondition {
		return nil, fmt.Errorf("%s %w (planned at %s, now %s)", p.path, errStale, req.Precondition, p.revision)
	}
	// prepare has refused every backend but SilverBullet.
	sb := e.backend.(*silverBullet)
	if err := sb.write(ctx, p.path, []byte(p.after), p.revision, req.Origin); err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target:     p.target,
		TargetKind: kindFile,
		Summary:    p.summary,
		Before:     revisionJSON(p.revision, len(p.before)),
		After:      revisionJSON(revisionOf([]byte(p.after)), len(p.after)),
		Undo:       &pluginsdk.ToolRequest{Tool: toolProposeEdit, Params: editParams(p.path, p.undo)},
		Warnings:   p.warnings,
	}, nil
}

func (e *engine) plan(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, false); err != nil {
		return nil, err
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	// The diff shows context lines from the file, which may hold a
	// credential the edit does not touch.
	diff, _ := redact(unifiedDiff(p.path, p.before, p.after, p.hunks))
	return &pluginsdk.ToolPlan{
		Target:       p.target,
		TargetKind:   kindFile,
		Summary:      p.summary,
		Before:       revisionJSON(p.revision, len(p.before)),
		After:        revisionJSON(revisionOf([]byte(p.after)), len(p.after)),
		Diff:         diff,
		Precondition: p.revision,
		Warnings:     p.warnings,
	}, nil
}

func revisionJSON(revision string, size int) json.RawMessage {
	data, _ := json.Marshal(map[string]any{"revision": revision, "bytes": size})
	return data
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
		Editable:   e.backend.name() == backendSilverBullet && e.config.Tools.writable(p),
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

// prepared is an edit worked out against the file as it is now.
type prepared struct {
	path, target, summary string
	revision              string
	before, after         string
	hunks                 []hunk
	undo                  []edit
	warnings              []string
}

func (e *engine) prepare(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	p := req.StringParam("path")
	if err := checkRelPath(p); err != nil {
		return nil, err
	}
	if _, ok := e.backend.(*silverBullet); !ok {
		hint := ""
		if rp := e.backend.repoPath(p); rp != "" {
			hint = " with path " + rp
		}
		return nil, fmt.Errorf("this folder is read from %s, so it is %w: propose the change through the GitHub plugin's open_pull_request%s", e.backend.name(), errReadOnlyBackend, hint)
	}
	// Refused before anything is read.
	if !e.config.Tools.writable(p) {
		return nil, fmt.Errorf("%s is %w: allow it in tools.paths", p, errOutOfScope)
	}
	edits, err := editsOf(req)
	if err != nil {
		return nil, err
	}
	data, err := e.readable(ctx, p)
	if err != nil {
		return nil, err
	}
	before := string(data)
	revision := revisionOf(data)
	if base := req.StringParam("base_revision"); base != "" && base != revision {
		return nil, fmt.Errorf("%s %w (read at %s, now %s)", p, errStale, base, revision)
	}
	for i, ed := range edits {
		if n := newCredentials(ed.new, before); n > 0 {
			return nil, fmt.Errorf("new_%d holds %d credential(s); knowledge is readable by everyone who can view the catalog, so keep secrets in a secret store and link to it", i+1, n)
		}
	}
	after, hunks, err := applyEdits(before, edits)
	if err != nil {
		if errors.Is(err, errNoMatch) && containsRedacted(edits) {
			err = fmt.Errorf("%w; the passage holds a credential read_entry_source showed as REDACTED, which this tool cannot edit", err)
		}
		return nil, fmt.Errorf("%s at %s: %w", p, revision, err)
	}
	if after == before {
		return nil, fmt.Errorf("the edits leave %s unchanged", p)
	}
	if len(after) > e.config.Tools.maxFileBytes() {
		return nil, fmt.Errorf("%s would be %d bytes, above this runner's tools.max_file_bytes of %d", p, len(after), e.config.Tools.maxFileBytes())
	}
	// The undo is worked out now, so an edit that could not be taken back
	// within the tool's bounds is refused before it happens.
	undo, err := undoEdits(before, after, hunks)
	if err != nil {
		return nil, fmt.Errorf("%s: %w; make the edit smaller", p, err)
	}
	prep := &prepared{
		path:     p,
		target:   e.backend.link(p),
		summary:  fmt.Sprintf("Edit %d passage(s) of %s in SilverBullet", len(edits), p),
		revision: revision,
		before:   before,
		after:    after,
		hunks:    hunks,
		undo:     undo,
	}
	if _, err := parseDocument(after); err != nil {
		prep.warnings = append(prep.warnings, fmt.Sprintf("after the edit the file no longer parses (%v), so the next discovery will skip it", err))
	}
	return prep, nil
}

func containsRedacted(edits []edit) bool {
	for _, ed := range edits {
		if strings.Contains(ed.old, redacted) {
			return true
		}
	}
	return false
}

// editsOf reads the filled edit slots, in order.
func editsOf(req pluginsdk.ToolRequest) ([]edit, error) {
	var edits []edit
	for i := 1; i <= maxEdits; i++ {
		o, okOld := req.Params[fmt.Sprintf("old_%d", i)]
		n, okNew := req.Params[fmt.Sprintf("new_%d", i)]
		if !okOld && !okNew {
			continue
		}
		if !okOld || !okNew {
			return nil, fmt.Errorf("edit %d needs old_%d and new_%d together", i, i, i)
		}
		ed := edit{old: o.(string), new: n.(string)}
		if ed.old == "" {
			return nil, fmt.Errorf("old_%d is empty: an edit replaces text that is already in the file", i)
		}
		if ed.old == ed.new {
			return nil, fmt.Errorf("edit %d changes nothing", i)
		}
		edits = append(edits, ed)
	}
	if len(edits) == 0 {
		return nil, fmt.Errorf("give at least old_1 and new_1")
	}
	return edits, nil
}

func editParams(p string, edits []edit) map[string]any {
	params := map[string]any{"path": p}
	for i, ed := range edits {
		params[fmt.Sprintf("old_%d", i+1)] = ed.old
		params[fmt.Sprintf("new_%d", i+1)] = ed.new
	}
	return params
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
