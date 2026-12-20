package box

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"
)

// representation is one of the forms Box renders a file into. The plugin asks only for extracted_text, the text Box pulls out of a document for search and previews.
type representation struct {
	Representation string `json:"representation"`
	Status         struct {
		State string `json:"state"`
	} `json:"status"`
	Content struct {
		URLTemplate string `json:"url_template"`
	} `json:"content"`
}

// extractedText returns up to limit bytes of the text Box extracted from a file, and whether there was more. It returns "" when Box has no text for the file, or has not made it yet: a later run picks it up.
func extractedText(ctx context.Context, c *client, fileID string, limit int) (string, bool, error) {
	var out struct {
		Representations struct {
			Entries []representation `json:"entries"`
		} `json:"representations"`
	}
	raw, err := c.send(ctx, request{method: http.MethodGet, path: "/2.0/files/" + fileID + "?fields=representations", headers: map[string]string{"X-Rep-Hints": "[extracted_text]"}})
	if err != nil {
		return "", false, fmt.Errorf("reading the text representation of file %s: %w", fileID, err)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", false, fmt.Errorf("reading the text representation of file %s: %w", fileID, err)
	}
	for _, r := range out.Representations.Entries {
		if r.Representation != "extracted_text" {
			continue
		}
		if r.Status.State != "success" && r.Status.State != "viewable" {
			return "", false, nil
		}
		link := strings.Replace(r.Content.URLTemplate, "{+asset_path}", "", 1)
		if link == "" {
			return "", false, nil
		}
		body, err := c.send(ctx, request{method: http.MethodGet, path: link, limit: int64(limit) + 4})
		if err != nil {
			return "", false, fmt.Errorf("downloading the text of file %s: %w", fileID, err)
		}
		text := tidy(string(body))
		return capText(text, limit), len(body) > limit, nil
	}
	return "", false, nil
}

// tidy trims each line, drops control characters and keeps at most one blank line in a row.
func tidy(s string) string {
	s = stripControl(s)
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	blank := false
	for _, l := range lines {
		l = strings.Join(strings.Fields(l), " ")
		if l == "" {
			if !blank && len(out) > 0 {
				out = append(out, "")
			}
			blank = true
			continue
		}
		blank = false
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// stripControl drops control characters but line breaks and tabs.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
}

// oneLine keeps a name on one line, without control characters.
func oneLine(s string) string {
	return strings.Join(strings.Fields(stripControl(s)), " ")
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

// mustJSON encodes v without escaping <, > and &, which keeps text from Box at its own length.
func mustJSON(v any) json.RawMessage {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimRight(buf.Bytes(), "\n")
}

func mustString(v any) string { return string(mustJSON(v)) }

// putIf writes a metadata key only when the value carries information.
func putIf(metadata map[string]any, key string, value any) {
	switch v := value.(type) {
	case string:
		if v == "" {
			return
		}
	case int:
		if v == 0 {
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
	case map[string]map[string]any:
		if len(v) == 0 {
			return
		}
	case nil:
		return
	}
	metadata[key] = value
}
