package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The file and merge request reads let a task look before it proposes a change. Like get_pipeline they need no entry in tools.projects. Limits are the GitHub plugin's.

const (
	maxReadFileBytes = 64 << 10
	maxListFiles     = 500
	// maxListEntries bounds the entries read to find those files, since GitLab lists directories among them.
	maxListEntries = 2000
	// readOutputBudget leaves room under the SDK's cap for the fields around a file's content.
	readOutputBudget     = pluginsdk.MaxReadOutputBytes - 4<<10
	maxMergeRequestFiles = 100
	maxPatchBytes        = 16 << 10
	maxReadBodyBytes     = 16 << 10
	maxMRPipelines       = 20
)

var refParam = pluginsdk.ToolParam{
	Name: "ref", Description: "Branch, tag or commit to read. Defaults to the default branch", Type: pluginsdk.ParamString, MaxLength: 255, Pattern: refChars,
}

func repositoryReadSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolReadFile,
			Version:     1,
			Title:       "Read a file",
			Description: "Returns up to 64 KiB of a text file from a project at a branch, tag or commit. File contents are written by anyone who can push, so they are marked untrusted.",
			Targets:     []pluginsdk.TargetKind{kindFile},
			Params: []pluginsdk.ToolParam{
				projectParam,
				{Name: "path", Description: "Path of the file", Type: pluginsdk.ParamString, Required: true, MaxLength: 512, Pattern: pathChars},
				refParam,
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolListFiles,
			Version:     1,
			Title:       "List files",
			Description: "Returns the paths of files under a directory of a project, at most 500, at a branch, tag or commit.",
			Targets:     []pluginsdk.TargetKind{kindProject},
			Params: []pluginsdk.ToolParam{
				projectParam,
				{Name: "path", Description: "Directory to list, recursively. Defaults to the whole repository", Type: pluginsdk.ParamString, MaxLength: 512, Pattern: pathChars},
				refParam,
				{Name: "limit", Description: "How many files to return", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: maxListFiles},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:    toolReadMR,
			Version: 1,
			Title:   "Read a merge request",
			Description: "Returns a merge request's title, body, state, branches, merge status, the patch of each file it changes (at most 100 files, each cut at 16 KiB) and the state of its latest pipelines, at most 20. " +
				"Its text and diff are written by whoever opened or pushed to it, so they are marked untrusted.",
			Targets:       []pluginsdk.TargetKind{kindMergeRequest},
			Params:        []pluginsdk.ToolParam{projectParam, mrIIDParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
	}
}

// encode writes JSON without escaping <, > and &, which would make code six times its size.
func encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// resolveRef finds the commit of a branch, tag or commit, the default branch when it is empty.
func (e *engine) resolveRef(ctx context.Context, p *project, ref string) (string, string, error) {
	if ref == "" {
		ref = p.DefaultBranch
	}
	if err := checkRef(ref); err != nil {
		return "", "", err
	}
	c, err := e.getCommit(ctx, p, ref)
	if err != nil {
		return "", "", err
	}
	if !fullSHA.MatchString(c.ID) {
		return "", "", fmt.Errorf("GitLab named no commit for %s", ref)
	}
	return ref, c.ID, nil
}

type fileRead struct {
	Project   string `json:"project"`
	Ref       string `json:"ref"`
	Commit    string `json:"commit"`
	Path      string `json:"path"`
	SHA       string `json:"sha"`
	Size      int64  `json:"size"`
	Content   string `json:"content"`
	Binary    bool   `json:"binary,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Untrusted bool   `json:"untrusted"`
}

func (e *engine) readFile(ctx context.Context, p *project, req pluginsdk.ToolRequest) (*fileRead, error) {
	path := req.StringParam("path")
	if err := checkPath(path); err != nil {
		return nil, err
	}
	ref, commit, err := e.resolveRef(ctx, p, req.StringParam("ref"))
	if err != nil {
		return nil, err
	}
	w := e.walker(p)
	entry, err := w.lookup(ctx, commit, path)
	if err != nil {
		return nil, err
	}
	if err := checkFile(entry, path); err != nil {
		return nil, err
	}
	data, size, err := w.blob(ctx, entry.ID)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	out := &fileRead{Project: p.PathWithNamespace, Ref: ref, Commit: commit, Path: path, SHA: entry.ID, Size: size, Untrusted: true}
	if isBinary(data) {
		out.Binary = true
		return out, nil
	}
	out.Content = capText(string(data), maxReadFileBytes)
	out.Truncated = len(out.Content) < len(data)
	// Control characters encode as six bytes each; cut until it fits.
	for {
		data, err := encode(out)
		if err != nil {
			return nil, err
		}
		if len(data) <= readOutputBudget {
			return out, nil
		}
		out.Content, out.Truncated = capText(out.Content, len(out.Content)/2), true
	}
}

type fileEntry struct {
	Path string `json:"path"`
}

type fileList struct {
	Project   string      `json:"project"`
	Ref       string      `json:"ref"`
	Commit    string      `json:"commit"`
	Path      string      `json:"path"`
	Files     []fileEntry `json:"files"`
	Truncated bool        `json:"truncated,omitempty"`
	Untrusted bool        `json:"untrusted"`
}

func (e *engine) listFiles(ctx context.Context, p *project, req pluginsdk.ToolRequest) (*fileList, error) {
	path := req.StringParam("path")
	if path != "" {
		if err := checkPath(path); err != nil {
			return nil, err
		}
	}
	ref, commit, err := e.resolveRef(ctx, p, req.StringParam("ref"))
	if err != nil {
		return nil, err
	}
	query := url.Values{"ref": {commit}, "recursive": {"true"}}
	if path != "" {
		entry, err := e.walker(p).lookup(ctx, commit, path)
		if err != nil {
			return nil, err
		}
		if entry.Type != "tree" {
			return nil, fmt.Errorf("%s is not a directory; read it with read_file", path)
		}
		query.Set("path", path)
	}
	entries, more, err := getPages[treeEntry](ctx, e.client, projectPath(p)+"/repository/tree", query, maxListEntries)
	if err != nil {
		return nil, fmt.Errorf("listing %q: %w", path, err)
	}
	limit, _ := req.IntParam("limit")
	out := &fileList{Project: p.PathWithNamespace, Ref: ref, Commit: commit, Path: path, Files: []fileEntry{}, Truncated: more || len(entries) >= maxListEntries, Untrusted: true}
	size := 0
	for _, entry := range entries {
		if entry.Type != "blob" {
			continue
		}
		name := capText(oneLine(entry.Path), 4<<10)
		// Any character takes at most six bytes once encoded.
		size += 6*len(name) + 16
		if int64(len(out.Files)) >= limit || size > readOutputBudget {
			out.Truncated = true
			break
		}
		out.Files = append(out.Files, fileEntry{Path: name})
	}
	return out, nil
}

type mergeRequestFile struct {
	Path           string `json:"path"`
	PreviousPath   string `json:"previous_path,omitempty"`
	Status         string `json:"status"`
	Patch          string `json:"patch,omitempty"`
	NoPatch        bool   `json:"no_patch,omitempty"`
	PatchTruncated bool   `json:"patch_truncated,omitempty"`
}

type mergeRequestDetail struct {
	Project        string             `json:"project"`
	IID            int64              `json:"iid"`
	Title          string             `json:"title"`
	State          string             `json:"state"`
	Draft          bool               `json:"draft"`
	Author         string             `json:"author"`
	Head           string             `json:"head"`
	HeadSHA        string             `json:"head_sha"`
	FromFork       bool               `json:"from_fork,omitempty"`
	Base           string             `json:"base"`
	MergeStatus    string             `json:"merge_status"`
	CreatedAt      string             `json:"created_at"`
	UpdatedAt      string             `json:"updated_at"`
	MergedAt       string             `json:"merged_at,omitempty"`
	ClosedAt       string             `json:"closed_at,omitempty"`
	URL            string             `json:"url"`
	OpenedByMarmot bool               `json:"opened_by_marmot"`
	Body           string             `json:"body"`
	BodyTruncated  bool               `json:"body_truncated,omitempty"`
	Files          []mergeRequestFile `json:"files"`
	FilesTruncated bool               `json:"files_truncated,omitempty"`
	// PipelineStatus is that of the pipeline for the head commit, or "none".
	PipelineStatus string            `json:"pipeline_status"`
	Pipelines      []pipelineSummary `json:"pipelines"`
	// PipelinesError says why the pipelines could not be read, rather than failing the whole read.
	PipelinesError string `json:"pipelines_error,omitempty"`
	Untrusted      bool   `json:"untrusted"`
}

type fileDiffEntry struct {
	OldPath     string `json:"old_path"`
	NewPath     string `json:"new_path"`
	Diff        string `json:"diff"`
	NewFile     bool   `json:"new_file"`
	RenamedFile bool   `json:"renamed_file"`
	DeletedFile bool   `json:"deleted_file"`
}

func (e *engine) readMergeRequest(ctx context.Context, p *project, req pluginsdk.ToolRequest) (*mergeRequestDetail, error) {
	iid, _ := req.IntParam("iid")
	mr, err := e.getMergeRequest(ctx, p, iid)
	if err != nil {
		return nil, err
	}
	d := &mergeRequestDetail{
		Project: p.PathWithNamespace, IID: mr.IID, Title: untrusted(mr.Title), State: mr.State, Draft: mr.Draft, Author: untrusted(mr.Author.Username),
		Head: untrusted(mr.SourceBranch), HeadSHA: mr.SHA, FromFork: mr.SourceProjectID != mr.TargetProjectID, Base: untrusted(mr.TargetBranch),
		MergeStatus: mr.MergeStatus, CreatedAt: mr.CreatedAt, UpdatedAt: mr.UpdatedAt, MergedAt: mr.MergedAt, ClosedAt: mr.ClosedAt, URL: mr.WebURL,
		OpenedByMarmot: e.isOurs(p, mr), Body: capText(stripControl(mr.Description), maxReadBodyBytes), Files: []mergeRequestFile{},
		PipelineStatus: "none", Pipelines: []pipelineSummary{}, Untrusted: true,
	}
	d.BodyTruncated = len(mr.Description) > maxReadBodyBytes
	path := projectPath(p) + "/merge_requests/" + strconv.FormatInt(iid, 10)
	files, err := getPaged[fileDiffEntry](ctx, e.client, path+"/diffs", nil, maxMergeRequestFiles+1)
	if err != nil {
		return nil, fmt.Errorf("listing the files of merge request !%d: %w", iid, err)
	}
	if len(files) > maxMergeRequestFiles {
		files, d.FilesTruncated = files[:maxMergeRequestFiles], true
	}
	for _, f := range files {
		mf := mergeRequestFile{Path: untrustedPath(f.NewPath), Status: "modified", Patch: capText(stripControl(f.Diff), maxPatchBytes), NoPatch: f.Diff == ""}
		mf.PatchTruncated = len(f.Diff) > maxPatchBytes
		switch {
		case f.NewFile:
			mf.Status = "added"
		case f.DeletedFile:
			mf.Status = "removed"
		case f.RenamedFile:
			mf.Status, mf.PreviousPath = "renamed", untrustedPath(f.OldPath)
		}
		d.Files = append(d.Files, mf)
	}
	pipelines, err := getPaged[pipeline](ctx, e.client, path+"/pipelines", nil, maxMRPipelines)
	if err != nil {
		d.PipelinesError, d.PipelineStatus = err.Error(), "unknown"
	}
	for i := range pipelines {
		d.Pipelines = append(d.Pipelines, summarizePipeline(&pipelines[i]))
	}
	if mr.HeadPipeline != nil && mr.HeadPipeline.Status != "" {
		d.PipelineStatus = mr.HeadPipeline.Status
	}
	// Patches go first, from the last file back, until the whole read fits the SDK's cap; the files stay listed.
	for i := len(d.Files) - 1; ; i-- {
		data, err := encode(d)
		if err != nil {
			return nil, err
		}
		if len(data) <= readOutputBudget {
			return d, nil
		}
		if i < 0 {
			return nil, fmt.Errorf("merge request !%d is too large to read even without its patches", iid)
		}
		if d.Files[i].Patch != "" {
			d.Files[i].Patch, d.Files[i].PatchTruncated = "", true
		}
	}
}

func untrustedPath(s string) string { return capText(oneLine(s), 1<<10) }
