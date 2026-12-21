package datacontract

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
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

// sourceFile is one file as read: its name for messages and metadata, the URL to link it by when one is known, and its bytes.
type sourceFile struct {
	name string
	link string
	data []byte
}

const urlTimeout = 60 * time.Second

// readFiles reads every file the config selects, sorted by name so runs see them in the same order. Selecting no file at all fails the run: an empty folder is far more likely a wrong path than a real one.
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
		data, err := readLocal(local, int64(c.MaxFileBytes))
		if err != nil {
			return nil, err
		}
		name := filepath.Base(local)
		return []sourceFile{{name: name, link: c.linkFor(name), data: data}}, nil
	}

	names, err := listDir(ctx, local, c)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("no files under %s match include %s", c.Path, strings.Join(c.Include, ", "))
	}
	files := make([]sourceFile, 0, len(names))
	for _, rel := range names {
		data, err := readLocal(filepath.Join(local, filepath.FromSlash(rel)), int64(c.MaxFileBytes))
		if err != nil {
			return nil, err
		}
		files = append(files, sourceFile{name: rel, link: c.linkFor(rel), data: data})
	}
	return files, nil
}

// linkFor is the URL of a file inside path when link_base is set, or "".
func (c *Config) linkFor(rel string) string {
	if c.LinkBase == "" {
		return ""
	}
	return strings.TrimSuffix(c.LinkBase, "/") + "/" + strings.TrimPrefix(rel, "/")
}

// listDir returns the slash-separated paths of the regular files under root that include selects and exclude does not. Hidden files and folders are skipped, and symbolic links are never followed, so nothing outside the folder the config names is read.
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

// fetchURL downloads the one file a URL names. Redirects are followed only within the same host, so the plugin reads nothing but the source the config gives it.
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
	req.Header.Set("Accept", "application/yaml, application/json;q=0.9, */*;q=0.5")
	resp, err := client.Do(req)
	if err != nil {
		return sourceFile{}, fmt.Errorf("fetching %s: %w", display, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return sourceFile{}, fmt.Errorf("fetching %s: HTTP %d", display, resp.StatusCode)
	}
	data, err := readLimited(resp.Body, int64(c.MaxFileBytes), display)
	if err != nil {
		return sourceFile{}, err
	}
	return sourceFile{name: display, link: display, data: data}, nil
}

// displayURL is a URL without its credentials or query string, either of which may hold a secret, for messages and metadata.
func displayURL(u *url.URL) string {
	clean := *u
	clean.User = nil
	clean.RawQuery = ""
	clean.Fragment = ""
	return clean.String()
}
