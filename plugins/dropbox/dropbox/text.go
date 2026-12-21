package dropbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// canReadText reports whether the plugin can read a file's text: Markdown and plain text it downloads, and Paper documents it exports as Markdown.
func canReadText(e *entry) bool {
	ext := e.extension()
	if !slices.Contains(textExtensions, ext) {
		return false
	}
	if e.downloadable() {
		return ext != "paper"
	}
	return e.exportFormat() != ""
}

// readText returns up to limit bytes of a file's text and whether there was more. A file that can be downloaded is downloaded, with a range so no more than the cap is sent; a Paper document is exported as Markdown. It returns "" for content that is not text.
func readText(ctx context.Context, c *client, e *entry, limit int) (string, bool, error) {
	var raw []byte
	var more bool
	var err error
	// A few bytes over the limit let a cut character be told from the end of the text.
	read := int64(limit) + 4
	if e.downloadable() {
		raw, more, err = c.content(ctx, "files/download", map[string]any{"path": e.ID}, read, map[string]string{"Range": fmt.Sprintf("bytes=0-%d", read-1)})
		if err != nil {
			return "", false, fmt.Errorf("downloading the text of file %s: %w", e.ID, err)
		}
		// A range answer stops at the range, so a full one means there may be more.
		if int64(len(raw)) >= read || e.Size > int64(len(raw)) {
			more = true
		}
	} else {
		format := e.exportFormat()
		if format == "" {
			return "", false, nil
		}
		raw, more, err = c.content(ctx, "files/export", map[string]any{"path": e.ID, "export_format": format}, read, nil)
		if err != nil {
			return "", false, fmt.Errorf("exporting the text of file %s: %w", e.ID, err)
		}
	}
	if bytes.IndexByte(raw, 0) >= 0 {
		return "", false, nil
	}
	text := cleanText(string(raw))
	more = more || len(text) > limit
	return capText(text, limit), more, nil
}

// cleanText keeps text as it was written, Markdown indentation included, with line endings made \n, control characters but tabs dropped and invalid UTF-8 removed.
func cleanText(s string) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\r\n", "\n")
	s = strings.TrimPrefix(s, "\ufeff")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

// oneLine keeps a name on one line, without control characters.
func oneLine(s string) string {
	return strings.Join(strings.Fields(cleanText(s)), " ")
}

// capText cuts s to at most n bytes on a character boundary.
func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// mustJSON encodes v without escaping <, > and &, which keeps text from Dropbox at its own length.
func mustJSON(v any) json.RawMessage {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimRight(buf.Bytes(), "\n")
}

// putIf writes a metadata key only when the value carries information.
func putIf(metadata map[string]any, key string, value any) {
	switch v := value.(type) {
	case string:
		if v == "" {
			return
		}
	case bool:
		if !v {
			return
		}
	case []string:
		if len(v) == 0 {
			return
		}
	case nil:
		return
	}
	metadata[key] = value
}
