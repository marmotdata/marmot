package dropbox

import (
	"context"
	"fmt"
	"path"
	"strings"
)

// limits tells the tools and the trigger which files and folders discovery leaves out.
type limits struct {
	d *discovery
	// named holds the lower-case paths the settings name, which may be read though fewer people see them.
	named []string
	// folders remembers whether a folder, by its path, is left out.
	folders map[string]bool
}

// newLimits reads the shared folders. The folders named are those of the tools or the trigger; the pipeline's own count too.
func newLimits(ctx context.Context, config *Config, c *client, folders []string) (*limits, error) {
	l := &limits{d: newDiscovery(config, c), folders: map[string]bool{}}
	for _, list := range [][]string{folders, config.Folders} {
		for _, f := range list {
			l.named = append(l.named, strings.ToLower(normalisePath(f)))
		}
	}
	if _, err := l.d.readShared(ctx, l.named); strings.HasPrefix(summaryOf(err), "missing_scope") {
		return nil, fmt.Errorf("reading which folders are shared: %w; the Dropbox app needs sharing.read, and signing in again once it has it", err)
	} else if err != nil {
		return nil, err
	}
	return l, nil
}

func within(p, folder string) bool {
	return folder == "" || p == folder || strings.HasPrefix(p, folder+"/")
}

// nearest returns the deepest named folder that a path is or lies in.
func (l *limits) nearest(p string) string {
	out := ""
	for _, n := range l.named {
		if within(p, n) && len(n) > len(out) {
			out = n
		}
	}
	return out
}

// known reports whether a path is or lies in a shared folder known to be left out, which costs no request.
func (l *limits) known(p string) bool {
	named := l.nearest(p)
	for _, r := range l.d.restricted {
		if r != "" && within(p, r) && !within(named, r) {
			return true
		}
	}
	return false
}

// leavesOut reports whether a file or folder is one that discovery leaves out or lies in one. It reads the folders above it only when a shared folder may lie between it and the folder the settings name.
func (l *limits) leavesOut(ctx context.Context, e *entry) (bool, error) {
	named := l.nearest(e.PathLower)
	if e.PathLower == named {
		return false, nil
	}
	if l.known(e.PathLower) || e.Tag == "folder" && l.d.leavesOut(e) {
		return true, nil
	}
	if e.Tag != "deleted" {
		if e.SharingInfo == nil || e.SharingInfo.ParentSharedFolderID == "" {
			return false, nil
		}
		if s := l.d.shared[e.SharingInfo.ParentSharedFolderID]; s != nil && s.PathLower != "" && within(named, s.PathLower) {
			return false, nil
		}
	}
	return l.above(ctx, path.Dir(e.PathLower), named)
}

// above reports whether a folder below the named one, or any between them, is left out. One that is no longer there counts as left out, since nothing is known of it.
func (l *limits) above(ctx context.Context, p, named string) (bool, error) {
	for ; p != "/" && p != "." && p != named; p = path.Dir(p) {
		out, ok := l.folders[p]
		if !ok {
			f, err := getMetadata(ctx, l.d.client, p)
			if err != nil && !notThere(err) {
				return false, fmt.Errorf("reading who may see a Dropbox folder: %w", err)
			}
			out = err != nil || f.Tag != "folder" || l.d.leavesOut(f)
			l.folders[p] = out
		}
		if out {
			return true, nil
		}
	}
	return false, nil
}
