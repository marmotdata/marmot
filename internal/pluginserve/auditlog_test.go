package pluginserve

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func appendEntries(t *testing.T, path string, queryIDs ...string) {
	t.Helper()
	l, err := OpenAuditLog(path)
	require.NoError(t, err)
	for _, id := range queryIDs {
		require.NoError(t, l.Append(AuditEntry{Event: AuditExecute, QueryID: id, Policy: "none"}))
	}
	require.NoError(t, l.Close())
}

func TestAuditLogChainsAcrossRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	appendEntries(t, path, "q1", "q2")
	appendEntries(t, path, "q3")

	n, err := VerifyAuditLog(path)
	require.NoError(t, err)
	assert.Equal(t, 3, n, "a restarted process continues the chain from the last line")

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestAuditLogTightensAnExistingFilesMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	require.NoError(t, os.WriteFile(path, nil, 0o644)) //nolint:gosec // G306: the test checks the mode is tightened
	appendEntries(t, path, "q1")
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestVerifyAuditLogDetectsTampering(t *testing.T) {
	lines := func(t *testing.T) (string, [][]byte) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "audit.log")
		appendEntries(t, path, "q1", "q2", "q3", "q4")
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		return path, bytes.SplitAfter(data, []byte("\n"))[:4]
	}
	write := func(t *testing.T, path string, ls [][]byte) {
		t.Helper()
		require.NoError(t, os.WriteFile(path, bytes.Join(ls, nil), 0o600))
	}

	t.Run("an edited line", func(t *testing.T) {
		path, ls := lines(t)
		ls[1] = bytes.Replace(ls[1], []byte(`"q2"`), []byte(`"qX"`), 1)
		write(t, path, ls)
		n, err := VerifyAuditLog(path)
		assert.ErrorIs(t, err, ErrAuditChainBroken)
		assert.Contains(t, err.Error(), "line 3")
		assert.Equal(t, 2, n)
	})

	t.Run("a removed line", func(t *testing.T) {
		path, ls := lines(t)
		write(t, path, append(ls[:1:1], ls[2:]...))
		_, err := VerifyAuditLog(path)
		assert.ErrorIs(t, err, ErrAuditChainBroken)
		assert.Contains(t, err.Error(), "line 2")
	})

	t.Run("a removed first line", func(t *testing.T) {
		path, ls := lines(t)
		write(t, path, ls[1:])
		_, err := VerifyAuditLog(path)
		assert.ErrorIs(t, err, ErrAuditChainBroken)
		assert.Contains(t, err.Error(), "line 1")
	})

	t.Run("lines appended by hand", func(t *testing.T) {
		path, ls := lines(t)
		write(t, path, append(ls, []byte(`{"event":"execute","prev":""}`+"\n")))
		_, err := VerifyAuditLog(path)
		assert.ErrorIs(t, err, ErrAuditChainBroken)
	})
}

func TestOpenAuditLogRefusesAPartialLastLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	appendEntries(t, path, "q1")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = f.WriteString(`{"event":"exec`)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	_, err = OpenAuditLog(path)
	assert.ErrorContains(t, err, "partial line")
}

func TestOpenAuditLogReadsALastLineAcrossBlocks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	l, err := OpenAuditLog(path)
	require.NoError(t, err)
	for i := 0; i < 3; i++ {
		// Longer than lastLine's read block, so the last line spans more than one.
		require.NoError(t, l.Append(AuditEntry{Event: AuditExecute, Error: string(bytes.Repeat([]byte("x"), 5000))}))
	}
	require.NoError(t, l.Close())
	appendEntries(t, path, "q4")

	n, err := VerifyAuditLog(path)
	require.NoError(t, err)
	assert.Equal(t, 4, n)
}

// Whatever goes into the log can be read back by everything that reads it, and only free text is lost.
func TestTheAuditLogReadsBackWhateverItWrote(t *testing.T) {
	now := time.Now()
	expires := now.Add(time.Minute)
	for name, text := range map[string]string{
		"plain":            strings.Repeat("x", 200<<10),
		"multi-byte":       strings.Repeat("é世🙂", 20<<10),
		"grows sixfold":    strings.Repeat("<\x01&\u2028", 20<<10),
		"broken UTF-8":     strings.Repeat("\xff\xc3", 40<<10),
		"quotes and lines": strings.Repeat("\"\\\n", 40<<10),
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "audit.log")
			l, err := OpenAuditLog(path)
			require.NoError(t, err)
			whole := AuditEntry{Time: now, Event: AuditToolExecute, Error: text, ApprovalDigest: strings.Repeat("a", 64), ApprovalExpiresAt: &expires}
			require.NoError(t, l.Append(whole))
			// Everything at once, as nothing honest would send.
			huge := AuditEntry{
				Time: now, Event: AuditToolIntent, Operation: text, Policy: text, Reason: text, QueryID: text, Origin: text, Source: text, Actor: text, Nonce: text, Error: text,
				Tool: text, Precondition: text, ManifestDigest: text, Target: text, Summary: text, ApprovalRule: text, Trigger: text, Fingerprint: text,
				ApprovalDigest: strings.Repeat("b", 64), ApprovalExpiresAt: &expires, Approvers: slices.Repeat([]string{text}, 50),
			}
			require.NoError(t, l.Append(huge))
			require.NoError(t, l.Append(AuditEntry{Time: now, Event: AuditToolExecute, Error: "short"}))

			got, err := l.Since(now.Add(-time.Minute))
			require.NoError(t, err)
			require.Len(t, got, 3)
			assert.Equal(t, "short", got[0].Error, "a text that fits is left alone")
			assert.Equal(t, huge.ApprovalDigest, got[1].ApprovalDigest, "a spent approval stays spent")
			assert.Equal(t, "and 42 more", got[1].Approvers[8])
			assert.Contains(t, got[2].Error, fmt.Sprintf(" [cut from %d bytes]", len(text)))
			cut, _, _ := strings.Cut(got[2].Error, " [cut")
			assert.NotEmpty(t, cut)
			assert.True(t, strings.HasPrefix(strings.ToValidUTF8(text, "\ufffd"), strings.TrimRight(cut, "\ufffd")), "it is cut between two characters")
			require.NoError(t, l.Close())

			n, err := VerifyAuditLog(path)
			require.NoError(t, err)
			assert.Equal(t, 3, n)
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			for line := range bytes.SplitSeq(data, []byte("\n")) {
				assert.LessOrEqual(t, len(line), maxAuditWritten)
			}
			l, err = OpenAuditLog(path)
			require.NoError(t, err, "the next start")
			require.NoError(t, l.Close())
		})
	}
}

func TestCutTextCountsWhatJSONWrites(t *testing.T) {
	for _, unit := range []string{"a", "é", "世", "🙂", "<", ">", "&", "\"", "\\", "\n", "\t", "\r", "\x00", "\x1f", "\x7f", "\u2028", "\u2029", "\xff", "\ufffd"} {
		for n := range 40 {
			s := strings.Repeat(unit, n)
			data, err := json.Marshal(s)
			require.NoError(t, err)
			got := cutText(s, 100)
			if unit != "\xff" {
				// Go writes a broken byte in three bytes or six, by version, so the most is counted.
				assert.Equal(t, len(data)-2 <= 100, got == s, "%q %d times", unit, n)
			}
			data, err = json.Marshal(got)
			require.NoError(t, err)
			assert.LessOrEqual(t, len(data)-2, 100, "%q %d times", unit, n)
		}
	}
}
