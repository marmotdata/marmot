package plugin

import (
	"fmt"
	"path/filepath"
	"strings"
)

// CheckOwnership fails when someone other than this process's user or root owns path or could write to it, by the rule plugin binaries are held to. On Windows it checks nothing.
func CheckOwnership(path string) error { return checkOwnership(path) }

// checkBinaryTrust refuses a plugin binary that another user could have written or swapped. It applies the rule OpenSSH uses for authorized_keys under StrictModes: the file and each directory above it, up to and including the plugin directory it was found in, must be owned by root or by this process's user and must not be writable by anyone else. What is above the plugin directory may be, as the root of a Kubernetes emptyDir is: someone who can write there can put another directory in its place, but not one that this user or root owns. Symlinks are resolved first, so the rule holds for wherever the binary really lives.
func checkBinaryTrust(path string) error {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("resolving plugin binary: %w", err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return fmt.Errorf("resolving plugin binary: %w", err)
	}

	stop := trustRoot(resolved)
	for current := resolved; ; current = filepath.Dir(current) {
		if err := checkOwnership(current); err != nil {
			return fmt.Errorf("refusing plugin %s: %w; fix with chmod go-w and make sure it is owned by this user or root, or, when it is the root of a volume, set %s to a directory inside the volume and let Marmot create it", path, err, PluginsDirEnvVar)
		}
		if current == stop || current == filepath.Dir(current) {
			return nil
		}
	}
}

// trustRoot returns the plugin directory containing path, where the ownership walk stops, or the filesystem root when path sits outside every plugin directory
func trustRoot(path string) string {
	for _, dir := range []string{CacheDir(), PluginsDir()} {
		root, err := filepath.EvalSymlinks(dir)
		if err != nil {
			continue
		}
		if root, err = filepath.Abs(root); err == nil && strings.HasPrefix(path, root+string(filepath.Separator)) {
			return root
		}
	}
	return filepath.VolumeName(path) + string(filepath.Separator)
}
