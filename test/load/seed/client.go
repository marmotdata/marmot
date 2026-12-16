package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// readEnvFile reads the KEY=VALUE lines of an e2e stack env file.
func readEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	env := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if ok {
			env[k] = v
		}
	}
	return env, sc.Err()
}

// targetEnvFile finds the env file the e2e suite uses: MARMOT_E2E_TARGET, else the named stack's .stack-<name>/env, else the default stack's.
func targetEnvFile(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	if v := os.Getenv("MARMOT_E2E_TARGET"); v != "" {
		return v
	}
	dir := ".stack"
	if n := os.Getenv("E2E_STACK_NAME"); n != "" {
		dir = ".stack-" + n
	}
	exe, _ := os.Getwd()
	return filepath.Join(exe, "..", "..", "e2e", "stack", dir, "env")
}

type client struct {
	base string
	key  string
	http *http.Client
}

type apiError struct {
	Status int
	Body   string
}

func (e *apiError) Error() string { return fmt.Sprintf("status %d: %s", e.Status, e.Body) }

// do sends one JSON request and decodes a JSON response into out when out is not nil; any status outside 2xx is an error.
func (c *client) do(method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("X-API-Key", c.key)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		if len(raw) > 500 {
			raw = raw[:500]
		}
		return &apiError{Status: resp.StatusCode, Body: string(raw)}
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func newClient(env map[string]string) (*client, error) {
	base, key := env["MARMOT_URL"], env["MARMOT_API_KEY"]
	if base == "" || key == "" {
		return nil, fmt.Errorf("env file needs MARMOT_URL and MARMOT_API_KEY")
	}
	return &client{base: strings.TrimRight(base, "/"), key: key, http: &http.Client{Timeout: 10 * time.Minute}}, nil
}
