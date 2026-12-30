package markdown

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// file is one file a backend lists, by its slash-separated path relative
// to the folder the config names.
type file struct {
	path string
	size int64
}

// backend reads the files of one folder, wherever it lives.
type backend interface {
	// name says which backend this is, for metadata and messages.
	name() string
	list(ctx context.Context) ([]file, error)
	// read returns a file's content, failing with errTooLarge past max bytes.
	read(ctx context.Context, p string, max int64) ([]byte, error)
	// link is where people read the file, or "" when there is nowhere.
	link(p string) string
	// repoPath is the file's path from the root of its Git repository, for
	// an edit proposed through the GitHub plugin, or "" outside Git.
	repoPath(p string) string
	close()
}

var (
	errTooLarge = errors.New("file is larger than max_file_bytes")
	errNotFound = errors.New("no such file")
	// errNotRegular is a file that a link or a folder took the place of since it was listed.
	errNotRegular = errors.New("not a regular file")
)

// dirBackend reads a folder on disk: a local path, or an S3 prefix or Git
// repository that filesource has copied to a temporary folder.
type dirBackend struct {
	kind string
	root string
	// single is set when the configured path is one file, such as an
	// AGENTS.md at the root of a repository.
	single string
	// repoPrefix is root's path within its Git repository.
	repoPrefix string
	linkBase   string
	cleanup    func()
}

func (b *dirBackend) name() string { return b.kind }

func (b *dirBackend) close() {
	if b.cleanup != nil {
		b.cleanup()
	}
}

func (b *dirBackend) list(ctx context.Context) ([]file, error) {
	if b.single != "" {
		info, err := os.Lstat(filepath.Join(b.root, b.single))
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", b.single, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file", b.single)
		}
		return []file{{path: b.single, size: info.Size()}}, nil
	}
	var out []file
	err := filepath.WalkDir(b.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, err := filepath.Rel(b.root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if hiddenPath(rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		// Symbolic links are skipped, not followed: one could point out of
		// the folder, at a file the config never named.
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out = append(out, file{path: rel, size: info.Size()})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walking %s: %w", b.root, err)
	}
	return out, nil
}

func (b *dirBackend) read(_ context.Context, p string, max int64) ([]byte, error) {
	if err := checkRelPath(p); err != nil {
		return nil, err
	}
	if b.single != "" && p != b.single {
		return nil, fmt.Errorf("%s: %w", p, errNotFound)
	}
	full := filepath.Join(b.root, filepath.FromSlash(p))
	info, err := os.Lstat(full)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s: %w", p, errNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", p, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", p, errNotRegular)
	}
	// Lstat checks the file itself; a folder on the way to it could still be
	// a link out of the root, so the resolved path must stay inside it.
	if err := b.inside(full); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	if info.Size() > max {
		return nil, fmt.Errorf("%s is %d bytes: %w", p, info.Size(), errTooLarge)
	}
	f, err := os.Open(full) //nolint:gosec // G304: p is checked to stay inside the configured folder
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", p, err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", p, err)
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%s: %w", p, errTooLarge)
	}
	return data, nil
}

func (b *dirBackend) inside(full string) error {
	root, err := filepath.EvalSymlinks(b.root)
	if err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(full)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errBadPath
	}
	return nil
}

func (b *dirBackend) link(p string) string {
	if b.linkBase == "" {
		return ""
	}
	return joinURL(b.linkBase, p)
}

func (b *dirBackend) repoPath(p string) string {
	if b.kind != backendGit {
		return ""
	}
	if b.single != "" {
		return b.repoPrefix
	}
	return strings.TrimPrefix(path.Join(b.repoPrefix, p), "/")
}

// joinURL appends a slash-separated path to a base URL, escaping each
// segment, so a page named "On call/Kafka lag" makes a working link.
func joinURL(base, p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = escapeSegment(s)
	}
	return strings.TrimRight(base, "/") + "/" + strings.Join(segs, "/")
}

func escapeSegment(s string) string { return url.PathEscape(s) }

// revisionOf is a file's revision: sha256 of its exact bytes.
func revisionOf(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// hiddenPath reports whether any segment of p starts with a dot, such as
// .git, .obsidian or .github. They hold tool state rather than knowledge.
func hiddenPath(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

// errBadPath refuses a path that could leave the folder.
var errBadPath = errors.New("not a plain path inside the folder")

// checkRelPath refuses absolute paths, traversal, empty segments and
// backslashes, whatever a parameter pattern already let through.
func checkRelPath(p string) error {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || strings.ContainsAny(p, "\\\x00") {
		return fmt.Errorf("%q is %w", p, errBadPath)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%q is %w", p, errBadPath)
		}
	}
	return nil
}

// glob is a compiled glob pattern. * matches within one folder, ** across
// any number of folders, ? one character; everything else is literal.
type glob struct {
	pattern string
	re      *regexp.Regexp
}

func compileGlob(pattern string) (glob, error) {
	p := strings.TrimPrefix(strings.TrimSpace(pattern), "./")
	if p == "" {
		return glob{}, fmt.Errorf("empty glob pattern")
	}
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch {
		case c == '*' && i+1 < len(p) && p[i+1] == '*':
			i++
			if i+1 < len(p) && p[i+1] == '/' {
				// "**/" matches no folder or any number of them.
				i++
				b.WriteString("(?:.*/)?")
			} else {
				b.WriteString(".*")
			}
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return glob{}, fmt.Errorf("glob %q: %w", pattern, err)
	}
	return glob{pattern: pattern, re: re}, nil
}

func (g glob) match(p string) bool { return g.re.MatchString(p) }

func compileGlobs(patterns []string) ([]glob, error) {
	out := make([]glob, 0, len(patterns))
	for _, p := range patterns {
		g, err := compileGlob(p)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, nil
}

func anyMatch(globs []glob, p string) bool {
	for _, g := range globs {
		if g.match(p) {
			return true
		}
	}
	return false
}
