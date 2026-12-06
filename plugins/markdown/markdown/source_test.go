package markdown

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// copyHandbook copies the fixture folder somewhere a test may add files to.
func copyHandbook(t *testing.T) string {
	t.Helper()
	dst := t.TempDir()
	src := filepath.Join("testdata", "handbook")
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o750)
		}
		data, err := os.ReadFile(p) //nolint:gosec // test fixture
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), data, 0o600)
	})
	require.NoError(t, err)
	return dst
}

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
	require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
}

func discover(t *testing.T, config pluginsdk.RawConfig) *pluginsdk.DiscoveryResult {
	t.Helper()
	s := &Source{}
	_, err := s.Validate(config)
	require.NoError(t, err)
	result, err := s.Discover(context.Background(), config)
	require.NoError(t, err)
	return result
}

func byPath(result *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		out[a.Metadata["source_path"].(string)] = a
	}
	return out
}

func knowledgeOf(a pluginsdk.Asset) map[string]any {
	return a.Metadata["knowledge"].(map[string]any)
}

func TestDiscoverHandbook(t *testing.T) {
	root := copyHandbook(t)
	result := discover(t, pluginsdk.RawConfig{
		"path":       root,
		"collection": "handbook",
		"kind_mapping": []any{
			map[string]any{"pattern": "runbooks/**", "kind": "runbook"},
		},
		"tags": []any{"handbook", "${knowledge.kind}"},
	})
	assets := byPath(result)
	assert.ElementsMatch(t, []string{
		"runbooks/restart-kafka.md",
		"adr/0000-count-mrr-from-subscriptions.md",
		"adr/0001-count-mrr-from-invoices.md",
		"policies/expenses.md",
		"reference/vendor-docs.md",
	}, keys(assets), "no frontmatter, marmot: false, an unknown kind, broken frontmatter, hidden folders and non-Markdown files are all skipped")

	t.Run("runbook from folder mapping", func(t *testing.T) {
		a := assets["runbooks/restart-kafka.md"]
		assert.Equal(t, "Runbook", a.Type)
		assert.Equal(t, "Restart the Kafka consumers", *a.Name)
		assert.Equal(t, "Use this when the orders consumers stop making progress and lag keeps growing.", *a.Description)
		assert.Equal(t, "mrn://asset/runbook/markdown/handbook.runbooks.restart-kafka", *a.MRN)
		assert.Equal(t, []string{"Markdown"}, a.Providers)
		assert.ElementsMatch(t, []string{"kafka", "on-call", "handbook", "runbook"}, a.Tags)
		k := knowledgeOf(a)
		assert.Equal(t, "runbook", k["kind"])
		assert.Equal(t, "active", k["status"], "the kind's default status")
		assert.Equal(t, "2027-01-15", k["review_by"], "an unquoted YAML date")
		assert.Equal(t, []string{"team:Data Platform", "alice@example.com"}, a.Metadata["owners"])
		assert.Equal(t, map[string]any{
			"triggers":           []any{"KafkaConsumerLagHigh"},
			"escalation_contact": "#data-platform on-call",
		}, k["fields"], "top-level keys that name the kind's details are taken as details")
		assert.Equal(t, []map[string]any{
			{"relation": "applies_to", "target": "mrn://asset/topic/kafka/orders"},
			{"relation": "applies_to", "target": "orders-consumer"},
		}, k["links"])
		assert.Nil(t, k["problems"])
		assert.Equal(t, "local", a.Metadata["source_backend"])
		assert.Regexp(t, `^sha256:[0-9a-f]{64}$`, a.Metadata["source_revision"])
		// The same path under every other kind, so a change of kind moves the asset.
		assert.Len(t, a.PreviousMRNs, len(kinds)-1)
		assert.Contains(t, a.PreviousMRNs, "mrn://asset/guide/markdown/handbook.runbooks.restart-kafka")
	})

	t.Run("decision with id, supersedes and renamed_from", func(t *testing.T) {
		a := assets["adr/0001-count-mrr-from-invoices.md"]
		old := assets["adr/0000-count-mrr-from-subscriptions.md"]
		assert.Equal(t, "Decision", a.Type)
		assert.Equal(t, "Count MRR from paid invoices", *a.Name)
		assert.Equal(t, "MRR is counted from paid recurring invoice lines.", *a.Description)
		assert.Equal(t, "mrn://asset/decision/markdown/handbook.mrr-from-invoices", *a.MRN, "the id, not the path")
		k := knowledgeOf(a)
		assert.Equal(t, "accepted", k["status"], "a status label is matched to its value")
		assert.Equal(t, map[string]any{"decided_at": "2026-04-02", "deciders": []any{"Billing", "Data platform"}}, k["fields"])
		assert.Equal(t, *old.MRN, k["supersedes"])
		assert.Equal(t, "2026-05-01", k["effective_from"])
		assert.Equal(t, []map[string]any{{"relation": "documents", "target": "mrn://asset/table/bigquery/analytics.marts.fct_mrr"}}, k["links"])
		assert.Contains(t, a.PreviousMRNs, "mrn://asset/decision/markdown/handbook.decisions.mrr", "a path it was renamed from")
		assert.Equal(t, "superseded", knowledgeOf(old)["status"])
	})

	t.Run("problems are reported, not fatal", func(t *testing.T) {
		k := knowledgeOf(assets["policies/expenses.md"])
		assert.Equal(t, "in_review", k["status"])
		assert.Equal(t, map[string]any{"audience": "Everyone"}, k["fields"])
		assert.ElementsMatch(t, []string{
			"approved_at must be a date written as YYYY-MM-DD",
		}, k["problems"], "cost_centre is not a policy detail and is left alone, like any other attribute")

		ref := knowledgeOf(assets["reference/vendor-docs.md"])
		assert.Equal(t, []string{"a reference needs url"}, ref["problems"])
	})

	t.Run("write-ups", func(t *testing.T) {
		docs := map[string]string{}
		for _, d := range result.Documentation {
			docs[d.MRN] = d.Content
			assert.Equal(t, "Markdown", d.Source)
		}
		body := docs[*assets["runbooks/restart-kafka.md"].MRN]
		assert.NotContains(t, body, "# Restart the Kafka consumers", "the title is shown above the write-up already")
		assert.Contains(t, body, "## Steps")
		assert.Contains(t, docs[*assets["adr/0001-count-mrr-from-invoices.md"].MRN], "## Context")
	})

	t.Run("summary skips comments and keeps prose", func(t *testing.T) {
		a := assets["policies/expenses.md"]
		assert.Equal(t, "Expenses policy", *a.Name)
		assert.Equal(t, "Claim expenses within 30 days through the portal. Receipts are required over £25.", *a.Description)
	})
}

func keys(m map[string]pluginsdk.Asset) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestDiscoverWithoutFrontmatterAndDefaultKind(t *testing.T) {
	root := copyHandbook(t)
	writeFile(t, root, "AGENTS.md", "# Agent instructions\n\nRun make test before every commit.\n")
	result := discover(t, pluginsdk.RawConfig{
		"path":                        root,
		"include_without_frontmatter": true,
		"include":                     []any{"notes/*.md", "AGENTS.md"},
		"kind_mapping":                []any{map[string]any{"pattern": "AGENTS.md", "kind": "guide"}},
		"default_kind":                "fact",
	})
	assets := byPath(result)
	assert.Equal(t, "Guide", assets["AGENTS.md"].Type)
	assert.Equal(t, "Agent instructions", *assets["AGENTS.md"].Name)
	assert.Equal(t, "Fact", assets["notes/scratch.md"].Type)
	_, ok := assets["notes/opted-out.md"]
	assert.False(t, ok, "marmot: false still opts out")
}

func TestDiscoverSingleFile(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "AGENTS.md", "---\nkind: guide\naudience: Coding agents\n---\n# How we work\n\nBritish English.\n")
	result := discover(t, pluginsdk.RawConfig{"path": filepath.Join(root, "AGENTS.md")})
	require.Len(t, result.Assets, 1)
	assert.Equal(t, "AGENTS.md", result.Assets[0].Metadata["source_path"])
	assert.Equal(t, "mrn://asset/guide/markdown/agents.agents", *result.Assets[0].MRN)
}

func TestDiscoverNeverReadsSecrets(t *testing.T) {
	root := copyHandbook(t)
	// Built at run time so no credential-shaped fixture sits in the repository.
	key := "AKIA" + "ABCDEFGHIJKLMNOP"
	writeFile(t, root, ".env", "---\nkind: fact\n---\nAWS_KEY="+key+"\n")
	writeFile(t, root, "deploy/secrets.sops.yaml", "---\nkind: fact\n---\n")
	writeFile(t, root, "deploy/prod.env", "---\nkind: fact\n---\n")
	writeFile(t, root, "facts/encrypted.md", "---\nkind: fact\n---\npassword: ENC[AES256_GCM,data:abc,iv:def,tag:ghi,type:str]\n")
	writeFile(t, root, "facts/leaky.md", "---\nkind: fact\nquestion: \"Which key? "+key+"\"\n---\n# Leaky\n\nThe key is "+key+" and the password: hunter2hunter2.\n\npassword: required for login\n")

	result := discover(t, pluginsdk.RawConfig{"path": root, "include": []any{"**/*"}})
	assets := byPath(result)
	for _, p := range []string{".env", "deploy/secrets.sops.yaml", "deploy/prod.env", "facts/encrypted.md"} {
		_, ok := assets[p]
		assert.False(t, ok, "%s must never be read", p)
	}
	leaky, ok := assets["facts/leaky.md"]
	require.True(t, ok)
	assert.Equal(t, 3, leaky.Metadata["redactions"])
	assert.Equal(t, "Which key? REDACTED", knowledgeOf(leaky)["fields"].(map[string]any)["question"])
	assert.Equal(t, "The key is REDACTED and the password: REDACTED.", *leaky.Description)
	for _, d := range result.Documentation {
		assert.NotContains(t, d.Content, key)
		assert.NotContains(t, d.Content, "hunter2hunter2")
	}
	for _, d := range result.Documentation {
		if d.MRN == *leaky.MRN {
			assert.Contains(t, d.Content, "password: required for login", "prose that only names a secret stays")
		}
	}
}

func TestDiscoverDuplicateIdentity(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "a.md", "---\nkind: fact\nid: same\n---\n# A\n")
	writeFile(t, root, "b.md", "---\nkind: fact\nid: same\n---\n# B\n")
	result := discover(t, pluginsdk.RawConfig{"path": root})
	require.Len(t, result.Assets, 1)
	assert.Equal(t, "a.md", result.Assets[0].Metadata["source_path"], "the first by path keeps the identity")
}

func TestDiscoverSkipsSymlinks(t *testing.T) {
	outside := t.TempDir()
	writeFile(t, outside, "secret.md", "---\nkind: fact\n---\n# Outside\n")
	root := t.TempDir()
	writeFile(t, root, "inside.md", "---\nkind: fact\n---\n# Inside\n")
	require.NoError(t, os.Symlink(filepath.Join(outside, "secret.md"), filepath.Join(root, "link.md")))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "linked-dir")))
	result := discover(t, pluginsdk.RawConfig{"path": root})
	assert.Equal(t, []string{"inside.md"}, keys(byPath(result)))
}

func TestValidate(t *testing.T) {
	s := &Source{}
	dir := t.TempDir()
	cases := map[string]struct {
		config pluginsdk.RawConfig
		err    string
	}{
		"neither":         {pluginsdk.RawConfig{}, "set path"},
		"both":            {pluginsdk.RawConfig{"path": dir, "silverbullet": map[string]any{"url": "https://notes.example.com"}}, "not both"},
		"bad mapping":     {pluginsdk.RawConfig{"path": dir, "kind_mapping": []any{map[string]any{"pattern": "x/**", "kind": "memo"}}}, "not a kind"},
		"bad default":     {pluginsdk.RawConfig{"path": dir, "default_kind": "memo"}, "not a kind"},
		"missing folder":  {pluginsdk.RawConfig{"path": filepath.Join(dir, "nope")}, "no such file"},
		"plain http":      {pluginsdk.RawConfig{"silverbullet": map[string]any{"url": "http://notes.internal"}}, "plain http"},
		"url credentials": {pluginsdk.RawConfig{"silverbullet": map[string]any{"url": "https://u:p@notes.example.com"}}, "no credentials"},
		"hidden folder":   {pluginsdk.RawConfig{"silverbullet": map[string]any{"url": "https://notes.example.com", "folder": ".git"}}, "plain folder"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := s.Validate(tc.config)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.err)
		})
	}
	for _, ok := range []pluginsdk.RawConfig{
		{"path": dir},
		{"silverbullet": map[string]any{"url": "http://127.0.0.1:3000"}},
		{"silverbullet": map[string]any{"url": "http://silverbullet.notes.svc:3000", "allow_http": true}},
	} {
		_, err := s.Validate(ok)
		assert.NoError(t, err)
	}
}

func TestCollectionDefaults(t *testing.T) {
	cases := map[string]Config{
		"handbook":      {Path: "/srv/handbook"},
		"handbook/docs": {Path: "git::https://github.com/acme/handbook.git//docs?ref=main"},
		"acme-docs/kb":  {Path: "s3://acme-docs/kb/"},
		"notes.acme.io": {SilverBullet: &SilverBulletConfig{URL: "https://notes.acme.io"}},
		"chosen":        {Path: "/srv/handbook", Collection: "chosen"},
	}
	for want, c := range cases {
		assert.Equal(t, want, c.collection())
	}
}

func TestGitHubLinks(t *testing.T) {
	assert.Equal(t, "https://github.com/acme/handbook/blob/main", gitHubBlobBase("https://github.com/acme/handbook.git", "main"))
	assert.Empty(t, gitHubBlobBase("https://gitlab.com/acme/handbook.git", "main"), "other hosts' layouts are not guessed")
	assert.Empty(t, gitHubBlobBase("git@github.com:acme/handbook.git", "main"))

	b := &dirBackend{kind: backendGit, repoPrefix: "docs", linkBase: "https://github.com/acme/handbook/blob/main/docs"}
	assert.Equal(t, "https://github.com/acme/handbook/blob/main/docs/On%20call/kafka.md", b.link("On call/kafka.md"))
	assert.Equal(t, "docs/On call/kafka.md", b.repoPath("On call/kafka.md"))
}
