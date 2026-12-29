package dropbox

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"
)

// folderReaders is how many folders are looked up at once.
const folderReaders = 4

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
	if out, told := l.told(e, named); told {
		return out, nil
	}
	return l.above(ctx, path.Dir(e.PathLower), named)
}

// told reports whether a file or folder is left out, and whether that can be told without reading the folders above it.
func (l *limits) told(e *entry, named string) (out, told bool) {
	if e.PathLower == named {
		return false, true
	}
	if l.known(e.PathLower) || e.Tag == "folder" && l.d.leavesOut(e) {
		return true, true
	}
	if e.Tag == "deleted" {
		return false, false
	}
	if e.SharingInfo == nil || e.SharingInfo.ParentSharedFolderID == "" {
		return false, true
	}
	s := l.d.shared[e.SharingInfo.ParentSharedFolderID]
	return false, s != nil && s.PathLower != "" && within(named, s.PathLower)
}

// readAbove reads the folders leavesOut needs to know of for entries, a level at a time and a few at once, so that it finds them remembered.
func (l *limits) readAbove(ctx context.Context, entries []*entry) error {
	type climb struct{ at, named string }
	var climbs []climb
	for _, e := range entries {
		named := l.nearest(e.PathLower)
		if _, told := l.told(e, named); !told {
			climbs = append(climbs, climb{path.Dir(e.PathLower), named})
		}
	}
	for {
		var wanted []string
		for i := range climbs {
			c := &climbs[i]
			for beyond(c.at, c.named) {
				out, ok := l.folders[c.at]
				if !ok {
					if !slices.Contains(wanted, c.at) {
						wanted = append(wanted, c.at)
					}
					break
				}
				if out {
					c.at = c.named
					break
				}
				c.at = path.Dir(c.at)
			}
		}
		if len(wanted) == 0 {
			return nil
		}
		left, errs := make([]bool, len(wanted)), make([]error, len(wanted))
		var wg sync.WaitGroup
		slots := make(chan struct{}, folderReaders)
		for i, p := range wanted {
			wg.Add(1)
			slots <- struct{}{}
			go func() {
				defer wg.Done()
				defer func() { <-slots }()
				left[i], errs[i] = l.read(ctx, p)
			}()
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			return err
		}
		for i, p := range wanted {
			l.folders[p] = left[i]
		}
	}
}

// beyond reports whether a folder is still below the named one.
func beyond(p, named string) bool { return p != "/" && p != "." && p != named }

// read asks Dropbox for a folder and reports whether it is left out. One that is no longer there counts as left out, since nothing is known of it.
func (l *limits) read(ctx context.Context, p string) (bool, error) {
	f, err := getMetadata(ctx, l.d.client, p)
	if err != nil && !notThere(err) {
		return false, fmt.Errorf("reading who may see a Dropbox folder: %w", err)
	}
	return err != nil || f.Tag != "folder" || l.d.leavesOut(f), nil
}

// above reports whether a folder below the named one, or any between them, is left out.
func (l *limits) above(ctx context.Context, p, named string) (bool, error) {
	for ; beyond(p, named); p = path.Dir(p) {
		out, ok := l.folders[p]
		if !ok {
			var err error
			if out, err = l.read(ctx, p); err != nil {
				return false, err
			}
			l.folders[p] = out
		}
		if out {
			return true, nil
		}
	}
	return false, nil
}
