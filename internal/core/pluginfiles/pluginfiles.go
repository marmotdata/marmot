// Package pluginfiles decides which local files a plugin run by the Marmot
// server may be pointed at. A source's settings come from anyone who can
// manage ingestion, and a plugin reads a file setting as the server process,
// so without this check a token file setting naming the server's own service
// account token, with the host set to the caller's server, would send that
// token to them. Only paths an admin allowed pass; runners are not checked, since their files are their
// operator's business.
package pluginfiles

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/plugin"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// deniedDirs hold the process's own credentials and system state. A path in
// one is refused even under a broader allowed path, unless the allowed path
// itself lies inside it, so allowing / never hands out a mounted token.
var deniedDirs = []string{"/var/run/secrets", "/run/secrets", "/proc", "/etc"}

// schemeRE matches a URL such as s3://bucket/key, which names no local file.
var schemeRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)

// ErrNotAllowed is wrapped by every refusal.
var ErrNotAllowed = errors.New("path is not allowed on the Marmot server")

// Policy is the set of files plugins run by the server may read.
type Policy struct {
	// Allowed are files or directories an admin mounted for plugins
	// (plugins.allowed_file_paths). Any file setting may name them.
	Allowed []string
	// Denied are files no setting may name, nor a directory one is in, even under a broader allowed path: the files holding the server's own secrets.
	Denied []string
}

// CheckConfig checks every file setting in config against the policy,
// returning pluginsdk.ValidationErrors naming each refused setting.
func (p Policy) CheckConfig(meta pluginsdk.Meta, config map[string]any) error {
	var errs []pluginsdk.ValidationError
	p.checkLevel(meta.ConfigSpec, config, "", &errs)
	if len(errs) > 0 {
		return pluginsdk.ValidationErrors{Errors: errs}
	}
	return nil
}

func (p Policy) checkLevel(spec []pluginsdk.ConfigField, config map[string]any, prefix string, errs *[]pluginsdk.ValidationError) {
	known := make(map[string]bool, len(config))
	for _, f := range spec {
		for _, key := range plugin.SettingKeys(config, f.Name) {
			value := config[key]
			known[key] = true
			if value == nil {
				continue
			}
			name := prefix + f.Name
			switch {
			case f.Type == pluginsdk.FieldTypeObject:
				for _, child := range objects(value) {
					p.checkLevel(f.Fields, child, name+".", errs)
				}
			case strings.HasSuffix(name, "git_source.path"):
				if path, _ := value.(string); climbs(path) {
					*errs = append(*errs, pluginsdk.ValidationError{Field: name, Message: fmt.Sprintf("%s %v: it cannot contain ..", labelOf(f), ErrNotAllowed)})
				}
			case IsFileField(f):
				p.checkValue(name, labelOf(f), value, errs)
			}
		}
	}
	// A key the spec does not describe still reaches the plugin, which may
	// read it into a field the spec left out.
	for key, value := range config {
		if !known[key] && fileName(key) {
			p.checkValue(prefix+key, key, value, errs)
		}
	}
}

func (p Policy) checkValue(name, label string, value any, errs *[]pluginsdk.ValidationError) {
	for _, v := range stringsOf(value) {
		if err := p.CheckPath(v); err != nil {
			*errs = append(*errs, pluginsdk.ValidationError{
				Field:   name,
				Message: fmt.Sprintf("%s %v", label, err),
			})
			return
		}
	}
}

// CheckPath reports whether a plugin may read value, a file setting's
// value. Values that name no local file, such as an empty string or an
// s3:// URL, pass.
func (p Policy) CheckPath(value string) error {
	path, local := localPath(value)
	if !local {
		// Marmot puts a bucket or repository in a temporary folder, which a path within it must not lead out of.
		if climbs(value) {
			return fmt.Errorf("%w: a path in a bucket or repository cannot contain ..", ErrNotAllowed)
		}
		return nil
	}
	cleaned, resolved, err := resolve(path)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotAllowed, err)
	}
	if climbs(path) && !sameWithoutCleaning(path, resolved) {
		return fmt.Errorf("%w: write the path without ..", ErrNotAllowed)
	}
	match := ""
	for _, allowed := range p.Allowed {
		if strings.TrimSpace(allowed) == "" {
			continue
		}
		_, ra, err := resolve(allowed)
		if err != nil {
			continue
		}
		if within(resolved, ra) && len(ra) > len(match) {
			match = ra
		}
	}
	if match == "" {
		return fmt.Errorf("%w: ask an admin to add it to plugins.allowed_file_paths", ErrNotAllowed)
	}
	for _, file := range p.Denied {
		_, denied, err := resolve(file)
		if err != nil || within(denied, resolved) {
			return fmt.Errorf("%w: it is or holds a file with one of the server's own secrets", ErrNotAllowed)
		}
	}
	// A denied directory counts as written and resolved, and the allowed path
	// lies inside it if it lies inside either: on Alpine /var/run is a
	// symlink to /run, so a file under /var/run/secrets resolves into
	// /run/secrets and is never within /var/run/secrets as written.
	for _, dir := range deniedDirs {
		dirs := []string{dir}
		if _, rd, err := resolve(dir); err == nil && rd != dir {
			dirs = append(dirs, rd)
		}
		inDir, matchInDir := false, false
		for _, d := range dirs {
			inDir = inDir || within(cleaned, d) || within(resolved, d)
			matchInDir = matchInDir || within(match, d)
		}
		if inDir && !matchInDir {
			return fmt.Errorf("%w: %s holds the server's own credentials", ErrNotAllowed, dir)
		}
	}
	return nil
}

// climbs reports whether a path has a .. segment.
func climbs(path string) bool {
	return slices.Contains(strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' || r == '?' }), "..")
}

// IsFileField reports whether a setting holds a local file path. Plugins
// built against an SDK with the file tag say so; older ones, such as the
// core plugins compiled in, are recognised by the name and description
// conventions they follow ("Path to ...", "_file").
func IsFileField(f pluginsdk.ConfigField) bool {
	if f.File {
		return true
	}
	if f.Sensitive {
		return false
	}
	switch f.Type {
	case pluginsdk.FieldTypeString, pluginsdk.FieldTypeMultiselect, "":
	default:
		return false
	}
	if fileName(f.Name) {
		return true
	}
	desc := strings.ToLower(strings.TrimSpace(f.Description))
	return strings.HasPrefix(desc, "path to ") || strings.HasPrefix(desc, "paths to ") || strings.Contains(desc, "local path")
}

func fileName(name string) bool {
	n := strings.ToLower(name)
	return strings.HasSuffix(n, "_file") || strings.HasSuffix(n, "_files") || strings.HasSuffix(n, "_file_path") || strings.Contains(n, "kubeconfig")
}

func labelOf(f pluginsdk.ConfigField) string {
	if f.Label != "" {
		return f.Label
	}
	return f.Name
}

// localPath returns the file a value names, and false for a value that
// names none: empty, or a URL with a scheme other than file. A go-getter
// style git:: prefix is looked through, so git::/etc is still a path.
func localPath(value string) (string, bool) {
	v := strings.TrimSpace(value)
	v = strings.TrimPrefix(v, "git::")
	if v == "" {
		return "", false
	}
	if strings.HasPrefix(strings.ToLower(v), "file://") {
		u, err := url.Parse(v)
		if err != nil || u.Path == "" {
			return v, true
		}
		return u.Path, true
	}
	if schemeRE.MatchString(v) {
		return "", false
	}
	if v == "~" || strings.HasPrefix(v, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return v, true
		}
		// Not joined with filepath.Join, which would strike out a .. that CheckPath must see.
		v = home + strings.TrimPrefix(v, "~")
	}
	return v, true
}

// resolve returns the absolute, cleaned path and the same with every
// symlink resolved. A path that does not exist yet resolves through its
// nearest existing parent, so a symlinked directory above it still counts.
func resolve(path string) (cleaned, resolved string, err error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", "", fmt.Errorf("resolving the path: %w", err)
	}
	cleaned = filepath.Clean(abs)
	dir, rest := cleaned, ""
	for {
		r, err := filepath.EvalSymlinks(dir)
		if err == nil {
			return cleaned, filepath.Join(r, rest), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", "", fmt.Errorf("resolving the path: %w", err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return cleaned, cleaned, nil
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
	}
}

// sameWithoutCleaning reports whether the system, which follows a link before the .. after it, opens the same file as the cleaned path that is checked. A plugin is given the path as written.
func sameWithoutCleaning(path, resolved string) bool {
	if !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return false
		}
		path = wd + string(filepath.Separator) + path
	}
	opened, err := filepath.EvalSymlinks(path)
	return err == nil && opened == resolved
}

// within reports whether path is dir or inside it.
func within(path, dir string) bool {
	if path == dir {
		return true
	}
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func stringsOf(value any) []string {
	switch v := value.(type) {
	case string:
		return []string{v}
	case []string:
		return v
	case []any:
		var out []string
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func objects(value any) []map[string]any {
	switch v := value.(type) {
	case map[string]any:
		return []map[string]any{v}
	case []any:
		var out []map[string]any
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}
