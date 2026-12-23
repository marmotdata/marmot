package proxmox

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const publishedAPI = "https://pve.proxmox.com/pve-docs/api-viewer/apidoc.js"

type published struct {
	Path     string      `json:"path"`
	Children []published `json:"children"`
	Info     map[string]struct {
		AllowToken any `json:"allowtoken"`
		Parameters struct {
			Properties map[string]any `json:"properties"`
		} `json:"parameters"`
		Returns struct {
			Properties map[string]any `json:"properties"`
			Items      struct {
				Properties map[string]any `json:"properties"`
			} `json:"items"`
		} `json:"returns"`
	} `json:"info"`
}

// TestPublishedAPI holds every call the plugin makes against the description Proxmox publishes: the path, that a token may use it, the query keys and the fields read. The description is under the AGPL, so it is downloaded for the run and no part of it is kept here. It runs when MARMOT_PROXMOX_PUBLISHED_API is set.
func TestPublishedAPI(t *testing.T) {
	if os.Getenv("MARMOT_PROXMOX_PUBLISHED_API") == "" {
		t.Skip("set MARMOT_PROXMOX_PUBLISHED_API=1 to download Proxmox's API description and check against it")
	}
	client := http.Client{Timeout: time.Minute}
	res, err := client.Get(publishedAPI)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	require.Equal(t, http.StatusOK, res.StatusCode)
	data, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	require.NoError(t, err)
	var roots []published
	_, list, found := strings.Cut(string(data), "[")
	require.True(t, found)
	require.NoError(t, json.NewDecoder(strings.NewReader("["+list)).Decode(&roots))

	known := map[string]published{}
	var walk func([]published)
	walk = func(list []published) {
		for _, p := range list {
			known[p.Path] = p
			walk(p.Children)
		}
	}
	walk(roots)
	for _, c := range changes {
		post, ok := known[c.path].Info["POST"]
		if assert.True(t, ok, "POST %s is not published", c.path) {
			assert.EqualValues(t, 1, post.AllowToken, c.path)
			for _, q := range c.query {
				assert.Contains(t, post.Parameters.Properties, q, c.path)
			}
		}
	}
	for _, c := range allowed {
		get, ok := known[c.path].Info["GET"]
		if !assert.True(t, ok, "GET %s is not published", c.path) {
			continue
		}
		assert.EqualValues(t, 1, get.AllowToken, "%s and tokens", c.path)
		for _, q := range c.query {
			assert.Contains(t, get.Parameters.Properties, q, c.path)
		}
		fields := get.Returns.Properties
		if fields == nil {
			fields = get.Returns.Items.Properties
		}
		for _, f := range c.fields {
			assert.Contains(t, fields, f, c.path)
		}
	}
}
