package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// ApprovalError is returned when a pipeline's settings name a local path or endpoint its owner has not confirmed. Approve is the allowance that would let it through.
type ApprovalError struct {
	Approve string
	message string
}

func (e *ApprovalError) Error() string { return e.message }

// readOnlyFilesystem is onReadOnlyFilesystem; tests replace it, since mounting a read-only filesystem needs privileges they do not have.
var readOnlyFilesystem = onReadOnlyFilesystem

// alwaysProtected are never granted to a plugin, whoever confirms them: the places a machine keeps the credentials of its own workloads, and the kernel's views of the machine.
var alwaysProtected = []string{"/proc", "/sys", "/dev", "/run/secrets", "/var/run/secrets"}

// protectedBy returns the protected directory a resolved path is in, equal to or the parent of, or "". A path above a protected directory is refused too, since granting it would grant the directory.
func protectedBy(resolved string, protected []string) string {
	for _, dir := range append(append([]string{}, alwaysProtected...), protected...) {
		if dir == "" {
			continue
		}
		dir = filepath.Clean(dir)
		candidates := []string{dir}
		if real, err := filepath.EvalSymlinks(dir); err == nil && real != dir {
			candidates = append(candidates, real)
		}
		for _, candidate := range candidates {
			if resolved == candidate || within(resolved, candidate) || within(candidate, resolved) {
				return dir
			}
		}
	}
	return ""
}

// within reports whether path is strictly inside dir.
func within(path, dir string) bool {
	if dir == string(filepath.Separator) {
		return path != dir
	}
	return strings.HasPrefix(path, dir+string(filepath.Separator))
}

// ResolveFiles turns the plugin's file rules into the paths one run may open. Each rule names a config setting; the path that setting holds must be absolute, is followed through every link to where it really is, must be one the pipeline's owner confirmed and can never be, hold or sit inside one of the protected directories. protected lists Marmot's own config, data and plugin directories.
func ResolveFiles(permissions pluginsdk.Permissions, config pluginsdk.RawConfig, run *Run, protected []string) ([]FileGrant, error) {
	if run == nil {
		run = NewRun("")
	}
	var grants []FileGrant
	for _, rule := range permissions.Files {
		for _, value := range settingPaths(pluginsdk.SettingAt(config, rule.FromConfig)) {
			grant, err := resolveFile(rule, value, run, protected)
			if err != nil {
				return nil, err
			}
			if grant != nil {
				grants = append(grants, *grant)
			}
		}
	}
	return grants, nil
}

// settingPaths reads the local paths a setting holds: one, or a list of them. Values that name something remote, such as an s3:// or https:// address, are not local paths and are left to the network rules.
func settingPaths(value any) []string {
	var raw []string
	switch typed := value.(type) {
	case string:
		raw = []string{typed}
	case []string:
		raw = typed
	case []any:
		for _, item := range typed {
			if text, ok := item.(string); ok {
				raw = append(raw, text)
			}
		}
	}
	var out []string
	for _, text := range raw {
		text = strings.TrimSpace(text)
		text = strings.TrimPrefix(text, "file://")
		if text == "" || strings.Contains(text, "://") {
			continue
		}
		out = append(out, text)
	}
	return out
}

func resolveFile(rule pluginsdk.FileRule, value string, run *Run, protected []string) (*FileGrant, error) {
	verb := "read"
	if rule.Writable() {
		verb = "change"
	}
	if strings.ContainsRune(value, 0) {
		return nil, fmt.Errorf("the %s setting holds a path with a zero byte in it", rule.FromConfig)
	}
	if !filepath.IsAbs(value) {
		absolute, _ := filepath.Abs(value)
		return nil, fmt.Errorf("the %s setting holds the relative path %q; a plugin that runs sandboxed needs the full path, such as %s", rule.FromConfig, value, absolute)
	}
	cleaned := filepath.Clean(value)
	resolved, err := filepath.EvalSymlinks(cleaned)
	created := false
	if err != nil && rule.Writable() && errors.Is(err, os.ErrNotExist) {
		// A file the plugin is about to create has no real place yet; its directory does.
		parent, parentErr := filepath.EvalSymlinks(filepath.Dir(cleaned))
		if parentErr != nil {
			return nil, fmt.Errorf("the %s setting names %s, and the directory it is in does not exist", rule.FromConfig, cleaned)
		}
		resolved, created, err = filepath.Join(parent, filepath.Base(cleaned)), true, nil
	}
	if err != nil {
		return nil, fmt.Errorf("the %s setting names %s, which does not exist or cannot be read by Marmot", rule.FromConfig, cleaned)
	}
	if dir := protectedBy(resolved, protected); dir != "" {
		return nil, fmt.Errorf("the %s setting names %s, which is, holds or is inside %s. That directory belongs to Marmot or to this machine and is never open to a plugin; point the setting at the data itself", rule.FromConfig, cleaned, dir)
	}
	if resolved == string(filepath.Separator) {
		return nil, fmt.Errorf("the %s setting names the whole filesystem; point it at the file or directory the plugin reads", rule.FromConfig)
	}
	if !pathConfirmed(run.AllowedPaths, cleaned, resolved) {
		return nil, &ApprovalError{Approve: cleaned, message: fmt.Sprintf(`%s needs approval to %s %s: allow it when saving the pipeline, with "--allow-path %s" on marmot ingest, or with "allow: {paths: [%q]}" in the pipeline file`, upperFirst(run.pipelineLabel()), verb, cleaned, cleaned, cleaned)}
	}
	if rule.Writable() {
		target := resolved
		if created {
			target = filepath.Dir(resolved)
		}
		if readOnlyFilesystem(target) {
			return nil, fmt.Errorf("the %s setting names %s, which the plugin's permissions let it change, but it is on a read-only filesystem. Mount it read-write, such as with readOnly: false on the persistentVolumeClaim of a Kubernetes Run, or point the setting at a path the plugin can write to", rule.FromConfig, cleaned)
		}
	}
	grant := &FileGrant{Path: resolved, Write: rule.Writable()}
	if created {
		// The file is made empty here so the rule has something to hold on to; the plugin may fill it and nothing beside it.
		f, err := os.OpenFile(resolved, os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // G304: the path was confirmed by the pipeline's owner and checked above
		if err != nil {
			return nil, fmt.Errorf("the %s setting names %s, which does not exist and could not be created", rule.FromConfig, cleaned)
		}
		_ = f.Close()
		return grant, nil
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, fmt.Errorf("the %s setting names %s, which cannot be read by Marmot", rule.FromConfig, cleaned)
	}
	switch {
	case info.IsDir():
		grant.Dir = true
	case !info.Mode().IsRegular():
		return nil, fmt.Errorf("the %s setting names %s, which is neither a file nor a directory", rule.FromConfig, cleaned)
	}
	return grant, nil
}

// pathConfirmed reports whether the owner confirmed this very path: as the config writes it, or the place it leads to. A confirmation of another path that merely holds this one does not count, so changing the setting always asks again.
func pathConfirmed(allowed []string, cleaned, resolved string) bool {
	for _, entry := range allowed {
		entry = strings.TrimSpace(entry)
		if !filepath.IsAbs(entry) {
			continue
		}
		entry = filepath.Clean(entry)
		if entry == cleaned || entry == resolved {
			return true
		}
		if real, err := filepath.EvalSymlinks(entry); err == nil && real == resolved {
			return true
		}
	}
	return false
}
