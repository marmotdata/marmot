package runs

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
)

// Random runs over a small source, checked against what was really read. SQL_MODEL_SEEDS, SQL_MODEL_STEPS and SQL_MODEL_FIRST size it; with SQL_MODEL_LOSSES it looks for lost SQL alone and not at who was told; with SQL_RELEASE_BINARY, a test binary of the release before, some runs are made by that release.
//
// The oracle knows only the source and the calls, not how the code decides:
//   - a run that read the SQL of a view's database leaves exactly that on the pipeline's record, or nothing when the view has none;
//   - a run that could not read it leaves the record as it was and never empties what the asset shows;
//   - the asset shows the text of the best-ranked writer that has any. Of people that is the latest to write. Of pipelines it is the last that described the asset for the first time, changed other words or sent another text than the last it had. An owner that takes over from an earlier one goes on from what that one said, which is no first time. A row count, a text that appears, goes or comes back the same and a run that could not read it change nothing;
//   - a source changes a text to a new one or back to one it had;
//   - agents hear of a view's SQL only when the same pipeline stored another text before or never described the view, not in the first run that reads it after an upgrade, and in no run that left the record as it was;
//   - people never hear of it, and a run that calls an asset unchanged leaves updated_at alone.

type sqlWays struct {
	failed bool // runs that fail after they stored what they read
	owners bool // the owner of the first pipeline's runs changes, from none at first
	zones  bool // and may have a zone, which moves the assets
	old    bool // runs by the release before
}

type sqlModel struct {
	t    *testing.T
	e    *sqlTester
	r    *rand.Rand
	ways sqlWays
	log  []string
	next int

	source source
	pipes  []*sqlPipe
	others map[string]map[string]string // view to the SQL of writers that are no pipeline
	past   map[string][]string          // the texts a view had in the source
	// loose are views that may show a text nobody has on record: the release before keeps one when a run comes without it.
	loose map[string]bool
	// words is what the source says of a view beside its SQL.
	words map[string]int
	// leads is who described a view, by asset and writer, and turn numbers what they did there. Up to the turn in vague the oracle can't say whose text shows, as the release before decided it or an owner came back.
	leads map[string]map[string]*sqlLead
	vague map[string]int
	turn  int
}

// describedBefore reports whether the pipeline of a writer described a view as another owner.
func (m *sqlModel) describedBefore(v, writer string) bool {
	pipeline, _, _ := strings.Cut(writer, "#")
	for w := range m.leads[v] {
		if name, _, _ := strings.Cut(w, "#"); w != writer && name == pipeline {
			return true
		}
	}
	return false
}

// handedOver notes that a run gave its owner what another said of a part it could not read: the runs from before runs had owners, or else the first owner by name.
func (m *sqlModel) handedOver(v, writer string) {
	pipeline, _, _ := strings.Cut(writer, "#")
	for _, w := range slices.Sorted(maps.Keys(m.leads[v])) {
		if w == pipeline || strings.HasPrefix(w, pipeline+"#") {
			goesOn := *m.leads[v][w]
			m.leads[v][writer] = &goesOn
			return
		}
	}
	m.turn++
	m.leads[v][writer], m.vague[v] = &sqlLead{at: m.turn, unsure: true}, m.turn
}

// sqlLead is what a writer last said of a view.
type sqlLead struct {
	last   string // the last text it had, also when that is gone
	words  int
	at     int  // the turn in which it last said something else
	unsure bool // the oracle does not know what it had
}

// said notes what a pipeline's run said of a view. Without read, text is what it has on record.
func (m *sqlModel) said(v, writer, earlier, text string, words int, read, old bool) {
	if m.leads[v] == nil {
		m.leads[v] = map[string]*sqlLead{}
	}
	m.turn++
	l := m.leads[v][writer]
	if from := m.leads[v][earlier]; l == nil && from != nil {
		goesOn := *from
		l = &goesOn
		m.leads[v][writer] = l
	}
	switch {
	case old || l != nil && l.unsure:
		m.leads[v][writer] = &sqlLead{last: text, words: words, at: m.turn, unsure: old && text == ""}
		m.vague[v] = m.turn
		return
	case l == nil:
		m.leads[v][writer] = &sqlLead{last: text, words: words, at: m.turn}
		if earlier == "" && m.describedBefore(v, writer) {
			// The part was held for an earlier owner until now, or the owner is back. The oracle does not follow which.
			m.vague[v] = m.turn
		}
		return
	}
	if l.words != words || read && text != "" && l.last != "" && l.last != text {
		l.at = m.turn
	}
	l.words = words
	if text != "" {
		l.last = text
	}
}

type sqlPipe struct {
	name, owner string
	record      map[string]string // view to the text this owner has on record, "" for none, absent when it never sent the view
	fresh       map[string]bool   // true for views whose text no run has read since the upgrade, false once one has; views are left out where only another owner's runs, or failed ones, can tell
	base        map[string]bool   // views a completed run of this owner sent, which later ones are compared with
	scripted    map[string]bool   // views a script sent in a run that failed
	done        []string          // the owners of its completed runs, in order
}

// earlier is the writer whose words an owner's first runs go on from: the last of the same person's, or else the runs from before runs had owners. It is empty once the owner completed a run.
func (p *sqlPipe) earlier() string {
	person, _, _ := cutOwner(p.owner)
	if slices.Contains(p.done, p.owner) {
		return ""
	}
	for _, owner := range slices.Backward(p.done) {
		if theirs, _, _ := cutOwner(owner); owner != "" && theirs == person {
			return WriterKey(p.name, "proxmox", owner)
		}
	}
	if slices.Contains(p.done, "") {
		return WriterKey(p.name, "proxmox", "")
	}
	return ""
}

func (p *sqlPipe) writer() string { return WriterKey(p.name, "proxmox", p.owner) }

var otherWriters = map[string]string{"openlineage": asset.RoleReference, "api:user:1": asset.RoleManual, "api:service_account:1": asset.RoleManual}

func (m *sqlModel) note(f string, a ...any) { m.log = append(m.log, fmt.Sprintf(f, a...)) }

func (m *sqlModel) fail(f string, a ...any) {
	m.t.Helper()
	from := max(0, len(m.log)-14)
	m.t.Fatalf("%s\nthe last steps:\n  %s", fmt.Sprintf(f, a...), joined(m.log[from:]))
}

func joined(lines []string) string {
	out := ""
	for _, l := range lines {
		out += l + "\n  "
	}
	return out
}

// text is another text for a view: none, one it had before or a new one.
func (m *sqlModel) text(v string) string {
	switch n := m.r.Intn(8); {
	case n < 2:
		return ""
	case n < 4 && len(m.past[v]) > 0:
		return m.past[v][m.r.Intn(len(m.past[v]))]
	}
	m.next++
	made := fmt.Sprintf("select %d", m.next)
	m.past[v] = append(m.past[v], made)
	return made
}

func (m *sqlModel) anyView() (string, string) {
	d := []string{"shop", "crm", "erp"}[m.r.Intn(3)]
	views := slices.Sorted(maps.Keys(m.source[d]))
	return d, views[m.r.Intn(len(views))]
}

func (m *sqlModel) step() {
	switch n := m.r.Intn(20); {
	case n < 5:
		d, v := m.anyView()
		now := m.source[d][v]
		now.sql = m.text(v)
		m.source = m.source.with(d, v, now)
		m.note("the source changes %s.%s to %q", d, v, now.sql)
	case n < 7:
		d, v := m.anyView()
		now := m.source[d][v]
		if m.r.Intn(3) == 0 {
			m.words[v]++
			m.note("%s.%s is described otherwise", d, v)
			return
		}
		now.rows++
		m.source = m.source.with(d, v, now)
		m.note("%s.%s has more rows", d, v)
	case n < 9:
		m.other()
	case n < 10:
		m.e.upgraded(m.t)
		for _, p := range m.pipes {
			for _, views := range m.source {
				for v := range views {
					p.fresh[v], p.fresh[v+ownInZone] = true, true
				}
			}
		}
		m.note("back a release and forward")
	case n < 11 && m.ways.owners:
		p := m.pipes[0]
		owners := []string{"user:1", "schedule:5"}
		if m.ways.zones {
			owners = append(owners, "user:1/home", "user:1/home")
		}
		p.owner = owners[m.r.Intn(len(owners))]
		p.record, p.base = map[string]string{}, map[string]bool{}
		// What one owner's runs read, the next may not know of.
		maps.DeleteFunc(p.fresh, func(_ string, fresh bool) bool { return !fresh })
		m.note("%s now runs as %s", p.name, p.owner)
	default:
		m.run(m.pipes[m.r.Intn(len(m.pipes))])
	}
}

// other is a writer that is no pipeline: OpenLineage, a person or a service account.
func (m *sqlModel) other() {
	_, name := m.anyView()
	v := name
	if m.asset(name+ownInZone) != nil && m.r.Intn(2) == 0 {
		v += ownInZone
	}
	a := m.asset(v)
	if a == nil {
		return
	}
	writer := m.pickKey(otherWriters)
	fields := asset.ContributionFields{Tags: []string{"t"}}
	if text := m.text(name); text != "" {
		language := "sql"
		fields.Query, fields.QueryLanguage = &text, &language
		if m.others[v] == nil {
			m.others[v] = map[string]string{}
		}
		m.others[v][writer] = text
	} else {
		delete(m.others[v], writer)
	}
	_, err := m.e.assets.Contribute(context.Background(), a.ID, writer, otherWriters[writer], fields, true)
	require.NoError(m.t, err)
	m.loose[v] = false
	m.turn++
	if m.leads[v] == nil {
		m.leads[v] = map[string]*sqlLead{}
	}
	m.leads[v][writer] = &sqlLead{at: m.turn}
	m.note("%s says %q of %s", writer, m.others[v][writer], v)
	m.check(v)
}

func (m *sqlModel) pickKey(from map[string]string) string {
	keys := slices.Sorted(maps.Keys(from))
	return keys[m.r.Intn(len(keys))]
}

func (m *sqlModel) run(p *sqlPipe) {
	unread, found := map[string]bool{}, source{}
	var parts []NotReadInput
	for _, d := range []string{"shop", "crm", "erp"} {
		switch m.r.Intn(8) {
		case 0, 1:
			unread[d] = true
			found[d] = withoutSQL(source{d: m.source[d]})[d]
		case 2:
			parts = append(parts, NotReadInput{Under: sqlDatabase(d), Reason: "The database " + d + " is off."})
		default:
			found[d] = m.source[d]
		}
	}
	if len(found) == 0 {
		return // such a run is refused
	}
	zone := ""
	if _, z, zoned := cutOwner(p.owner); zoned {
		zone = z
	}
	r := found.sent(zone)
	r.Pipeline, r.Owner, r.Parts = p.name, p.owner, parts
	for _, a := range r.Assets {
		if a.Type == "view" {
			a.Metadata["about"] = fmt.Sprintf("words %d", m.words[a.Name])
		}
	}
	for i := range r.Parts {
		if zone != "" {
			r.Parts[i].Under = inZone(r.Parts[i].Under, zone)
		}
	}
	if m.ways.failed && m.r.Intn(5) == 0 {
		r.End = plugin.StatusFailed
	}
	old := m.ways.old && m.r.Intn(4) == 0
	m.note("%s as %q: not read %v, SQL not read %v, ends %s, old %v", p.name, p.owner, parts, slices.Sorted(maps.Keys(unread)), r.End, old)

	type state struct {
		shown, at string
		own       map[string]string
	}
	states := func() map[string]state {
		out := map[string]state{}
		for _, views := range m.source {
			for v := range views {
				for _, key := range []string{v, v + ownInZone} {
					if a := m.asset(key); a != nil {
						shown, own := m.says(a)
						out[key] = state{shown, a.UpdatedAt.String(), own}
					}
				}
			}
		}
		return out
	}
	before := states()
	var out runOutcome
	if old {
		out = m.e.byOldRelease(m.t, r)
	} else {
		out = m.e.make(m.t, r)
	}
	after := states()

	told := toldOfSQL(out.Agents)
	if os.Getenv("SQL_MODEL_LOSSES") != "" {
		told = nil
	}
	toldAtAll := told
	// Pipelines have equal say, and so do the owners a pipeline had. Where their texts differ the asset can change from one to the other in a run that read only one of them. A run that read none must not change it.
	told = slices.DeleteFunc(slices.Clone(told), func(v string) bool {
		key := m.key(v, zone)
		texts := map[string]bool{}
		for _, own := range []map[string]string{before[key].own, after[key].own} {
			for writer, text := range own {
				if strings.HasPrefix(writer, "run:") && text != "" {
					texts[text] = true
				}
			}
		}
		// A text this run brings for the first time is not one of theirs. One that could not be read is empty here.
		if now := found[m.databaseOf(v)][v].sql; now != "" && now != p.record[key] {
			delete(texts, now)
		}
		return len(texts) > 1
	})
	if len(toldOfSQL(out.People)) > 0 {
		m.fail("people were told of SQL: %v", out.People)
	}
	read, earlier := map[string]bool{}, p.earlier()
	if r.End == plugin.StatusCompleted {
		p.done = append(p.done, p.owner)
	}
	for d, views := range found {
		for name, now := range views {
			v := m.key(name, zone)
			was, is := before[v], after[v]
			had, sentBefore := p.record[v]
			isFresh, isKnown := p.fresh[v]
			recorded := is.own[p.writer()]
			if out.Status[name] == StatusFailed {
				m.fail("%s failed", v)
			}
			// A database whose views really have no SQL at all looks the same as one that could not be read.
			none := unread[d] || !slices.ContainsFunc(slices.Collect(maps.Values(views)), func(s seen) bool { return s.sql != "" })
			if none || old {
				m.said(v, p.writer(), earlier, recorded, m.words[name], false, old)
			} else {
				m.said(v, p.writer(), earlier, now.sql, m.words[name], true, false)
			}
			switch {
			case old:
				// It keeps the old text when nothing else changed, and the asset's when the new one is missing.
				p.record[v] = recorded
				if was.shown != "" && is.shown == "" {
					m.fail("%s lost its SQL to a run of the release before", v)
				}
				m.loose[v] = true
				continue
			case none:
				if was.shown != "" && is.shown == "" {
					m.fail("%s showed %q and shows nothing after a run that could not read it", v, was.shown)
				}
				if was.shown != "" && was.shown != is.shown {
					m.fail("%s showed %q and shows %q after a run that could not read it", v, was.shown, is.shown)
				}
				// A run that could not read a text repeats the one the asset shows, which another pipeline with equal say may have read since.
				if sentBefore && had != recorded && recorded != was.shown {
					m.fail("%s had %q on record and has %q after a run that could not read it", v, had, recorded)
				}
				if slices.Contains(toldAtAll, name) {
					m.fail("agents were told of the SQL of %s, which the run could not read", v)
				}
			default:
				read[v] = true
				if recorded != now.sql {
					m.fail("%s was read as %q and has %q on record", v, now.sql, recorded)
				}
				if slices.Contains(told, name) && (now.sql == "" || had == now.sql || p.base[v] && (p.fresh[v] || had == "")) {
					m.fail("agents were told of the SQL of %s, %q before and %q now, fresh %v", v, had, now.sql, p.fresh[v])
				}
				if r.End == plugin.StatusCompleted && p.base[v] && isKnown && !isFresh && had != "" && now.sql != "" && had != now.sql {
					if out.Status[name] != StatusUpdated {
						m.fail("%s changed from %q to %q and is called %s", v, had, now.sql, out.Status[name])
					}
					if was.shown != is.shown && !slices.Contains(toldOfSQL(out.Agents), name) {
						m.fail("agents were not told that %s changed from %q to %q", v, had, now.sql)
					}
				}
				m.loose[v] = false
			}
			if out.Status[name] == StatusUnchanged && sentBefore && p.base[v] && was.at != is.at {
				m.fail("%s is unchanged but updated_at moved", v)
			}
			p.record[v] = recorded
		}
	}
	for v := range before {
		m.check(v)
		if _, still := after[v]; !still {
			m.fail("%s is gone", v)
		}
		for _, q := range m.pipes {
			if text, known := q.record[v]; known && q != p && after[v].own[q.writer()] != text {
				m.fail("%s: %s had %q on record and has %q after a run of another", v, q.name, text, after[v].own[q.writer()])
			}
		}
	}
	for _, views := range found {
		for v := range views {
			v = m.key(v, zone)
			switch {
			case old:
				p.fresh[v] = true
			case r.End == plugin.StatusFailed && (p.scripted[v] || !strings.HasPrefix(p.owner, "schedule:")):
				// What a script sent in a run that failed is not compared with, so nothing is known from it, nor from any later run that fails.
				p.scripted[v] = true
			case read[v] && (r.End == plugin.StatusCompleted || p.base[v]):
				p.fresh[v] = false
			case read[v]:
				// A failed run counts, but not beside an earlier owner's that is taken over.
				delete(p.fresh, v)
			}
			if r.End == plugin.StatusCompleted {
				p.base[v] = true
			}
		}
	}
}

// ownInZone marks a view that is an asset of its own in the zone. A view first found there, or by another pipeline without a zone too, is one, while a view that got its zone later is the same asset under both names.
const ownInZone = "@home"

func (m *sqlModel) key(v, zone string) string {
	if zone == "" {
		return v
	}
	today, err := m.e.assets.ResolveMRNs(context.Background(), []string{viewMRN(v), inZone(viewMRN(v), zone)})
	require.NoError(m.t, err)
	if today[0] == today[1] {
		return v
	}
	return v + ownInZone
}

// asset is the asset of a key, or nil. One that is not the zone's own is only found without the mark.
func (m *sqlModel) asset(key string) *asset.Asset {
	v, inHome := strings.CutSuffix(key, ownInZone)
	name := viewMRN(v)
	if inHome {
		if m.key(v, "home") == v {
			return nil
		}
		name = inZone(name, "home")
	}
	a, err := m.e.assets.GetByMRN(context.Background(), name)
	if err != nil {
		return nil
	}
	return a
}

// says gives what an asset shows and what each writer has on record.
func (m *sqlModel) says(a *asset.Asset) (string, map[string]string) {
	list, err := m.e.assets.Contributions(context.Background(), a.ID)
	require.NoError(m.t, err)
	own := map[string]string{}
	for _, c := range list {
		if c.Fields.Query != nil {
			own[c.Writer] = *c.Fields.Query
		}
	}
	if a.Query == nil {
		return "", own
	}
	return *a.Query, own
}

func (m *sqlModel) databaseOf(v string) string {
	for d, views := range m.source {
		if _, ok := views[v]; ok {
			return d
		}
	}
	return ""
}

func cutOwner(owner string) (person, zone string, zoned bool) {
	for i, c := range owner {
		if c == '/' {
			return owner[:i], owner[i+1:], true
		}
	}
	return owner, "", false
}

// check compares what an asset shows with what is on record.
func (m *sqlModel) check(v string) {
	a := m.asset(v)
	if a == nil {
		return
	}
	list, err := m.e.assets.Contributions(context.Background(), a.ID)
	require.NoError(m.t, err)
	rank := map[string]int{asset.RoleManual: 0, asset.RoleNative: 1, asset.RoleFederated: 2, asset.RoleCommunity: 3, asset.RoleReference: 4}
	best, texts := 9, []string{}
	leads := m.leads[v]
	for _, c := range list {
		if strings.HasPrefix(c.Writer, "run:") && leads[c.Writer] == nil {
			m.handedOver(v, c.Writer)
		}
	}
	maps.DeleteFunc(leads, func(writer string, _ *sqlLead) bool {
		return !slices.ContainsFunc(list, func(c asset.Contribution) bool { return c.Writer == writer })
	})
	want, first := "", 0
	for _, c := range list {
		if want, isOther := m.others[v][c.Writer]; isOther && (c.Fields.Query == nil || *c.Fields.Query != want) {
			m.fail("%s: what %s said is gone", v, c.Writer)
		}
		if c.Fields.Query == nil || *c.Fields.Query == "" {
			continue
		}
		if r := rank[c.Role]; r < best {
			best, texts, first = r, nil, 0
		} else if r > best {
			continue
		}
		texts = append(texts, *c.Fields.Query)
		if at := leads[c.Writer].at; at > first {
			want, first = *c.Fields.Query, at
		}
	}
	shown, _ := m.says(a)
	if len(texts) == 0 && shown != "" && !m.loose[v] {
		m.fail("%s shows %q, which nobody has on record", v, shown)
	}
	if len(texts) > 0 && !slices.Contains(texts, shown) && !m.loose[v] {
		m.fail("%s shows %q and the records say %q", v, shown, texts)
	}
	if len(texts) > 0 && first > m.vague[v] && !m.loose[v] && shown != want {
		m.fail("%s shows %q and must show %q", v, shown, want)
	}
}

// byOldRelease has the release before make a run.
func (e *sqlTester) byOldRelease(t *testing.T, r oneRun) runOutcome {
	t.Helper()
	binary := os.Getenv("SQL_RELEASE_BINARY")
	file := filepath.Join(t.TempDir(), "run.json")
	raw, err := json.Marshal(r)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file, raw, 0o600))
	dsn, err := url.Parse(os.Getenv("MARMOT_TEST_POSTGRES_DSN"))
	require.NoError(t, err)
	dsn.Path = "/" + e.pool.Config().ConnConfig.Database
	cmd := exec.Command(binary, "-test.run", "^TestSQLTester_OneRun$") //nolint:gosec // G204: the binary is named by whoever runs the test
	cmd.Env = append(os.Environ(), "SQL_RUN="+file, "SQL_RUN_DSN="+dsn.String())
	said, err := cmd.CombinedOutput()
	require.NoError(t, err, string(said))
	raw, err = os.ReadFile(file + ".out") //nolint:gosec // G304: our own file
	require.NoError(t, err)
	var out runOutcome
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

func sqlSize(name string, otherwise int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return otherwise
}

func TestSQLTester_Model(t *testing.T) {
	t.Parallel()
	ways := map[string]sqlWays{"plain": {}, "runs that fail": {failed: true}, "owners": {owners: true}, "zones": {owners: true, zones: true}, "all": {failed: true, owners: true, zones: true}}
	if os.Getenv("SQL_RELEASE_BINARY") != "" {
		ways["the release before"] = sqlWays{old: true}
	}
	for name, w := range ways {
		t.Run(name, func(t *testing.T) {
			seeds, first := sqlSize("SQL_MODEL_SEEDS", 5), sqlSize("SQL_MODEL_FIRST", 1)
			if w.old {
				seeds = max(1, seeds/4)
			}
			for seed := first; seed < first+seeds; seed++ {
				t.Run(strconv.Itoa(seed), func(t *testing.T) {
					t.Parallel()
					m := &sqlModel{t: t, e: newSQLTester(t), r: rand.New(rand.NewSource(int64(seed))), ways: w, others: map[string]map[string]string{}, past: map[string][]string{}, loose: map[string]bool{}, words: map[string]int{}, leads: map[string]map[string]*sqlLead{}, vague: map[string]int{}} //nolint:gosec // G404: a test wants the same numbers again
					m.source = source{}
					for i, d := range []string{"shop", "crm", "erp"} {
						m.source[d] = map[string]seen{}
						for j := range 3 {
							v := fmt.Sprintf("v%d%d", i, j)
							m.source[d][v] = seen{m.text(v), 1}
							m.others[v] = map[string]string{}
						}
					}
					for _, name := range []string{"lab", "second"} {
						m.pipes = append(m.pipes, &sqlPipe{name: name, owner: "user:1", record: map[string]string{}, fresh: map[string]bool{}, base: map[string]bool{}, scripted: map[string]bool{}})
					}
					if w.owners {
						m.pipes[0].owner = ""
					}
					for range sqlSize("SQL_MODEL_STEPS", 60) {
						m.step()
					}
				})
			}
		})
	}
}
