package pluginserve

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeAudit writes one file of a chain with n entries after its first line, and returns what the database would know of it.
func writeAudit(t *testing.T, dir, name string, after *AuditFile, n int) AuditFile {
	t.Helper()
	known := AuditFile{File: name, Replica: "host"}
	if after != nil {
		known.PrevFile, known.PrevHead = after.File, after.Head
	}
	l, err := OpenAuditLog(filepath.Join(dir, name))
	require.NoError(t, err)
	l.OnAppend(func(head string) { known.Head, known.Lines = head, known.Lines+1 })
	require.NoError(t, l.Append(AuditEntry{Event: AuditChainStart, PrevFile: known.PrevFile, PrevHead: known.PrevHead}))
	for range n {
		require.NoError(t, l.Append(AuditEntry{Event: AuditToolIntent, Tool: "scale"}))
	}
	require.NoError(t, l.Close())
	return known
}

func TestVerifyAuditChain(t *testing.T) {
	const a, b, c = "local-runner-x-1.jsonl", "local-runner-y-2.jsonl", "local-runner-x-3.jsonl"
	lines := func(path string) [][]byte {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		return bytes.SplitAfter(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
	}
	for name, tc := range map[string]struct {
		harm func(t *testing.T, dir string)
		// want is what a problem says with the database's list, and alone what one says without it, empty when files alone cannot show it.
		want, alone string
	}{
		"untouched":      {harm: func(*testing.T, string) {}},
		"first missing":  {harm: func(t *testing.T, dir string) { require.NoError(t, os.Remove(filepath.Join(dir, a))) }, want: a, alone: a},
		"middle missing": {harm: func(t *testing.T, dir string) { require.NoError(t, os.Remove(filepath.Join(dir, b))) }, want: b, alone: b},
		"last missing":   {harm: func(t *testing.T, dir string) { require.NoError(t, os.Remove(filepath.Join(dir, c))) }, want: c},
		"line changed": {harm: func(t *testing.T, dir string) {
			data, err := os.ReadFile(filepath.Join(dir, b))
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(dir, b), bytes.Replace(data, []byte("scale"), []byte("drain"), 1), 0o600)) //nolint:gosec // G703: the test's own temporary directory
		}, want: b, alone: b},
		"middle cut short": {harm: func(t *testing.T, dir string) {
			l := lines(filepath.Join(dir, b))
			require.NoError(t, os.WriteFile(filepath.Join(dir, b), bytes.Join(l[:len(l)-1], nil), 0o600))
		}, want: b + ": it was cut short: it has 3 lines, and the database recorded 4", alone: b},
		"last cut short": {harm: func(t *testing.T, dir string) {
			l := lines(filepath.Join(dir, c))
			require.NoError(t, os.WriteFile(filepath.Join(dir, c), bytes.Join(l[:len(l)-2], nil), 0o600))
		}, want: c + ": it was cut short"},
		"last line of the last file changed": {harm: func(t *testing.T, dir string) {
			l := lines(filepath.Join(dir, c))
			l[len(l)-1] = bytes.Replace(l[len(l)-1], []byte("scale"), []byte("drain"), 1)
			require.NoError(t, os.WriteFile(filepath.Join(dir, c), bytes.Join(l, nil), 0o600))
		}, want: c},
		"a file emptied": {harm: func(t *testing.T, dir string) {
			require.NoError(t, os.WriteFile(filepath.Join(dir, b), nil, 0o600))
		}, want: b, alone: b},
		"a file rewritten whole": {harm: func(t *testing.T, dir string) {
			require.NoError(t, os.Remove(filepath.Join(dir, b)))
			writeAudit(t, dir, b, &AuditFile{File: a, Head: "0000"}, 3)
		}, want: b, alone: b},
		"a file added": {harm: func(t *testing.T, dir string) { writeAudit(t, dir, "local-runner-z-9.jsonl", nil, 1) }, want: "the database does not list it"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			first := writeAudit(t, dir, a, nil, 3)
			second := writeAudit(t, dir, b, &first, 3)
			third := writeAudit(t, dir, c, &second, 3)
			tc.harm(t, dir)

			chain, err := VerifyAuditChain(dir, []AuditFile{first, second, third})
			require.NoError(t, err)
			if tc.want == "" {
				assert.Empty(t, chain.Problems)
				assert.Equal(t, 12, chain.Lines)
			} else {
				require.NotEmpty(t, chain.Problems)
				assert.Contains(t, chain.Problems[0], tc.want)
				blamed, _, _ := strings.Cut(chain.Problems[0], ":")
				for _, p := range chain.Problems {
					assert.True(t, strings.HasPrefix(p, blamed+":"), "nothing but %s is blamed: %s", blamed, p)
				}
			}
			chain, err = VerifyAuditChain(dir, nil)
			require.NoError(t, err)
			if tc.alone == "" {
				assert.Empty(t, chain.Problems)
			} else {
				require.NotEmpty(t, chain.Problems)
				assert.Contains(t, chain.Problems[0], tc.alone)
			}
		})
	}

	_, err := VerifyAuditChain(t.TempDir(), nil)
	require.Error(t, err, "an empty directory is not a chain that holds")
}

func TestLinesAfterTheStoredHeadAreNotAProblem(t *testing.T) {
	dir := t.TempDir()
	known := writeAudit(t, dir, "local-runner-x-1.jsonl", nil, 3)
	l, err := OpenAuditLog(filepath.Join(dir, known.File))
	require.NoError(t, err)
	require.NoError(t, l.Append(AuditEntry{Event: AuditToolExecute}))
	require.NoError(t, l.Close())
	chain, err := VerifyAuditChain(dir, []AuditFile{known, {File: "local-runner-x-2.jsonl"}})
	require.NoError(t, err)
	assert.Empty(t, chain.Problems, "nor is a file whose runner never wrote to it")
}

// An approval stays spent when a runner starts a new audit file, as long as the earlier one is read back.
func TestApprovalsSpentInAnEarlierFileStaySpent(t *testing.T) {
	dir := t.TempDir()
	expires := time.Now().Add(10 * time.Minute)
	earlier, err := OpenAuditLog(filepath.Join(dir, "local-runner-x-1.jsonl"))
	require.NoError(t, err)
	require.NoError(t, earlier.Append(AuditEntry{Time: time.Now(), Event: AuditToolIntent, ApprovalDigest: "aa", ApprovalExpiresAt: &expires}))
	require.NoError(t, earlier.Close())
	current, err := OpenAuditLog(filepath.Join(dir, "local-runner-x-2.jsonl"))
	require.NoError(t, err)
	defer func() { _ = current.Close() }()

	policy, err := NewPolicy("p", Policy{})
	require.NoError(t, err)
	state, err := startProcess(context.Background(), ServeOptions{AllowTools: true, AuditLog: current, Policy: policy, PluginTools: stubTools{}, SpentIn: []string{filepath.Join(dir, "local-runner-x-1.jsonl")}})
	require.NoError(t, err)
	assert.False(t, state.spent.claim([]byte{0xaa}, expires, time.Now()))
	assert.True(t, state.spent.claim([]byte{0xbb}, expires, time.Now()))
}

type stubTools struct{ PluginTools }

func TestCheckAuditFile(t *testing.T) {
	dir := t.TempDir()
	known := writeAudit(t, dir, "local-runner-a.jsonl", nil, 5)
	path := filepath.Join(dir, known.File)
	whole, err := os.ReadFile(path) //nolint:gosec // G304: the test's own directory
	require.NoError(t, err)
	lines, head, err := CheckAuditFile(path, known)
	require.NoError(t, err)
	assert.Equal(t, known.Head, head)
	assert.Equal(t, known.Lines, lines)

	// A record from before the last lines is no fault: the runner ended before they were reported.
	early := known
	var hashes []string
	_, err = walkAuditLog(path, func(_ int, _ AuditEntry, hash string) { hashes = append(hashes, hash) })
	require.NoError(t, err)
	early.Lines, early.Head = 3, hashes[2]
	lines, head, err = CheckAuditFile(path, early)
	require.NoError(t, err)
	assert.Equal(t, known.Lines, lines)
	assert.Equal(t, known.Head, head)

	// Another file as long, whose own chain holds.
	other := writeAudit(t, t.TempDir(), "local-runner-b.jsonl", nil, 9)
	other.File = known.File
	_, _, err = CheckAuditFile(path, other)
	require.ErrorContains(t, err, "cut short")
	other.Lines = 4
	_, _, err = CheckAuditFile(path, other)
	require.ErrorContains(t, err, "was changed")

	require.NoError(t, os.WriteFile(path, append(whole, "{"...), 0o600)) //nolint:gosec // G703: the test's own directory
	_, _, err = CheckAuditFile(path, known)
	require.Error(t, err)
	require.NoError(t, os.Remove(path))
	_, _, err = CheckAuditFile(path, known)
	require.ErrorIs(t, err, fs.ErrNotExist)
}
