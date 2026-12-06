package markdown

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// SilverBullet serves the plain Markdown files of a space under /.fs, the
// same API its own clients sync with (docs/Integrations/HTTP API.md in the
// SilverBullet repository, checked against 3.0.1):
//
//	GET /.fs           a JSON array of {name, lastModified, size, perm, ...}
//	GET /.fs/<path>    the file; ETag "sha256:<hex>" with Accept: application/octet-stream
//	PUT /.fs/<path>    writes the body; If-Match "sha256:<hex>" makes it conditional, 412 if not met
//
// Requests carry X-Sync-Mode so the server answers with files rather than
// redirecting to its UI, and authenticate with an API token from the
// SilverBullet dashboard as a bearer token.

// tokenEnv is read when the config carries no token, so a runner can keep
// it out of the pipeline file.
const tokenEnv = "SILVERBULLET_TOKEN"

// errStale is returned when a file changed after it was read or planned.
var errStale = errors.New("changed since it was read; read it and plan the edit again")

// sbFile is one entry of SilverBullet's file listing.
type sbFile struct {
	Name         string `json:"name"`
	LastModified int64  `json:"lastModified"`
	Size         int64  `json:"size"`
	Perm         string `json:"perm"`
}

type silverBullet struct {
	base   *url.URL
	token  string
	folder string
	http   *http.Client
}

func newSilverBullet(c *SilverBulletConfig) (*silverBullet, error) {
	base, err := parseSilverBulletURL(c.URL, c.AllowHTTP)
	if err != nil {
		return nil, err
	}
	token := c.Token
	if token == "" {
		token = envToken()
	}
	return &silverBullet{
		base:   base,
		token:  token,
		folder: strings.Trim(c.Folder, "/"),
		http: &http.Client{
			Timeout: 30 * time.Second,
			// A redirect could carry the token to another host, so none is
			// followed: SilverBullet answers API requests directly.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// parseSilverBulletURL accepts an http(s) URL with a host and nothing after
// its path. Plain http is refused unless the host is loopback or the
// config allows it, since the token travels with every request.
func parseSilverBulletURL(raw string, allowHTTP bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("silverbullet.url %q must be an http or https URL with a host and no credentials, query or fragment", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !allowHTTP && !isLoopback(u.Hostname()) {
			return nil, fmt.Errorf("silverbullet.url %q is plain http, which would send the token unencrypted; use https, or set silverbullet.allow_http for a host on a private network", raw)
		}
	default:
		return nil, fmt.Errorf("silverbullet.url %q must start with http:// or https://", raw)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return u, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// fsURL is the /.fs URL of a path in the space, each segment escaped.
func (s *silverBullet) fsURL(spacePath string) string {
	u := *s.base
	if spacePath == "" {
		return u.String() + "/.fs"
	}
	return joinURL(u.String()+"/.fs", spacePath)
}

// spacePath turns a path relative to the configured folder into one
// relative to the space.
func (s *silverBullet) spacePath(p string) string {
	if s.folder == "" {
		return p
	}
	return s.folder + "/" + p
}

func (s *silverBullet) name() string { return backendSilverBullet }
func (s *silverBullet) close()       {}

func (s *silverBullet) request(ctx context.Context, method, target string, body []byte) (*http.Request, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Sync-Mode", "true")
	req.Header.Set("User-Agent", "marmot-plugin-markdown")
	if s.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	return req, nil
}

func (s *silverBullet) list(ctx context.Context) ([]file, error) {
	req, err := s.request(ctx, http.MethodGet, s.fsURL(""), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("listing SilverBullet files: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if err := statusError(resp, "listing SilverBullet files"); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, fmt.Errorf("reading SilverBullet's file list: %w", err)
	}
	var files []sbFile
	if err := json.Unmarshal(data, &files); err != nil {
		// Asked with ?folders=1 a newer server answers {files, folders};
		// accept that shape too in case a proxy or later version adds it.
		var wrapped struct {
			Files []sbFile `json:"files"`
		}
		if err2 := json.Unmarshal(data, &wrapped); err2 != nil {
			return nil, fmt.Errorf("decoding SilverBullet's file list: %w", err)
		}
		files = wrapped.Files
	}
	prefix := ""
	if s.folder != "" {
		prefix = s.folder + "/"
	}
	var out []file
	for _, f := range files {
		if !strings.HasPrefix(f.Name, prefix) {
			continue
		}
		rel := strings.TrimPrefix(f.Name, prefix)
		if checkRelPath(rel) != nil || hiddenPath(rel) {
			continue
		}
		out = append(out, file{path: rel, size: f.Size})
	}
	return out, nil
}

func (s *silverBullet) read(ctx context.Context, p string, max int64) ([]byte, error) {
	data, _, err := s.readWithRevision(ctx, p, max)
	return data, err
}

// readWithRevision reads a file and the revision SilverBullet holds for
// it, which a conditional write is checked against.
func (s *silverBullet) readWithRevision(ctx context.Context, p string, max int64) ([]byte, string, error) {
	if err := checkRelPath(p); err != nil {
		return nil, "", err
	}
	req, err := s.request(ctx, http.MethodGet, s.fsURL(s.spacePath(p)), nil)
	if err != nil {
		return nil, "", err
	}
	// The octet-stream form's ETag is the content revision writes are
	// conditioned on; a browser-style read gets a different tag.
	req.Header.Set("Accept", "application/octet-stream")
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("reading %s from SilverBullet: %w", p, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, "", fmt.Errorf("%s: %w", p, errNotFound)
	}
	if err := statusError(resp, "reading "+p+" from SilverBullet"); err != nil {
		return nil, "", err
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, "", fmt.Errorf("reading %s from SilverBullet: %w", p, err)
	}
	if int64(len(data)) > max {
		return nil, "", fmt.Errorf("%s: %w", p, errTooLarge)
	}
	return data, revisionOf(data), nil
}

// write replaces a file only if its content still has the given revision.
// The If-Match header makes SilverBullet check that atomically under its
// own lock. Servers before conditional writes ignore the header, so the
// caller has already compared a fresh read just before.
func (s *silverBullet) write(ctx context.Context, p string, content []byte, ifRevision, origin string) error {
	if err := checkRelPath(p); err != nil {
		return err
	}
	req, err := s.request(ctx, http.MethodPut, s.fsURL(s.spacePath(p)), content)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "text/markdown; charset=utf-8")
	req.Header.Set("If-Match", `"`+ifRevision+`"`)
	// SilverBullet attributes a write by its source; "external" is the one
	// it declares for writes from outside its own clients.
	req.Header.Set("X-Source", "external")
	req.Header.Set("X-Client-Id", origin)
	resp, err := s.http.Do(req)
	if err != nil {
		return fmt.Errorf("writing %s to SilverBullet: %w", p, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusPreconditionFailed {
		return fmt.Errorf("%s %w", p, errStale)
	}
	return statusError(resp, "writing "+p+" to SilverBullet")
}

// link is the page's address in SilverBullet's UI: its path without .md.
func (s *silverBullet) link(p string) string {
	page := strings.TrimSuffix(s.spacePath(p), ".md")
	return joinURL(s.base.String(), page)
}

func (s *silverBullet) repoPath(string) string { return "" }

// statusError turns a non-2xx answer into an error that says what to fix,
// without echoing the response body, which a misconfigured proxy could
// fill with anything.
func statusError(resp *http.Response, doing string) error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("%s: SilverBullet answered %d; check silverbullet.token is an API token with access to the space", doing, resp.StatusCode)
	case http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusMovedPermanently:
		return fmt.Errorf("%s: SilverBullet redirected to %q, which usually means the request was not authenticated", doing, resp.Header.Get("Location"))
	}
	return fmt.Errorf("%s: SilverBullet answered %d", doing, resp.StatusCode)
}

// revisionOf is a file's revision as SilverBullet writes it in an ETag:
// sha256 of the exact bytes. Every backend uses it, so a revision read
// from read_entry_source means the same thing everywhere.
func revisionOf(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func escapeSegment(s string) string { return url.PathEscape(s) }
