package markdown

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lock takes away the right to read a file, which root keeps whatever its mode says.
func lock(t *testing.T, root, rel string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	full := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.Chmod(full, 0))
	t.Cleanup(func() { _ = os.Chmod(full, 0o600) }) //nolint:gosec // G302: only the test's own user may read it
}

func unders(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, part := range result.NotRead {
		out = append(out, part.Under)
	}
	return out
}

func TestAFileThatCannotBeReadIsNamedAsNotRead(t *testing.T) {
	for _, kind := range []string{backendLocal, backendGit, backendS3} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, root, "runbooks/lag.md", "---\nkind: runbook\n---\n# Lag\n")
			writeFile(t, root, "facts/one.md", "---\nkind: fact\n---\n# One\n")
			c, err := loadConfig(pluginsdk.RawConfig{"path": root, "collection": "handbook"})
			require.NoError(t, err)
			b := &dirBackend{kind: kind, root: root}
			entries, unread, err := discoverEntries(t.Context(), c, b)
			require.NoError(t, err)
			require.Len(t, entries, 2)
			assert.Empty(t, unread)
			was := *entries[1].asset.MRN

			lock(t, root, "runbooks/lag.md")
			entries, unread, err = discoverEntries(t.Context(), c, b)
			require.NoError(t, err)
			require.Len(t, entries, 1)
			assert.Contains(t, unders(&pluginsdk.DiscoveryResult{NotRead: unread}), was)
			for _, part := range unread {
				assert.Equal(t, "The file runbooks/lag.md could not be read: permission denied. Give whoever runs the plugin read access, or list such files under exclude.", part.Reason)
			}
		})
	}
}

func TestADeletedFileIsNotNamedAsNotRead(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "a.md", "---\nkind: fact\n---\n# A\n")
	writeFile(t, root, "b.md", "---\nkind: fact\n---\n# B\n")
	writeFile(t, root, "large.md", "---\nkind: fact\n---\n"+strings.Repeat("x", 200))
	config := pluginsdk.RawConfig{"path": root, "max_file_bytes": 100}
	require.NoError(t, os.Remove(filepath.Join(root, "b.md")))
	result := discover(t, config)
	assert.Equal(t, []string{"a.md"}, keys(byPath(result)))
	assert.Empty(t, result.NotRead)

	// One that goes between the listing and the reading is deleted too
	c, err := loadConfig(config)
	require.NoError(t, err)
	entries, unread, err := discoverEntries(t.Context(), c, listsMore{&dirBackend{kind: backendLocal, root: root}, "b.md"})
	require.NoError(t, err)
	assert.Len(t, entries, 1)
	assert.Empty(t, unread)
}

// listsMore lists a file that is not there any more.
type listsMore struct {
	*dirBackend
	gone string
}

func (l listsMore) list(ctx context.Context) ([]file, error) {
	files, err := l.dirBackend.list(ctx)
	return append(files, file{path: l.gone, size: 1}), err
}

func TestManyUnreadFilesAreNotNamedOneByOne(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "readable.md", "---\nkind: fact\n---\n# Readable\n")
	for i := range maxNamedUnread + 5 {
		rel := fmt.Sprintf("f%02d.md", i)
		writeFile(t, root, rel, "---\nkind: fact\n---\n# F\n")
		lock(t, root, rel)
	}
	reasons := map[string]bool{}
	for _, part := range discover(t, pluginsdk.RawConfig{"path": root}).NotRead {
		reasons[part.Reason] = true
	}
	assert.Len(t, reasons, maxNamedUnread+1)
	assert.Contains(t, reasons, "5 more files could not be read. Give whoever runs the plugin read access, or list such files under exclude.")
}

// The copy of an S3 prefix is all of it or an error, which fails the run and so removes nothing.
func TestAnObjectThatCannotBeReadFailsTheRun(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Query().Has("list-type"):
			_, _ = w.Write([]byte(`<?xml version="1.0"?><ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>docs/a.md</Key><Size>30</Size></Contents><Contents><Key>docs/b.md</Key><Size>30</Size></Contents></ListBucketResult>`))
		case strings.HasSuffix(r.URL.Path, "a.md"):
			_, _ = w.Write([]byte("---\nkind: fact\n---\n# A\n"))
		default:
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<?xml version="1.0"?><Error><Code>AccessDenied</Code><Message>Access Denied</Message></Error>`))
		}
	}))
	defer srv.Close()
	_, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{
		"path": "s3://bucket/docs/", "source_type": "s3",
		"s3_source": map[string]any{"credentials": map[string]any{"id": "test", "secret": "test", "region": "us-east-1", "endpoint": srv.URL}},
	})
	require.ErrorContains(t, err, "AccessDenied")
}
