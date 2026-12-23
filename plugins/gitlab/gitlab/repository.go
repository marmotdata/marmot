package gitlab

import (
	"context"
	"crypto/sha1" //nolint:gosec // G505: git's own object id, not a security hash
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// What the file and merge request tools read from a repository, and how a set of edits becomes a commit and a diff. Limits and checks are the GitHub plugin's.

const (
	symlinkMode    = "120000"
	executableMode = "100755"
	diffContext    = 3
	// maxTreeEntries bounds one directory listing.
	maxTreeEntries = 5000
	// maxShownDiff is the most of a diff Marmot shows. A larger one is refused, since nobody could approve all of it.
	maxShownDiff = 64 << 10
	lfsPointer   = "version https://git-lfs.github.com/spec/"
)

var errNoPath = errors.New("no such path")

type treeEntry struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
	Path string `json:"path"`
	Mode string `json:"mode"`
}

// treeWalker finds paths one directory at a time, at fixed commits, so a link on the way is seen as a link and never followed.
type treeWalker struct {
	client  *client
	project string
	cache   map[string][]treeEntry
	files   map[string][]string
}

func (e *engine) walker(p *project) *treeWalker {
	return &treeWalker{client: e.client, project: projectPath(p), cache: map[string][]treeEntry{}, files: map[string][]string{}}
}

func (w *treeWalker) list(ctx context.Context, commit, dir string) ([]treeEntry, error) {
	key := commit + ":" + dir
	if entries, ok := w.cache[key]; ok {
		return entries, nil
	}
	query := url.Values{"ref": {commit}}
	if dir != "" {
		query.Set("path", dir)
	}
	entries, err := getAll[treeEntry](ctx, w.client, w.project+"/repository/tree", query, maxTreeEntries)
	if err != nil {
		return nil, err
	}
	w.cache[key] = entries
	return entries, nil
}

// filesUnder lists every file below a directory in commit, "" being all of it, and refuses one too large to list whole.
func (w *treeWalker) filesUnder(ctx context.Context, commit, dir string) ([]string, error) {
	const limit = 4 * maxTreeEntries
	key := commit + ":" + dir
	if files, ok := w.files[key]; ok {
		return files, nil
	}
	query := url.Values{"ref": {commit}, "recursive": {"true"}}
	if dir != "" {
		query.Set("path", dir)
	}
	entries, err := getAll[treeEntry](ctx, w.client, w.project+"/repository/tree", query, limit)
	if err != nil && !isNotFound(err) {
		return nil, fmt.Errorf("listing %q: %w", dir, err)
	}
	if len(entries) >= limit {
		return nil, fmt.Errorf("%q has more than the %d entries read to find which files are %w; set tools.allow_ci_changes to change YAML anyway", dir, limit, ErrCIPath)
	}
	var files []string
	for _, entry := range entries {
		if entry.Type == "blob" {
			files = append(files, entry.Path)
		}
	}
	w.files[key] = files
	return files, nil
}

// lookup returns the entry at path in commit.
func (w *treeWalker) lookup(ctx context.Context, commit, path string) (*treeEntry, error) {
	dir := ""
	segments := strings.Split(path, "/")
	for i, seg := range segments {
		entries, err := w.list(ctx, commit, dir)
		if err != nil {
			return nil, fmt.Errorf("reading the tree of %s: %w", path, err)
		}
		at := slices.IndexFunc(entries, func(t treeEntry) bool { return t.Name == seg })
		if at < 0 {
			if len(entries) >= maxTreeEntries {
				return nil, fmt.Errorf("%s is not among the first %d entries of its directory", path, maxTreeEntries)
			}
			return nil, fmt.Errorf("%s does not exist: %w", path, errNoPath)
		}
		if i == len(segments)-1 {
			return &entries[at], nil
		}
		dir = strings.Join(segments[:i+1], "/")
		if entries[at].Type != "tree" {
			return nil, fmt.Errorf("%s does not exist: %s is not a directory: %w", path, dir, errNoPath)
		}
	}
	return nil, errNoPath
}

// lookupOptional is lookup with a missing path as nil.
func (w *treeWalker) lookupOptional(ctx context.Context, commit, path string) (*treeEntry, error) {
	entry, err := w.lookup(ctx, commit, path)
	if errors.Is(err, errNoPath) {
		return nil, nil
	}
	return entry, err
}

// checkFile refuses anything that is not a regular file.
func checkFile(entry *treeEntry, path string) error {
	switch {
	case entry.Type == "commit":
		return fmt.Errorf("%s is a submodule, not a file", path)
	case entry.Type != "blob":
		return fmt.Errorf("%s is a directory; list it with list_files", path)
	case entry.Mode == symlinkMode:
		return fmt.Errorf("%s is a symbolic link; use the file it points at", path)
	}
	return nil
}

func (w *treeWalker) blob(ctx context.Context, id string) ([]byte, int64, error) {
	var b struct {
		Size     int64  `json:"size"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	if err := w.client.do(ctx, http.MethodGet, w.project+"/repository/blobs/"+url.PathEscape(id), nil, nil, &b); err != nil {
		return nil, 0, err
	}
	if b.Encoding != "base64" {
		return []byte(b.Content), b.Size, nil
	}
	data, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(b.Content, "\n", ""))
	return data, b.Size, err
}

// text reads a regular file a change may rewrite. GitLab converts text that is not UTF-8 as it reads it, so writing it back would change bytes no diff shows: the text must hash to the blob it came from.
func (w *treeWalker) text(ctx context.Context, entry *treeEntry, path string, limit int64) (string, error) {
	if err := checkFile(entry, path); err != nil {
		return "", err
	}
	data, size, err := w.blob(ctx, entry.ID)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", path, err)
	}
	switch {
	case size > limit:
		return "", fmt.Errorf("%s is %d bytes, above the pipeline's tools.max_file_bytes of %d", path, size, limit)
	case isBinary(data):
		return "", fmt.Errorf("%s is binary", path)
	case blobID(data, len(entry.ID)) != entry.ID:
		return "", fmt.Errorf("%s is not stored as UTF-8, so changing it here would change all of it", path)
	case strings.HasPrefix(string(data), lfsPointer):
		return "", fmt.Errorf("%s is kept in Git LFS", path)
	}
	return string(data), nil
}

func isBinary(data []byte) bool {
	return !utf8.Valid(data) || slices.Contains(data, 0)
}

// blobID is git's object id for a blob, in the repository's own hash.
func blobID(data []byte, idLength int) string {
	h := sha1.New() //nolint:gosec // G401: git's object id
	if idLength == sha256.Size*2 {
		h = sha256.New()
	}
	_, _ = fmt.Fprintf(h, "blob %d\x00", len(data))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

// checkPath refuses a path that is not a plain path inside the repository.
func checkPath(p string) error {
	if p == "" || strings.ContainsAny(p, "\\\x00") {
		return fmt.Errorf("%q is %w", p, ErrBadPath)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.EqualFold(seg, ".git") {
			return fmt.Errorf("%q is %w", p, ErrBadPath)
		}
	}
	return nil
}

// edit is one slot of open_merge_request.
type edit struct {
	path, old, new string
}

func editsOf(req pluginsdk.ToolRequest) ([]edit, error) {
	var edits []edit
	for i := 1; i <= maxEdits; i++ {
		p, okPath := req.Params[fmt.Sprintf("path_%d", i)].(string)
		o, okOld := req.Params[fmt.Sprintf("old_%d", i)].(string)
		n, okNew := req.Params[fmt.Sprintf("new_%d", i)].(string)
		if !okPath && !okOld && !okNew {
			continue
		}
		if !okPath || !okOld || !okNew {
			return nil, fmt.Errorf("edit %d needs path_%d, old_%d and new_%d together", i, i, i, i)
		}
		if o == "" {
			return nil, fmt.Errorf("old_%d is empty: an edit replaces text that is already in the file", i)
		}
		if o == n {
			return nil, fmt.Errorf("edit %d changes nothing", i)
		}
		edits = append(edits, edit{path: p, old: o, new: n})
	}
	return edits, nil
}

// checkEdits reads a request's edits and holds them to the runner's limits, returning them with the distinct paths they touch.
func (e *engine) checkEdits(req pluginsdk.ToolRequest) ([]edit, []string, error) {
	edits, err := editsOf(req)
	if err != nil {
		return nil, nil, err
	}
	if limit := e.config.Tools.maxEdits(); len(edits) > limit {
		return nil, nil, fmt.Errorf("%d edits is above the pipeline's tools.max_edits of %d", len(edits), limit)
	}
	var paths []string
	for _, ed := range edits {
		if err := checkPath(ed.path); err != nil {
			return nil, nil, err
		}
		if !slices.Contains(paths, ed.path) {
			paths = append(paths, ed.path)
		}
	}
	if limit := e.config.Tools.maxFiles(); len(paths) > limit {
		return nil, nil, fmt.Errorf("%d files is above the pipeline's tools.max_files of %d", len(paths), limit)
	}
	return edits, paths, nil
}

// fileChange is one file a proposal changes. An empty id is no file: created when the old one is empty, deleted when the new one is.
type fileChange struct {
	path             string
	oldID, newID     string
	oldText, newText string
	oldMode, newMode string
}

// applyEdits applies the edits to the files as they are in commit, refusing an edit whose old text does not occur exactly once.
func (e *engine) applyEdits(ctx context.Context, w *treeWalker, commit string, edits []edit, paths []string) ([]*fileChange, error) {
	limit := e.config.Tools.maxFileBytes()
	files := make([]*fileChange, 0, len(paths))
	for _, p := range paths {
		entry, err := w.lookup(ctx, commit, p)
		if err != nil {
			return nil, err
		}
		text, err := w.text(ctx, entry, p, limit)
		if err != nil {
			return nil, err
		}
		files = append(files, &fileChange{path: p, oldID: entry.ID, oldText: text, newText: text, oldMode: entry.Mode, newMode: entry.Mode})
	}
	for i, ed := range edits {
		fc := files[slices.Index(paths, ed.path)]
		if n := strings.Count(fc.newText, ed.old); n != 1 {
			return nil, fmt.Errorf("old text %d occurs %d times in %s at %s; it must occur exactly once", i+1, n, ed.path, shortSHA(commit))
		}
		fc.newText = strings.Replace(fc.newText, ed.old, ed.new, 1)
	}
	for _, fc := range files {
		if int64(len(fc.newText)) > limit {
			return nil, fmt.Errorf("%s would be %d bytes, above the pipeline's tools.max_file_bytes of %d", fc.path, len(fc.newText), limit)
		}
		if fc.newText == fc.oldText {
			return nil, fmt.Errorf("the edits leave %s unchanged", fc.path)
		}
		fc.newID = blobID([]byte(fc.newText), len(fc.oldID))
	}
	return files, nil
}

// strayBreak is a line break Marmot shows as a new line though the diff counts none there, which could pass for another diff line.
var strayBreak = regexp.MustCompile("\r(?:[^\n]|$)|[\v\f\u0085\u2028\u2029]")

// diffOf renders the changes for approval, refusing what a reader could not see whole: too long a diff, or characters that hide, break or reorder text.
func diffOf(files []*fileChange) (string, error) {
	var diff strings.Builder
	for _, fc := range files {
		if strayBreak.MatchString(fc.oldText) || strayBreak.MatchString(fc.newText) {
			return "", fmt.Errorf("%s has line breaks other than LF and CRLF, which a diff cannot show", fc.path)
		}
		if both := fc.oldText + "\n" + fc.newText; strings.Contains(both, "\r\n") && strings.Contains(both, "^M\n") {
			return "", fmt.Errorf("%s has lines that end in ^M and lines that end in CRLF, which a diff shows alike", fc.path)
		}
		if r, ok := addsHidden(fc.oldText, fc.newText); ok {
			return "", fmt.Errorf("the change to %s adds the invisible character %U, which a diff cannot show", fc.path, r)
		}
		diff.WriteString(fileDiff(fc))
		if diff.Len() > maxShownDiff {
			return "", fmt.Errorf("the diff is over %d KiB, more than can be shown for approval; make a smaller change", maxShownDiff>>10)
		}
	}
	return diff.String(), nil
}

// isHidden reports a character that shows as nothing or reorders what does, by the runes beside it. A joiner is spelling in some scripts and in emoji, and an emoji selector after a symbol or in a keycap is seen, as Marmot's own cleaning has it.
func isHidden(last, r, next rune) bool {
	switch {
	case r == '\n' || r == '\t' || r == '\r':
		return false
	case r == 0x034F, r == 0x115F, r == 0x1160, r == 0x17B4, r == 0x17B5, r == 0x2800, r == 0x3164, r == 0xFFA0, r == 0x1D159,
		r >= 0x180B && r <= 0x180F, r >= 0xE0000 && r <= 0xE01EF:
		return true
	case r == 0x200C || r == 0x200D:
		return !joins(last) || !joins(next) || (!needsJoiner(last) && !needsJoiner(next))
	case r == 0xFE0E || r == 0xFE0F:
		return (last < 0x80 || unicode.IsLetter(last) || unicode.IsMark(last) || unicode.IsSpace(last)) && next != 0x20E3
	case r >= 0xFE00 && r <= 0xFE0F:
		return true
	}
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
}

func joins(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsMark(r) || unicode.In(r, unicode.So, unicode.Sk)
}

func needsJoiner(r rune) bool {
	return unicode.In(r, unicode.So, unicode.Sk) || (r >= 0x80 && joins(r) && !unicode.In(r, unicode.Latin, unicode.Inherited, unicode.Common))
}

// eachHidden calls found for every hidden character with its place in text.
func eachHidden(text string, found func(at int, r rune)) {
	var last rune
	for at, r := range text {
		next, _ := utf8.DecodeRuneInString(text[at+utf8.RuneLen(r):])
		if isHidden(last, r, next) {
			found(at, r)
		}
		last = r
	}
}

// visible drops the hidden characters of a text that is posted.
func visible(text string) string {
	var out strings.Builder
	from := 0
	eachHidden(text, func(at int, r rune) {
		out.WriteString(text[from:at])
		from = at + utf8.RuneLen(r)
	})
	return out.String() + text[from:]
}

// addsHidden finds a hidden character that before does not have after the same start of a line, so one cannot move to where it matters unseen.
func addsHidden(before, after string) (rune, bool) {
	type place struct {
		start uint64
		r     rune
	}
	places := func(text string) map[place]int {
		found := map[place]int{}
		line, from := fnv.New64a(), 0
		eachHidden(text, func(at int, r rune) {
			if nl := strings.LastIndexByte(text[from:at], '\n'); nl >= 0 {
				line.Reset()
				from += nl + 1
			}
			_, _ = line.Write([]byte(text[from:at]))
			from = at
			found[place{line.Sum64(), r}]++
		})
		return found
	}
	had := places(before)
	for at, n := range places(after) {
		if n > had[at] {
			return at.r, true
		}
	}
	return 0, false
}

func fileDiff(fc *fileChange) string {
	created, deleted := fc.oldID == "", fc.newID == ""
	note := ""
	switch {
	case created && fc.newMode == executableMode:
		note = fmt.Sprintf("%s: new file, mode %s\n", fc.path, fc.newMode)
	case !created && !deleted && fc.oldMode != fc.newMode:
		note = fmt.Sprintf("%s: mode %s -> %s\n", fc.path, fc.oldMode, fc.newMode)
	}
	before, after := fc.oldText, fc.newText
	// Marmot shows CRLF and LF alike, so where a file has both, or is new or gone, CRLF is marked the way git does.
	crlf := strings.Count(before+after, "\r\n")
	if crlf > 0 && (created || deleted || crlf < strings.Count(before+after, "\n")) {
		note += fc.path + ": ^M marks a line that ends in CRLF\n"
		before, after = strings.ReplaceAll(before, "\r\n", "^M\n"), strings.ReplaceAll(after, "\r\n", "^M\n")
	}
	switch {
	case deleted:
		return fmt.Sprintf("%s--- a/%s\n+++ /dev/null\n%s", note, fc.path, prefixLines(before, "-"))
	case created:
		return fmt.Sprintf("%s--- /dev/null\n+++ b/%s\n%s", note, fc.path, prefixLines(after, "+"))
	case fc.oldText == fc.newText:
		return note
	}
	return note + unifiedDiff(fc.path, before, after)
}

// linesOf splits text into lines. A last line without a newline carries git's note of it, so it differs from the same line with one.
func linesOf(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	last := len(lines) - 1
	if lines[last] == "" {
		return lines[:last]
	}
	lines[last] += "\n\\ No newline at end of file"
	return lines
}

func prefixLines(text, prefix string) string {
	var out strings.Builder
	for _, line := range linesOf(text) {
		out.WriteString(prefix + line + "\n")
	}
	return out.String()
}

// unifiedDiff renders a change as a unified diff. An edit that keeps the line count is shown line by line; one that adds or removes lines is shown as the block between the lines both sides share at the start and end.
func unifiedDiff(path, before, after string) string {
	a, b := linesOf(before), linesOf(after)
	if len(a) != len(b) {
		return blockDiff(path, a, b)
	}
	var changed []int
	for i := range a {
		if a[i] != b[i] {
			changed = append(changed, i)
		}
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n", path, path)
	for i := 0; i < len(changed); {
		start := max(changed[i]-diffContext, 0)
		end := changed[i]
		j := i
		// Changes close enough to share context share a hunk.
		for j < len(changed) && changed[j] <= end+2*diffContext {
			end = changed[j]
			j++
		}
		end = min(end+diffContext, len(a)-1)
		n := end - start + 1
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", start+1, n, start+1, n)
		for k := start; k <= end; k++ {
			if a[k] == b[k] {
				fmt.Fprintf(&out, " %s\n", a[k])
				continue
			}
			fmt.Fprintf(&out, "-%s\n+%s\n", a[k], b[k])
		}
		i = j
	}
	return out.String()
}

func blockDiff(path string, a, b []string) string {
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	start := max(prefix-diffContext, 0)
	endA := min(len(a)-suffix+diffContext, len(a))
	endB := min(len(b)-suffix+diffContext, len(b))

	var out strings.Builder
	fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n", path, path)
	// As in git, a side with no lines starts at 0.
	fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", min(start+1, endA), endA-start, min(start+1, endB), endB-start)
	for k := start; k < prefix; k++ {
		fmt.Fprintf(&out, " %s\n", a[k])
	}
	for k := prefix; k < len(a)-suffix; k++ {
		fmt.Fprintf(&out, "-%s\n", a[k])
	}
	for k := prefix; k < len(b)-suffix; k++ {
		fmt.Fprintf(&out, "+%s\n", b[k])
	}
	for k := len(a) - suffix; k < endA; k++ {
		fmt.Fprintf(&out, " %s\n", a[k])
	}
	return out.String()
}

// commitActions are the changes as GitLab's commits API takes them. Content goes as base64, so what is written is byte for byte what was shown.
func commitActions(files []*fileChange) []map[string]any {
	var actions []map[string]any
	for _, fc := range files {
		content := base64.StdEncoding.EncodeToString([]byte(fc.newText))
		switch {
		case fc.newID == "":
			actions = append(actions, map[string]any{"action": "delete", "file_path": fc.path})
			continue
		case fc.oldID == "":
			actions = append(actions, map[string]any{"action": "create", "file_path": fc.path, "content": content, "encoding": "base64", "execute_filemode": fc.newMode == executableMode})
			continue
		case fc.oldID != fc.newID:
			actions = append(actions, map[string]any{"action": "update", "file_path": fc.path, "content": content, "encoding": "base64"})
		}
		if fc.oldMode != fc.newMode {
			actions = append(actions, map[string]any{"action": "chmod", "file_path": fc.path, "execute_filemode": fc.newMode == executableMode})
		}
	}
	return actions
}

func fileStates(files []*fileChange) (map[string]any, map[string]any) {
	state := func(id string) any {
		if id == "" {
			return nil
		}
		return map[string]string{"blob": id}
	}
	before, after := map[string]any{}, map[string]any{}
	for _, fc := range files {
		before[fc.path], after[fc.path] = state(fc.oldID), state(fc.newID)
	}
	return before, after
}
