package box

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The tools search files and apply or remove enterprise metadata and classification labels on files, only under the folders tools.folders lists, and metadata only from the templates tools.templates lists. Nothing else is changed: no tool touches content, sharing, collaborations, comments or versions.

// kindFile is the target kind, for policy to scope tools by what they touch.
const kindFile pluginsdk.TargetKind = "box/file"

// Tool names.
const (
	toolSearchFiles       = "search_files"
	toolApplyMetadata     = "apply_metadata"
	toolRemoveMetadata    = "remove_metadata"
	toolSetClassification = "set_classification"
)

const (
	// maxValuesJSON is the longest set of metadata values a tool takes, and so the largest instance remove_metadata can put back.
	maxValuesJSON      = 4096
	defaultSearchLimit = 20
	maxSearchLimit     = 50
	maxSearchQuery     = 200
	// maxSnippet caps a description a search returns.
	maxSnippet = 1 << 10
)

var (
	fileParam     = pluginsdk.ToolParam{Name: "file_id", Description: "ID of the Box file, from its URL in Box", Type: pluginsdk.ParamString, Required: true, MaxLength: 20, Pattern: `[0-9]{1,20}`}
	templateParam = pluginsdk.ToolParam{Name: "template_key", Description: "Key of the enterprise metadata template, such as contractInfo", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: `[A-Za-z0-9_-]{1,64}`}
)

// ToolSpecs is the plugin's tool manifest.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolSearchFiles, Version: 1, Title: "Search files",
			Description: "Searches the files under the folders tools may read, by name, description and content, and returns each match's ID, name, path, description and classification. Names and descriptions are written by Box users.",
			Targets:     []pluginsdk.TargetKind{kindFile},
			Params: []pluginsdk.ToolParam{
				{Name: "query", Description: "Words to search for", Type: pluginsdk.ParamString, Required: true, MaxLength: maxSearchQuery},
				{Name: "folder_id", Description: "Search only under this folder, one tools may read. Leave empty to search under all of them", Type: pluginsdk.ParamString, MaxLength: 20, Pattern: `[0-9]{1,20}`},
				{Name: "limit", Description: "How many files to return, from 1 to 50. Defaults to 20", Type: pluginsdk.ParamInt, Min: 1, Max: maxSearchLimit},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolApplyMetadata, Version: 1, Title: "Apply metadata to a file",
			Description: "Applies an allowed enterprise metadata template to a file under a folder tools may change, with the values given. Refused when the file already carries the template. Undone by removing it.",
			Targets:     []pluginsdk.TargetKind{kindFile},
			Params: []pluginsdk.ToolParam{fileParam, templateParam,
				{Name: "values", Description: `The template's values as a JSON object keyed by field key, such as {"status": "Signed", "amount": 1200}. Dates are RFC 3339 strings, and a multi-select field takes a list of its options`, Type: pluginsdk.ParamString, Required: true, MaxLength: maxValuesJSON},
			},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolRemoveMetadata,
		},
		{
			Name: toolRemoveMetadata, Version: 1, Title: "Remove metadata from a file",
			Description: "Removes an allowed enterprise metadata template, with its values, from a file under a folder tools may change, only if the values have not changed since the plan. Undone by applying it again with the same values.",
			Targets:     []pluginsdk.TargetKind{kindFile}, Params: []pluginsdk.ToolParam{fileParam, templateParam},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolApplyMetadata,
		},
		{
			Name: toolSetClassification, Version: 1, Title: "Set a file's classification",
			Description: "Sets the security classification label of a file under a folder tools may change, or removes it when no classification is given, only if it has not changed since the plan. Box Shield policies tied to labels may then change who can open or share the file. Undone by setting the previous label back.",
			Targets:     []pluginsdk.TargetKind{kindFile},
			Params: []pluginsdk.ToolParam{fileParam,
				{Name: "classification", Description: "The label to set, as the enterprise names it, such as Confidential. Leave empty to remove the file's label", Type: pluginsdk.ParamString, MaxLength: 256},
			},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolSetClassification,
		},
	}
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a folder or template the tools config does not list.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotReady is returned when the target is not in a state the tool can act on.
	ErrNotReady = errors.New("not in a state this tool can act on")
	// ErrInvalid is returned for values a template does not take.
	ErrInvalid = errors.New("not values this template takes")
)

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec { return ToolSpecs() }

// PlanTool previews a write without changing anything.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := s.engine(ctx, rawConfig, req)
	if err != nil {
		return nil, wireError(err)
	}
	st, err := e.plan(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	return st.plan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.engine(ctx, rawConfig, req)
	if err != nil {
		return nil, wireError(err)
	}
	result, err := e.execute(ctx, req)
	return result, wireError(err)
}

type engine struct {
	config *Config
	client *client
}

func (s *Source) engine(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*engine, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The run that asked is stamped on every call, so Box's event log, which records each call's app and client details, traces a change back to it.
	c, err := newClient(ctx, config, s, "marmot-plugin-box ("+req.Origin+")")
	if err != nil {
		return nil, err
	}
	return &engine{config: config, client: c}, nil
}

// fingerprint is a precondition over the state a plan looked at.
func fingerprint(parts ...any) string {
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// state is what a write looked at, and the plan made from it.
type state struct {
	plan *pluginsdk.ToolPlan
	file *item
	// values are what apply_metadata will write, or what remove_metadata removes.
	values map[string]any
	// previous is the file's classification when the plan was made, and exists whether it had one.
	previous string
	exists   bool
}

// inScope reports whether an item lies under a folder tools may touch.
func (e *engine) inScope(ancestors []string, self string) bool {
	for _, allowed := range e.config.Tools.Folders {
		if allowed == self || slices.Contains(ancestors, allowed) {
			return true
		}
	}
	return false
}

// file reads a file and checks it lies under an allowed folder.
func (e *engine) file(ctx context.Context, id string) (*item, error) {
	if len(e.config.Tools.Folders) == 0 {
		return nil, fmt.Errorf("%w: tools.folders allows no folder", ErrOutOfScope)
	}
	f, err := getItem(ctx, e.client, "file", id, fileFields)
	if err != nil {
		return nil, err
	}
	if f.Type != "file" || f.ID != id {
		return nil, status.Error(codes.NotFound, "file "+id+" not found")
	}
	if f.ItemStatus != "" && f.ItemStatus != "active" {
		return nil, fmt.Errorf("file %s is in the trash: %w", id, ErrNotReady)
	}
	if !e.inScope(f.ancestors(), "") {
		return nil, fmt.Errorf("%w: file %s is not under a folder in tools.folders", ErrOutOfScope, id)
	}
	return f, nil
}

func (e *engine) templateAllowed(key string) error {
	if !slices.Contains(e.config.Tools.Templates, key) {
		return fmt.Errorf("%w: template %s is not in tools.templates", ErrOutOfScope, key)
	}
	return nil
}

func fileTarget(id string) string { return "file/" + id }

// plan reads the state a write depends on and returns the plan with what execute needs.
func (e *engine) plan(ctx context.Context, req pluginsdk.ToolRequest) (*state, error) {
	id := req.StringParam("file_id")
	switch req.Tool {
	case toolApplyMetadata, toolRemoveMetadata:
		key := req.StringParam("template_key")
		if err := e.templateAllowed(key); err != nil {
			return nil, err
		}
		f, err := e.file(ctx, id)
		if err != nil {
			return nil, err
		}
		t, err := getTemplate(ctx, e.client, key)
		if err != nil {
			return nil, err
		}
		current, err := getInstance(ctx, e.client, id, key)
		if err != nil {
			return nil, err
		}
		name := oneLine(t.DisplayName)
		if name == "" {
			name = key
		}
		fileName := oneLine(f.Name)
		if req.Tool == toolApplyMetadata {
			if current != nil {
				return nil, fmt.Errorf("%s already carries %s; remove it first: %w", fileName, name, ErrNotReady)
			}
			values, err := checkValues(t, req.StringParam("values"))
			if err != nil {
				return nil, err
			}
			return &state{file: f, values: values, plan: &pluginsdk.ToolPlan{
				Target: fileTarget(id), TargetKind: kindFile,
				Summary:      "Apply " + name + " to " + fileName,
				After:        mustJSON(map[string]any{"template": key, "values": values}),
				Diff:         diffValues(nil, values),
				Precondition: fingerprint(req.Tool, id, f.ETag, key, "absent", values),
			}}, nil
		}
		if current == nil {
			return nil, status.Error(codes.NotFound, fileName+" does not carry "+name)
		}
		if len(mustJSON(current.Values)) > maxValuesJSON {
			return nil, fmt.Errorf("the %s values on %s are longer than %d bytes, more than a tool can put back: %w", name, fileName, maxValuesJSON, ErrNotReady)
		}
		return &state{file: f, values: current.Values, plan: &pluginsdk.ToolPlan{
			Target: fileTarget(id), TargetKind: kindFile,
			Summary:      "Remove " + name + " from " + fileName,
			Before:       mustJSON(map[string]any{"template": key, "values": current.Values}),
			Diff:         diffValues(current.Values, nil),
			Precondition: fingerprint(req.Tool, id, f.ETag, key, current.Version, current.Values),
		}}, nil

	case toolSetClassification:
		f, err := e.file(ctx, id)
		if err != nil {
			return nil, err
		}
		want := strings.TrimSpace(req.StringParam("classification"))
		if want != "" {
			field, err := classificationOptions(ctx, e.client)
			if err != nil {
				return nil, err
			}
			if !slices.Contains(field.optionKeys(), want) {
				return nil, fmt.Errorf("%w: the enterprise has no classification %q", ErrInvalid, want)
			}
		}
		current, err := getInstance(ctx, e.client, id, classificationTemplate)
		if err != nil {
			return nil, err
		}
		st := &state{file: f}
		var version int64
		if current != nil {
			st.exists = true
			st.previous, _ = current.Values[classificationField].(string)
			version = current.Version
		}
		fileName := oneLine(f.Name)
		if st.previous == want {
			if want == "" {
				return nil, fmt.Errorf("%s has no classification: %w", fileName, ErrNotReady)
			}
			return nil, fmt.Errorf("%s is already classified %s: %w", fileName, want, ErrNotReady)
		}
		summary := "Classify " + fileName + " as " + want
		if want == "" {
			summary = "Remove the classification " + st.previous + " from " + fileName
		}
		st.plan = &pluginsdk.ToolPlan{
			Target: fileTarget(id), TargetKind: kindFile,
			Summary:      summary,
			Before:       mustJSON(map[string]any{"classification": st.previous}),
			After:        mustJSON(map[string]any{"classification": want}),
			Diff:         "- " + st.previous + "\n+ " + want + "\n",
			Precondition: fingerprint(req.Tool, id, f.ETag, st.exists, version, st.previous, want),
			Warnings:     []string{"Box Shield policies tied to classification labels may change who can open, download or share the file."},
		}
		return st, nil
	}
	return nil, status.Error(codes.InvalidArgument, "tool "+req.Tool+" has no plan")
}

func (e *engine) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if req.Tool == toolSearchFiles {
		return e.search(ctx, req)
	}
	st, err := e.plan(ctx, req)
	if err != nil {
		return nil, err
	}
	if st.plan.Precondition != req.Precondition {
		return nil, ErrStale
	}
	id := req.StringParam("file_id")
	result := &pluginsdk.ToolResult{Target: st.plan.Target, TargetKind: st.plan.TargetKind, Before: st.plan.Before, After: st.plan.After}
	switch req.Tool {
	case toolApplyMetadata:
		key := req.StringParam("template_key")
		if err := e.client.do(ctx, http.MethodPost, "/2.0/files/"+id+"/metadata/enterprise/"+key, st.values, nil); err != nil {
			if statusOf(err) == http.StatusConflict {
				return nil, ErrStale
			}
			return nil, fmt.Errorf("applying the metadata: %w", err)
		}
		result.Summary = "Applied " + key + " to " + oneLine(st.file.Name)
		result.Undo = &pluginsdk.ToolRequest{Tool: toolRemoveMetadata, Params: map[string]any{"file_id": id, "template_key": key}}
	case toolRemoveMetadata:
		key := req.StringParam("template_key")
		if err := e.client.do(ctx, http.MethodDelete, "/2.0/files/"+id+"/metadata/enterprise/"+key, nil, nil); err != nil {
			if statusOf(err) == http.StatusNotFound {
				return nil, ErrStale
			}
			return nil, fmt.Errorf("removing the metadata: %w", err)
		}
		result.Summary = "Removed " + key + " from " + oneLine(st.file.Name)
		result.Undo = &pluginsdk.ToolRequest{Tool: toolApplyMetadata, Params: map[string]any{"file_id": id, "template_key": key, "values": string(mustJSON(st.values))}}
	case toolSetClassification:
		want := strings.TrimSpace(req.StringParam("classification"))
		path := "/2.0/files/" + id + "/metadata/enterprise/" + classificationTemplate
		var err error
		switch {
		case want == "":
			err = e.client.do(ctx, http.MethodDelete, path, nil, nil)
		case !st.exists:
			err = e.client.do(ctx, http.MethodPost, path, map[string]any{classificationField: want}, nil)
		default:
			_, err = e.client.send(ctx, request{method: http.MethodPut, path: path, rawType: "application/json-patch+json",
				body: []map[string]any{{"op": "replace", "path": "/" + classificationField, "value": want}}})
		}
		if err != nil {
			if s := statusOf(err); s == http.StatusConflict || s == http.StatusNotFound {
				return nil, ErrStale
			}
			return nil, fmt.Errorf("setting the classification: %w", err)
		}
		result.Summary = "Classified " + oneLine(st.file.Name) + " as " + want
		if want == "" {
			result.Summary = "Removed the classification from " + oneLine(st.file.Name)
		}
		undo := map[string]any{"file_id": id}
		if st.previous != "" {
			undo["classification"] = st.previous
		}
		result.Undo = &pluginsdk.ToolRequest{Tool: toolSetClassification, Params: undo}
	}
	return result, nil
}

// checkValues parses the values a tool was given and checks each against the template's field: its key exists, and its value has the field's type and is one of its options.
func checkValues(t *template, raw string) (map[string]any, error) {
	var values map[string]any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&values); err != nil || values == nil {
		return nil, fmt.Errorf("%w: values must be a JSON object", ErrInvalid)
	}
	if dec.More() {
		return nil, fmt.Errorf("%w: values must be one JSON object", ErrInvalid)
	}
	if len(values) == 0 {
		return nil, fmt.Errorf("%w: give at least one value", ErrInvalid)
	}
	fields := map[string]*templateField{}
	for i := range t.Fields {
		fields[t.Fields[i].Key] = &t.Fields[i]
	}
	out := map[string]any{}
	for k, v := range values {
		f, ok := fields[k]
		if !ok {
			return nil, fmt.Errorf("%w: the template has no field %q", ErrInvalid, k)
		}
		checked, err := checkValue(f, v)
		if err != nil {
			return nil, fmt.Errorf("%w: field %q: %s", ErrInvalid, k, err.Error())
		}
		out[k] = checked
	}
	return out, nil
}

func checkValue(f *templateField, v any) (any, error) {
	switch f.Type {
	case "string":
		s, ok := v.(string)
		if !ok {
			return nil, errors.New("takes a string")
		}
		return s, nil
	case "float", "integer":
		n, ok := v.(json.Number)
		if !ok {
			return nil, errors.New("takes a number")
		}
		x, err := n.Float64()
		if err != nil || math.IsInf(x, 0) || math.IsNaN(x) {
			return nil, errors.New("takes a number")
		}
		if f.Type == "integer" && x != math.Trunc(x) {
			return nil, errors.New("takes a whole number")
		}
		return x, nil
	case "date":
		s, ok := v.(string)
		if !ok {
			return nil, errors.New("takes an RFC 3339 date")
		}
		d, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return nil, errors.New("takes an RFC 3339 date")
		}
		return d.UTC().Format("2006-01-02T15:04:05.000Z"), nil
	case "enum":
		s, ok := v.(string)
		if !ok || !slices.Contains(f.optionKeys(), s) {
			return nil, fmt.Errorf("takes one of %s", strings.Join(f.optionKeys(), ", "))
		}
		return s, nil
	case "multiSelect":
		list, ok := v.([]any)
		if !ok {
			return nil, errors.New("takes a list of options")
		}
		out := make([]string, 0, len(list))
		for _, x := range list {
			s, ok := x.(string)
			if !ok || !slices.Contains(f.optionKeys(), s) {
				return nil, fmt.Errorf("takes options from %s", strings.Join(f.optionKeys(), ", "))
			}
			out = append(out, s)
		}
		return out, nil
	}
	return nil, fmt.Errorf("is a %s field, which tools do not set", f.Type)
}

// diffValues renders a change of metadata values, one field per line.
func diffValues(before, after map[string]any) string {
	var b strings.Builder
	for _, side := range []struct {
		sign string
		m    map[string]any
	}{{"- ", before}, {"+ ", after}} {
		keys := make([]string, 0, len(side.m))
		for k := range side.m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b.WriteString(side.sign + k + ": " + capText(string(mustJSON(side.m[k])), 512) + "\n")
		}
	}
	return b.String()
}

// search runs a Box search bounded to the folders tools may read, and drops any result outside them.
func (e *engine) search(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if len(e.config.Tools.Folders) == 0 {
		return nil, fmt.Errorf("%w: tools.folders allows no folder", ErrOutOfScope)
	}
	folders := e.config.Tools.Folders
	if f := req.StringParam("folder_id"); f != "" {
		if !slices.Contains(e.config.Tools.Folders, f) {
			return nil, fmt.Errorf("%w: folder %s is not in tools.folders", ErrOutOfScope, f)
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
	q := url.Values{
		"query":               {query},
		"type":                {"file"},
		"ancestor_folder_ids": {strings.Join(folders, ",")},
		"limit":               {strconv.FormatInt(limit, 10)},
		"fields":              {"id,type,name,description,extension,path_collection,parent,classification,item_status"},
	}
	var out struct {
		Entries []item `json:"entries"`
	}
	if err := e.client.do(ctx, http.MethodGet, "/2.0/search?"+q.Encode(), nil, &out); err != nil {
		return nil, fmt.Errorf("searching: %w", err)
	}
	type match struct {
		ID             string `json:"id"`
		Name           string `json:"name"`
		Path           string `json:"path"`
		Extension      string `json:"extension,omitempty"`
		Description    string `json:"description,omitempty"`
		Classification string `json:"classification,omitempty"`
		URL            string `json:"url"`
	}
	matches := []match{}
	for i := range out.Entries {
		it := &out.Entries[i]
		if it.Type != "file" || !idPattern.MatchString(it.ID) || (it.ItemStatus != "" && it.ItemStatus != "active") {
			continue
		}
		inFolders := false
		for _, a := range it.ancestors() {
			inFolders = inFolders || slices.Contains(folders, a)
		}
		if !inFolders || int64(len(matches)) >= limit {
			continue
		}
		matches = append(matches, match{
			ID: it.ID, Name: oneLine(it.Name), Path: it.path(), Extension: strings.ToLower(it.Extension),
			Description: capText(oneLine(it.Description), maxSnippet), Classification: it.classification(),
			URL: "https://app.box.com/file/" + it.ID,
		})
	}
	return &pluginsdk.ToolResult{
		Target: "search", TargetKind: kindFile,
		Summary:   fmt.Sprintf("%d files match", len(matches)),
		Output:    mustJSON(map[string]any{"files": matches}),
		Untrusted: true,
	}, nil
}

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" from "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrNotReady), errors.Is(err, errConnectionNotExchanged):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, ErrInvalid):
		return status.Error(codes.InvalidArgument, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusConflict, http.StatusPreconditionFailed, http.StatusBadRequest:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}
