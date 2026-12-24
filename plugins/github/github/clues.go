package github

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

const (
	// cluesKey is the metadata a repository's clues are in: a list of kind, value, seen_in and, from a Compose file, service. It is absent when there are none.
	cluesKey = "source_clues"
	// cluesUnreadKey is set, to true, when the files could not be read this time and nothing is known of them from an earlier run, so that nobody takes the absence of clues for an answer. A repository that refused has no mark, as that is an answer: what was known of it is gone.
	cluesUnreadKey = "source_clues_unread"
	// maxClues is how many clues of one repository are kept, and maxCluesPerFile how many of one file, so one long file does not crowd out the rest.
	maxClues        = 100
	maxCluesPerFile = 40
	// clueBatch is how many repositories share one query for their files.
	clueBatch   = 10
	clueWorkers = 4
	// maxRefused is how many repositories in a row may refuse their files before the rest wait for the next run: most likely the token has no right to read contents.
	maxRefused = 10
	// maxClueCalls keeps a run well under the 900 requests a minute GitHub allows, whatever else the plugin asks for.
	maxClueCalls = 600
	// clueVersion is raised when the readers change, so that repositories nobody pushed to are read again.
	clueVersion  = 2
	maxClueCache = 32 << 20
	// maxListBytes is the largest list of files read. GitHub cuts its own short at 7 MB.
	maxListBytes    = 8 << 20
	clueCacheMaxAge = 30 * 24 * time.Hour
)

// clueTime bounds what reading files adds to a run. What it leaves for the next run is read then, the most recently pushed first. A variable so tests can make it short.
var clueTime = time.Minute

// clueEntry is what the last run found in a repository, good for as long as nobody pushes to it.
type clueEntry struct {
	// PushedAt is when somebody last pushed, or for a repository that refused, when it was last asked.
	PushedAt time.Time `json:"pushed_at"`
	Branch   string    `json:"branch"`
	Clues    []clue    `json:"clues,omitempty"`
	// Refused says that the token may not read the files, so the repository is asked again after all others.
	Refused bool `json:"refused,omitempty"`
}

type clueCache struct {
	Version int                  `json:"version"`
	Repos   map[string]clueEntry `json:"repos"`
}

// clueRun reads the files of the repositories that need it.
type clueRun struct {
	client *client
	// lists is the client for lists and single files, which takes no answer as large as one with many files.
	lists   *client
	config  *Config
	details map[string]*repoDetails

	mu      sync.Mutex
	fresh   map[string]clueEntry
	refused int
	// denied are the repositories whose files the token may not read, which another run would not change.
	denied map[string]bool
	// failed are those asked in vain for another reason, such as an error of GitHub's.
	failed map[string]bool
	// stopped says why no more is read this run.
	stopped     string
	noGraphQL   bool
	calls, read int
}

// addClues puts on each repository's metadata what its config files say about other sources. It runs last and fails nothing: a repository whose files cannot be read keeps the clues of the run before, unless the token may no longer read them, and everything else about it is already there.
func addClues(ctx context.Context, c *client, config *Config, repos []*repository, details map[string]*repoDetails, metadata map[string]map[string]any) {
	// Nothing but a test of the connection gives a plugin a deadline. Its result is thrown away and its settings may never be saved, so it leaves the file as it is.
	deadline, test := ctx.Deadline()
	if !config.FindSources {
		if !test {
			forgetClues(config)
		}
		return
	}
	started := time.Now()
	// The caller's own deadline ends the whole run, so at most half of what is left goes into this.
	limit := clueTime
	if test {
		limit = min(limit, time.Until(deadline)/2)
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	store := clueStoreFor(config)
	known := store.load()
	lists := *c
	lists.maxResponse = maxListBytes
	run := &clueRun{client: c, lists: &lists, config: config, details: details, fresh: map[string]clueEntry{}, denied: map[string]bool{}, failed: map[string]bool{}}
	var wanted, again, eligible []*repository
	for _, r := range repos {
		// An archived repository is no longer used, and a fork is someone else's. A pipeline from before the setting existed never chose to have its private files read.
		if r.Archived || r.Fork || (!config.findSourcesSet && !r.isPublic()) {
			continue
		}
		eligible = append(eligible, r)
		if e, ok := known[r.Name]; ok && !e.Refused && r.PushedAt != nil && e.PushedAt.Equal(*r.PushedAt) && e.Branch == r.DefaultBranch {
			run.fresh[r.Name] = e
			continue
		}
		if known[r.Name].Refused {
			again = append(again, r)
		} else {
			wanted = append(wanted, r)
		}
	}
	slices.SortStableFunc(wanted, func(a, b *repository) int { return pushed(b).Compare(pushed(a)) })
	slices.SortStableFunc(again, func(a, b *repository) int { return known[a.Name].PushedAt.Compare(known[b.Name].PushedAt) })
	unchanged := len(run.fresh)
	run.readAll(ctx, wanted)
	// Those that refused before are asked after all others, the longest unasked first, so that none of them holds up the rest.
	run.refused = 0
	run.readAll(ctx, again)

	missed, keep := 0, map[string]clueEntry{}
	for _, r := range eligible {
		e, ok := run.fresh[r.Name]
		if !ok {
			missed++
			if run.denied[r.Name] {
				// What the token may not read is not shown either.
				keep[r.Name] = clueEntry{Refused: true, PushedAt: started}
				continue
			}
			// The earlier entry keeps its date, so the next run reads the files.
			if e, ok = known[r.Name]; ok {
				keep[r.Name] = e
			}
			// One that refused before and was not asked again is still known to refuse.
			if !ok || (e.Refused && run.failed[r.Name]) {
				metadata[r.Name][cluesUnreadKey] = true
			}
		}
		keep[r.Name] = e
		if len(e.Clues) > 0 {
			metadata[r.Name][cluesKey] = e.Clues
		}
	}
	if !test {
		store.save(keep)
	}

	event := log.Info()
	if missed > 0 {
		event = log.Warn().Int("not_read", missed)
		if run.stopped != "" {
			event = event.Str("reason", run.stopped)
		} else if len(run.denied) > 0 {
			event = event.Str("reason", "the token may not read the files of some repositories")
		}
	}
	event.Int("repositories", run.read).Int("unchanged", unchanged).Int("calls", run.calls).Dur("took", time.Since(started)).
		Msg("Looked for other sources in config files")
}

func pushed(r *repository) time.Time {
	if r.PushedAt == nil {
		return time.Time{}
	}
	return *r.PushedAt
}

func (cr *clueRun) allRefused() bool {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	return cr.refused >= maxRefused
}

func (cr *clueRun) readAll(ctx context.Context, repos []*repository) {
	work := make(chan []*repository)
	var wg sync.WaitGroup
	for range min(clueWorkers, (len(repos)+clueBatch-1)/clueBatch) {
		wg.Go(func() {
			for batch := range work {
				cr.readBatch(ctx, batch)
			}
		})
	}
	for batch := range slices.Chunk(repos, clueBatch) {
		work <- batch
	}
	close(work)
	wg.Wait()
	if ctx.Err() != nil {
		cr.stop("time ran out")
	}
}

func (cr *clueRun) stop(why string) {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if cr.stopped == "" {
		cr.stopped = why
	}
}

func (cr *clueRun) isStopped() bool {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	return cr.stopped != ""
}

var (
	errStopped = errors.New("no more files are read in this run")
	errNoList  = errors.New("the answer holds no list of files")
)

// call sends one request, once. A rate limit is not waited out here, as the clues can wait for the next run, and a fifth of the hour's requests is left to the plugin's other work and to whoever shares the token.
func (cr *clueRun) call(ctx context.Context, method, target, label string, data []byte, out any) error {
	if cr.isStopped() || ctx.Err() != nil {
		return errStopped
	}
	cr.mu.Lock()
	cr.calls++
	calls := cr.calls
	cr.mu.Unlock()
	if calls == maxClueCalls {
		cr.stop("enough was asked of GitHub at once")
	}
	client := cr.client
	if method == http.MethodGet {
		client = cr.lists
	}
	header, wait, err := client.send(ctx, method, target, label, data, out)
	var answer *apiError
	if wait > 0 || (errors.As(err, &answer) && answer.Limited) || (err != nil && strings.Contains(err.Error(), "rate limit")) {
		// GitHub answers a limit with 403 as well, which is no refusal.
		cr.stop("GitHub's rate limit is reached")
		return errStopped
	}
	left, errLeft := strconv.Atoi(header.Get("X-RateLimit-Remaining"))
	all, errAll := strconv.Atoi(header.Get("X-RateLimit-Limit"))
	if errLeft == nil && errAll == nil && left*5 < all {
		cr.stop("little is left of GitHub's rate limit")
	}
	return err
}

// noteFailure notes why a repository's files were not read: the token may not read them, or something else went wrong. A rate limit, which GitHub answers with 403 as well, comes here as errStopped and is neither.
func (cr *clueRun) noteFailure(r *repository, err error) {
	if err == nil || errors.Is(err, errStopped) {
		return
	}
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if s := statusOf(err); s != http.StatusForbidden && s != http.StatusNotFound {
		cr.failed[r.Name] = true
		return
	}
	cr.denied[r.Name] = true
	cr.refused++
}

// repoFiles is what is to be read of one repository.
type repoFiles struct {
	repo  *repository
	files []pickedFile
	clues []clue
	// texts are the files' contents, by object id, kept no longer than it takes to read them.
	texts map[string]string
}

func (cr *clueRun) readBatch(ctx context.Context, batch []*repository) {
	var pending []*repoFiles
	for _, r := range batch {
		// The files of those already listed are read all the same.
		if cr.allRefused() {
			break
		}
		entries, err := cr.list(ctx, r)
		if err != nil {
			continue
		}
		rf := &repoFiles{repo: r, texts: map[string]string{}}
		rf.files, rf.clues = pickFiles(entries)
		if len(rf.files) == 0 {
			cr.done(rf)
			continue
		}
		pending = append(pending, rf)
	}
	cr.query(ctx, pending)
	for _, rf := range pending {
		if cr.fetchMissing(ctx, rf) {
			cr.done(rf)
		}
	}
}

// list is every file name of the default branch in one call, or in two when the repository is so large that GitHub cuts the list short: the folder at the top is then listed whole as well.
func (cr *clueRun) list(ctx context.Context, r *repository) ([]treeEntry, error) {
	// GitHub documents a branch name here. One with a slash is asked for by its commit, where the run already knows it.
	ref := r.DefaultBranch
	if d := cr.details[r.Name]; d != nil && strings.Contains(ref, "/") {
		if i := slices.IndexFunc(d.branches, func(b branch) bool { return b.Name == r.DefaultBranch }); i >= 0 && d.branches[i].Commit.SHA != "" {
			ref = d.branches[i].Commit.SHA
		}
	}
	path := repoPath(cr.config.Owner, r.Name) + "/git/trees/" + url.PathEscape(ref)
	var t tree
	err := cr.call(ctx, http.MethodGet, cr.client.url(path, url.Values{"recursive": {"1"}}), path, nil, &t)
	switch statusOf(err) {
	case http.StatusConflict:
		// An empty repository has no tree, which is an answer.
		return nil, nil
	}
	cr.noteFailure(r, err)
	if err == nil && t.Tree == nil {
		err = errNoList
	}
	if err != nil {
		return nil, err
	}
	cr.mu.Lock()
	cr.refused = 0
	cr.mu.Unlock()
	if t.Truncated {
		var root tree
		if err := cr.call(ctx, http.MethodGet, cr.client.url(path, nil), path, nil, &root); err != nil {
			cr.noteFailure(r, err)
			return nil, err
		}
		if root.Tree == nil {
			return nil, errNoList
		}
		have := make(map[string]bool, len(t.Tree))
		for _, e := range t.Tree {
			have[e.Path] = true
		}
		for _, e := range root.Tree {
			if !have[e.Path] {
				t.Tree = append(t.Tree, e)
			}
		}
	}
	return t.Tree, nil
}

// query fetches the picked files of several repositories in one GraphQL request. Whatever it does not answer is fetched one by one through REST.
func (cr *clueRun) query(ctx context.Context, pending []*repoFiles) {
	cr.mu.Lock()
	skip := cr.noGraphQL || len(pending) == 0
	cr.mu.Unlock()
	if skip {
		return
	}
	variables := map[string]any{}
	var params, body strings.Builder
	for i, rf := range pending {
		if rf.repo.NodeID == "" {
			continue
		}
		id := fmt.Sprintf("r%d", i)
		variables[id] = rf.repo.NodeID
		fmt.Fprintf(&params, "$%s:ID!", id)
		fmt.Fprintf(&body, "%s:node(id:$%s){... on Repository{", id, id)
		for j, file := range rf.files {
			// The object id was held to hexadecimal digits when the file was picked.
			fmt.Fprintf(&body, "f%d:object(oid:%q){... on Blob{text isBinary isTruncated}} ", j, file.SHA)
		}
		body.WriteString("}} ")
	}
	if len(variables) == 0 {
		return
	}
	data, err := json.Marshal(map[string]any{"query": "query(" + params.String() + "){" + body.String() + "}", "variables": variables})
	if err != nil {
		return
	}
	var resp struct {
		Data   map[string]map[string]*clueBlob `json:"data"`
		Errors []gqlError                      `json:"errors"`
	}
	if err := cr.call(ctx, http.MethodPost, cr.client.graphqlURL(), "/graphql", data, &resp); err != nil {
		if isNotFound(err) {
			cr.mu.Lock()
			cr.noGraphQL = true
			cr.mu.Unlock()
		}
		return
	}
	if slices.ContainsFunc(resp.Errors, func(e gqlError) bool { return e.Type == "RATE_LIMITED" }) {
		cr.stop("GitHub's rate limit is reached")
		return
	}
	for i, rf := range pending {
		for j, file := range rf.files {
			if b := resp.Data[fmt.Sprintf("r%d", i)][fmt.Sprintf("f%d", j)]; b != nil && (b.Text != nil || b.IsBinary) {
				rf.texts[file.SHA] = b.content()
			}
		}
	}
}

type clueBlob struct {
	gqlBlob
	IsTruncated bool `json:"isTruncated"`
}

// content is the file's text, or "" for one that is no text or was not sent whole.
func (b *clueBlob) content() string {
	if b.Text == nil || b.IsBinary || b.IsTruncated {
		return ""
	}
	return *b.Text
}

// fetchMissing fetches one by one what the query did not bring, and reports whether every file was read.
func (cr *clueRun) fetchMissing(ctx context.Context, rf *repoFiles) bool {
	for _, file := range rf.files {
		if _, ok := rf.texts[file.SHA]; ok {
			continue
		}
		path := repoPath(cr.config.Owner, rf.repo.Name) + "/git/blobs/" + file.SHA
		var b blob
		if err := cr.call(ctx, http.MethodGet, cr.client.url(path, nil), path, nil, &b); err != nil {
			cr.noteFailure(rf.repo, err)
			return false
		}
		data, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(b.Content, "\n", ""))
		if b.Encoding != "base64" || err != nil {
			return false
		}
		rf.texts[file.SHA] = string(data)
	}
	return true
}

// done reads the texts and keeps the clues of one repository.
func (cr *clueRun) done(rf *repoFiles) {
	clues := slices.DeleteFunc(rf.clues, func(c clue) bool { return !c.allowed() })
	for _, file := range rf.files {
		clues = append(clues, readClues(file, rf.texts[file.SHA])...)
	}
	rf.texts = nil
	entry := clueEntry{PushedAt: pushed(rf.repo), Branch: rf.repo.DefaultBranch, Clues: clues[:min(len(clues), maxClues)]}
	cr.mu.Lock()
	defer cr.mu.Unlock()
	cr.fresh[rf.repo.Name] = entry
	cr.read++
}

// readClues reads one file. A file that cannot be read gives nothing: neither its text nor an error that may quote it is ever logged.
func readClues(file pickedFile, text string) (clues []clue) {
	if len(text) > maxClueFileBytes || isBinary([]byte(text)) {
		return nil
	}
	// The parsers are other people's code reading other people's text, so even a panic costs only this file.
	defer func() {
		if recover() != nil {
			clues = nil
		}
	}()
	seen := map[clue]bool{}
	where := seenIn(file.Path)
	text = strings.TrimPrefix(text, "\ufeff")
	keep := func(kind, value, service string) {
		c := clue{Kind: kind, Value: value, SeenIn: where, Service: service}
		if value != "" && !seen[c] && c.allowed() {
			seen[c] = true
			clues = append(clues, c)
		}
	}
	if file.reader.readServices != nil {
		file.reader.readServices(text, keep)
	} else {
		file.reader.read(text, func(kind, value string) { keep(kind, value, "") })
	}
	// Sorted before the cut, so an unchanged file always gives the same clues.
	slices.SortFunc(clues, func(a, b clue) int {
		if d := strings.Compare(a.Kind, b.Kind); d != 0 {
			return d
		}
		return cmp.Or(strings.Compare(a.Value, b.Value), strings.Compare(a.Service, b.Service))
	})
	return clues[:min(len(clues), maxCluesPerFile)]
}

// clueStore remembers the clues of the last run in a file, so that a repository nobody pushed to costs no call. A plugin's process ends with its run and nothing hands it what it found before. Losing the file costs only the calls.
type clueStore struct{ file string }

// clueStoreFor is the file for this sign-in and choice of repositories.
func clueStoreFor(config *Config) clueStore {
	name := clueStoreName(config)
	if name == "" {
		return clueStore{}
	}
	dir := clueCacheDir()
	if dir == "" {
		return clueStore{}
	}
	return clueStore{file: filepath.Join(dir, name)}
}

// forgetClues removes the file a run left before the setting was switched off.
func forgetClues(config *Config) {
	name := clueStoreName(config)
	if name == "" {
		return
	}
	for _, dir := range clueCacheDirs() {
		_ = os.Remove(filepath.Join(dir, name))
		sweepClues(dir)
	}
}

// clueStoreName names the file after the sign-in and the choice of repositories, so that no pipeline is given what another one's token could read. It is "" when nothing tells one run's sign-in from another's.
func clueStoreName(config *Config) string {
	identity, err := config.credential()
	switch {
	case config.appMode():
		identity = fmt.Sprintf("%s/%d", config.AppID, config.InstallationID)
	case err != nil:
		return ""
	case strings.HasPrefix(identity, installationTokenPrefix):
		// An installation's token is another one each run, so the App stands for it. Clues are only ever given for repositories the run itself listed.
		if config.AppSlug == "" {
			return ""
		}
		identity = "app/" + config.AppSlug
	}
	name, err := json.Marshal([]any{config.BaseURL, strings.ToLower(config.Owner), identity, config.Repositories, config.Topics, config.IncludePrivate, config.Filter})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(name)
	return hex.EncodeToString(sum[:]) + ".json"
}

// clueCacheDirs are the folders the file may be in: in the user's cache folder or, where that cannot be written as in a container with a read-only disk, in the temporary one.
func clueCacheDirs() []string {
	var dirs []string
	if dir, err := os.UserCacheDir(); err == nil {
		dirs = append(dirs, filepath.Join(dir, "marmot-plugin-github"))
	}
	// Root could open a folder another user made there.
	if os.Geteuid() != 0 {
		dirs = append(dirs, filepath.Join(os.TempDir(), "marmot-plugin-github"))
	}
	return dirs
}

// clueCacheDir is the first of them that only the plugin's own user can open. Without one it is "" and every run reads the files.
func clueCacheDir() string {
	for _, dir := range clueCacheDirs() {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			continue
		}
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || (info.Mode().Perm()&0o077 != 0 && filepath.Separator == '/') {
			continue
		}
		probe, err := os.CreateTemp(dir, "probe-")
		if err != nil {
			continue
		}
		_ = probe.Close()
		_ = os.Remove(probe.Name())
		return dir
	}
	return ""
}

func (s clueStore) load() map[string]clueEntry {
	if s.file == "" {
		return nil
	}
	info, err := os.Lstat(s.file)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxClueCache {
		return nil
	}
	data, err := os.ReadFile(s.file)
	if err != nil {
		return nil
	}
	var cache clueCache
	if json.Unmarshal(data, &cache) != nil || cache.Version != clueVersion {
		return nil
	}
	for name, e := range cache.Repos {
		e.Clues = slices.DeleteFunc(e.Clues, func(c clue) bool { return !c.allowed() })
		e.Clues = e.Clues[:min(len(e.Clues), maxClues)]
		cache.Repos[name] = e
	}
	return cache.Repos
}

func (s clueStore) save(repos map[string]clueEntry) {
	if s.file == "" {
		return
	}
	if len(repos) == 0 {
		_ = os.Remove(s.file)
		return
	}
	data, err := json.Marshal(clueCache{Version: clueVersion, Repos: repos})
	if err != nil {
		return
	}
	dir := filepath.Dir(s.file)
	tmp, err := os.CreateTemp(dir, "clues-")
	if err != nil {
		return
	}
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err != nil || closeErr != nil || os.Rename(tmp.Name(), s.file) != nil {
		_ = os.Remove(tmp.Name())
		return
	}
	sweepClues(dir)
}

// sweepClues removes what pipelines since deleted, changed or signed in anew left behind a month ago.
func sweepClues(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > clueCacheMaxAge {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
