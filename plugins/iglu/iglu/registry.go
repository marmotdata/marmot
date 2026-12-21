package iglu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// maxResponseBytes bounds one response or file, well above any real schema list.
	maxResponseBytes = 64 << 20
	// staticConcurrency is how many schemas are fetched from a static repository at once.
	staticConcurrency = 8
)

// version is one version of a schema as a registry returns it.
type version struct {
	Key  schemaKey
	Body json.RawMessage
	// Public, CreatedAt and UpdatedAt come only from an Iglu Server.
	Public    *bool
	CreatedAt string
	UpdatedAt string
}

// selfDescribing is the part of a self-describing schema and an Iglu Server's metadata that identifies it.
type selfDescribing struct {
	Self struct {
		Vendor      string `json:"vendor"`
		Name        string `json:"name"`
		Format      string `json:"format"`
		Version     string `json:"version"`
		Description string `json:"description"`
	} `json:"self"`
	Description string `json:"description"`
	Metadata    *struct {
		CreatedAt string `json:"createdAt"`
		UpdatedAt string `json:"updatedAt"`
		IsPublic  *bool  `json:"isPublic"`
	} `json:"metadata"`
}

func (s selfDescribing) key() (schemaKey, error) {
	return newSchemaKey(s.Self.Vendor, s.Self.Name, s.Self.Format, s.Self.Version)
}

// description is the schema's description: self.description when set, else the top-level description.
func description(body json.RawMessage) string {
	var s selfDescribing
	if json.Unmarshal(body, &s) != nil {
		return ""
	}
	if d := strings.TrimSpace(s.Self.Description); d != "" {
		return d
	}
	return strings.TrimSpace(s.Description)
}

type httpError struct {
	URL    string
	Status int
	Body   string
}

func (e *httpError) Error() string {
	msg := fmt.Sprintf("GET %s answered %d", e.URL, e.Status)
	if e.Body != "" {
		msg += ": " + e.Body
	}
	switch e.Status {
	case http.StatusUnauthorized, http.StatusForbidden:
		msg += " (check api_key)"
	}
	return msg
}

func get(ctx context.Context, client *http.Client, url, apiKey string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if apiKey != "" {
		req.Header.Set("apikey", apiKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", url, err)
	}
	if len(body) > maxResponseBytes {
		return nil, fmt.Errorf("GET %s returned more than %d bytes", url, maxResponseBytes)
	}
	if resp.StatusCode != http.StatusOK {
		snippet := strings.TrimSpace(string(body))
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		return nil, &httpError{URL: url, Status: resp.StatusCode, Body: snippet}
	}
	return body, nil
}

// readServer lists every schema version an Iglu Server serves to the configured API key, with each one's body and metadata, in one call.
func readServer(ctx context.Context, client *http.Client, config *Config) ([]version, error) {
	body, err := get(ctx, client, config.URL+"/api/schemas?repr=meta", config.APIKey)
	if err != nil {
		return nil, err
	}
	var items []json.RawMessage
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, fmt.Errorf("reading the schema list: %w", err)
	}
	out := make([]version, 0, len(items))
	for _, raw := range items {
		var s selfDescribing
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("reading a schema from the list: %w", err)
		}
		key, err := s.key()
		if err != nil {
			return nil, fmt.Errorf("reading a schema from the list: %w", err)
		}
		if !config.wants(key.family()) {
			continue
		}
		v := version{Key: key, Body: raw}
		if s.Metadata != nil {
			v.Public, v.CreatedAt, v.UpdatedAt = s.Metadata.IsPublic, s.Metadata.CreatedAt, s.Metadata.UpdatedAt
		}
		out = append(out, v)
	}
	return out, nil
}

// staticKeys is the schema keys to read from a static repository: the configured ones, else the repository's /schemas index, the list Iglu Central and repositories built the same way publish.
func staticKeys(ctx context.Context, client *http.Client, config *Config) ([]schemaKey, error) {
	if len(config.SchemaKeys) > 0 {
		return config.keys, nil
	}
	body, err := get(ctx, client, config.URL+"/schemas", "")
	if err != nil {
		var he *httpError
		if errors.As(err, &he) && (he.Status == http.StatusNotFound || he.Status == http.StatusForbidden) {
			return nil, fmt.Errorf("the repository publishes no schema index at %s/schemas, so list the schemas to read in schema_keys", config.URL)
		}
		return nil, fmt.Errorf("reading the schema index: %w", err)
	}
	var uris []string
	if err := json.Unmarshal(body, &uris); err != nil {
		return nil, fmt.Errorf("reading the schema index at %s/schemas: %w", config.URL, err)
	}
	keys := make([]schemaKey, 0, len(uris))
	for _, u := range uris {
		k, err := parseSchemaKey(u)
		if err != nil {
			return nil, fmt.Errorf("reading the schema index: %w", err)
		}
		keys = append(keys, k)
	}
	return keys, nil
}

// readStatic fetches each schema version from a static repository, which serves them at /schemas/vendor/name/format/version and has no listing API. A version that cannot be read fails the run.
func readStatic(ctx context.Context, client *http.Client, config *Config) ([]version, error) {
	keys, err := staticKeys(ctx, client, config)
	if err != nil {
		return nil, err
	}
	var wanted []schemaKey
	for _, k := range keys {
		if config.wants(k.family()) {
			wanted = append(wanted, k)
		}
	}
	out := make([]version, len(wanted))
	errs := make([]error, len(wanted))
	var wg sync.WaitGroup
	sem := make(chan struct{}, staticConcurrency)
	for i, k := range wanted {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			body, err := get(ctx, client, config.URL+"/schemas/"+k.path(), "")
			if err != nil {
				errs[i] = fmt.Errorf("reading %s: %w", k, err)
				return
			}
			if !json.Valid(body) {
				errs[i] = fmt.Errorf("reading %s: the repository did not return JSON", k)
				return
			}
			out[i] = version{Key: k, Body: body}
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return out, nil
}

// readDirectory reads schemas from a directory in Iglu's layout, schemas/vendor/name/format/version, or from the schemas directory itself.
func readDirectory(config *Config) ([]version, error) {
	root := config.Directory
	if info, err := os.Stat(filepath.Join(root, "schemas")); err == nil && info.IsDir() {
		root = filepath.Join(root, "schemas")
	}
	if info, err := os.Stat(root); err != nil {
		return nil, fmt.Errorf("directory: %w", err)
	} else if !info.IsDir() {
		return nil, fmt.Errorf("directory: %s is not a directory", root)
	}
	var only map[schemaKey]bool
	if len(config.keys) > 0 {
		only = map[schemaKey]bool{}
		for _, k := range config.keys {
			only[k] = true
		}
	}
	// Reading through os.Root keeps every file inside the directory, even one a symlink points out of it.
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("directory: %w", err)
	}
	defer dir.Close()
	fsys := dir.FS()
	var out []version
	err = fs.WalkDir(fsys, ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		parts := strings.Split(rel, "/")
		if d.IsDir() {
			if len(parts) >= 4 && rel != "." {
				return fs.SkipDir
			}
			return nil
		}
		if len(parts) != 4 {
			return nil
		}
		key, err := newSchemaKey(parts[0], parts[1], parts[2], parts[3])
		if err != nil {
			// A README or a draft file is not a schema version.
			return nil
		}
		if (only != nil && !only[key]) || !config.wants(key.family()) {
			return nil
		}
		body, err := fs.ReadFile(fsys, rel)
		if err != nil {
			return err
		}
		if !json.Valid(body) {
			return fmt.Errorf("%s is not JSON", rel)
		}
		out = append(out, version{Key: key, Body: body})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", root, err)
	}
	if only != nil {
		found := map[schemaKey]bool{}
		for _, v := range out {
			found[v.Key] = true
		}
		for _, k := range config.keys {
			if !found[k] && config.wants(k.family()) {
				return nil, fmt.Errorf("schema_keys: %s is not in %s", k, root)
			}
		}
	}
	return out, nil
}

func httpClient(ctx context.Context) *http.Client {
	return pluginsdk.HTTPClient(ctx)
}
