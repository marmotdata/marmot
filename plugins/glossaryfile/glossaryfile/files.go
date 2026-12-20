package glossaryfile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bmatcuk/doublestar/v4"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/filesource"
)

// sourceFile is one glossary file as read: its name for messages and metadata, the format to parse it as and its
// bytes.
type sourceFile struct {
	name   string
	format string
	// delimiter is the CSV field separator, a tab for .tsv files.
	delimiter rune
	data      []byte
}

const urlTimeout = 60 * time.Second

// readFiles reads every file the config selects, sorted by name so runs see them in the same order. Selecting no
// file at all fails the run: an empty glossary is far more likely a wrong path than a real one.
func readFiles(ctx context.Context, c *Config) ([]sourceFile, error) {
	if c.sourceType() == "url" {
		f, err := fetchURL(ctx, c)
		if err != nil {
			return nil, err
		}
		return []sourceFile{f}, nil
	}

	local, cleanup, err := filesource.ResolveFilePath(ctx, c.FileSourceConfig, c.Path)
	if err != nil {
		return nil, fmt.Errorf("resolving %s: %w", c.Path, err)
	}
	defer cleanup()

	info, err := os.Stat(local)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", c.Path, err)
	}
	if !info.IsDir() {
		format, delim, err := formatOf(c.Format, filepath.Base(local), "")
		if err != nil {
			return nil, err
		}
		data, err := readLocal(local, int64(c.MaxFileBytes))
		if err != nil {
			return nil, err
		}
		return []sourceFile{{name: filepath.Base(local), format: format, delimiter: delim, data: data}}, nil
	}

	names, err := listDir(ctx, local, c)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("no glossary files under %s match include %s", c.Path, strings.Join(c.Include, ", "))
	}
	files := make([]sourceFile, 0, len(names))
	for _, rel := range names {
		format, delim, err := formatOf(c.Format, rel, "")
		if err != nil {
			return nil, err
		}
		data, err := readLocal(filepath.Join(local, filepath.FromSlash(rel)), int64(c.MaxFileBytes))
		if err != nil {
			return nil, err
		}
		files = append(files, sourceFile{name: rel, format: format, delimiter: delim, data: data})
	}
	return files, nil
}

// listDir returns the slash-separated paths of the regular files under root that include selects and exclude does
// not. Hidden files and folders are skipped, and symbolic links are never followed, so nothing outside the folder
// the config names is read.
func listDir(ctx context.Context, root string, c *Config) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if strings.HasPrefix(path.Base(rel), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if matchAny(c.Include, rel) && !matchAny(c.Exclude, rel) {
			out = append(out, rel)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walking %s: %w", c.Path, err)
	}
	sort.Strings(out)
	return out, nil
}

func matchAny(patterns []string, p string) bool {
	for _, pattern := range patterns {
		if ok, _ := doublestar.Match(pattern, p); ok {
			return true
		}
	}
	return false
}

var errTooLarge = errors.New("is larger than max_file_bytes")

func readLocal(p string, max int64) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", filepath.Base(p), err)
	}
	defer f.Close()
	return readLimited(f, max, filepath.Base(p))
}

func readLimited(r io.Reader, max int64, name string) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", name, err)
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%s %w (%d bytes)", name, errTooLarge, max)
	}
	return data, nil
}

// fetchURL downloads the one file a URL names. Redirects are followed only within the same host, so the plugin
// reads nothing but the source the config gives it.
func fetchURL(ctx context.Context, c *Config) (sourceFile, error) {
	u, err := url.Parse(c.Path)
	if err != nil {
		return sourceFile{}, fmt.Errorf("path %q is not a valid URL", c.Path)
	}
	display := displayURL(u)

	ctx, cancel := context.WithTimeout(ctx, urlTimeout)
	defer cancel()
	client := pluginsdk.HTTPClient(ctx)
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return fmt.Errorf("too many redirects")
		}
		if !strings.EqualFold(req.URL.Host, u.Host) || (u.Scheme == "https" && req.URL.Scheme != "https") {
			return fmt.Errorf("refusing a redirect from %s to %s", u.Host, req.URL.Host)
		}
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return sourceFile{}, fmt.Errorf("fetching %s: %w", display, err)
	}
	req.Header.Set("Accept", "text/csv, text/turtle, application/n-triples;q=0.9, */*;q=0.5")
	resp, err := client.Do(req)
	if err != nil {
		return sourceFile{}, fmt.Errorf("fetching %s: %w", display, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return sourceFile{}, fmt.Errorf("fetching %s: HTTP %d", display, resp.StatusCode)
	}
	format, delim, err := formatOf(c.Format, u.Path, resp.Header.Get("Content-Type"))
	if err != nil {
		return sourceFile{}, err
	}
	data, err := readLimited(resp.Body, int64(c.MaxFileBytes), display)
	if err != nil {
		return sourceFile{}, err
	}
	return sourceFile{name: display, format: format, delimiter: delim, data: data}, nil
}

// displayURL is a URL without its credentials or query string, either of which may hold a secret, for messages
// and metadata.
func displayURL(u *url.URL) string {
	clean := *u
	clean.User = nil
	clean.RawQuery = ""
	clean.Fragment = ""
	return clean.String()
}

// formatOf decides how to read a file: the configured format, or else the file's extension, or else for a URL its
// content type.
func formatOf(configured, name, contentType string) (string, rune, error) {
	ext := strings.ToLower(path.Ext(filepath.ToSlash(name)))
	delim := ','
	if ext == ".tsv" {
		delim = '\t'
	}
	if configured != "" && configured != formatAuto {
		return configured, delim, nil
	}
	switch ext {
	case ".csv", ".tsv":
		return formatCSV, delim, nil
	case ".ttl", ".turtle", ".nt":
		return formatSKOS, delim, nil
	}
	if mt, _, err := mime.ParseMediaType(contentType); err == nil {
		switch mt {
		case "text/csv":
			return formatCSV, ',', nil
		case "text/tab-separated-values":
			return formatCSV, '\t', nil
		case "text/turtle", "application/x-turtle", "application/n-triples":
			return formatSKOS, ',', nil
		}
	}
	return "", 0, fmt.Errorf("cannot tell how to read %s from its extension; set format to csv or skos", name)
}
