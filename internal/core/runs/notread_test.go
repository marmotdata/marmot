package runs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

const pve2Off = "The node pve2 is off."

func labMRN(kind, name string) string { return "mrn://asset/" + kind + "/proxmox/" + name }

func lab(kind, name string) CreateAssetInput {
	m := labMRN(kind, name)
	return CreateAssetInput{Name: name, MRN: &m, Type: kind, Providers: []string{"Proxmox"}}
}

func edge(kind, source, target string) LineageInput {
	return LineageInput{Source: source, Target: target, Type: kind}
}

type notReadEnv struct {
	*docsTestEnv
	assets asset.Service
	owner  string
}

func newNotReadEnv(t *testing.T) *notReadEnv {
	t.Helper()
	pool := pgtest.TempDB(t)
	recorder := recorderStub{}
	assets := asset.NewService(asset.NewPostgresRepository(pool, recorder))
	lineageService := lineage.NewService(lineage.NewPostgresRepository(pool), assets)
	terms := glossary.NewService(glossary.NewPostgresRepository(pool, recorder))
	env := &docsTestEnv{lineage: lineageService, pool: pool, pipeline: "lab"}
	env.service = NewService(NewPostgresRepository(pool), assets, lineageService, terms, nil, recorder)
	return &notReadEnv{docsTestEnv: env, assets: assets, owner: "schedule:1"}
}

type harvest struct {
	assets []CreateAssetInput
	edges  []LineageInput
	terms  []GlossaryTermInput
}

func (e *notReadEnv) harvest(t *testing.T, h harvest, notRead ...NotReadInput) *ProcessAssetsResponse {
	t.Helper()
	ctx := context.Background()
	run, err := e.service.StartRunAs(ctx, e.pipeline, "proxmox", "tester", e.owner, plugin.RawPluginConfig{})
	require.NoError(t, err)
	response, err := e.service.ProcessEntities(ReadInFull(ctx), run.RunID, h.assets, h.edges, nil, nil, h.terms, e.pipeline, "proxmox", notRead...)
	require.NoError(t, err)
	require.NoError(t, e.service.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{Warnings: response.Warnings}, ""))
	return response
}

func (e *notReadEnv) has(t *testing.T, m string) bool {
	t.Helper()
	found, err := e.assets.GetByMRNs(context.Background(), []string{m})
	require.NoError(t, err)
	return found[m] != nil
}

var (
	pve1, pve2  = labMRN("node", "pve1"), labMRN("node", "pve2")
	vm101, vm20 = labMRN("vm", "101"), labMRN("vm", "20")
	nas         = labMRN("storage", "nas")
	disk        = labMRN("disk", "101-0")
	off         = NotReadInput{Under: pve2, Reason: pve2Off}
)

// homelab is two nodes that share a storage; vm 101 with a disk of its own is on pve2 and vm 20 is on pve1.
func homelab() harvest {
	return harvest{
		assets: []CreateAssetInput{lab("node", "pve1"), lab("node", "pve2"), lab("vm", "20"), lab("vm", "101"), lab("disk", "101-0"), lab("storage", "nas")},
		edges: []LineageInput{
			edge("CONTAINS", pve1, vm20), edge("CONTAINS", pve1, nas), edge("CONTAINS", pve2, vm101), edge("CONTAINS", pve2, nas), edge("CONTAINS", vm101, disk),
			edge("DEPENDS_ON", nas, vm101), edge("DEPENDS_ON", nas, vm20),
		},
	}
}

// pve1Only is what the plugin can read while pve2 is off.
func pve1Only() harvest {
	return harvest{
		assets: []CreateAssetInput{lab("node", "pve1"), lab("vm", "20"), lab("storage", "nas")},
		edges:  []LineageInput{edge("CONTAINS", pve1, vm20), edge("CONTAINS", pve1, nas), edge("DEPENDS_ON", nas, vm20)},
	}
}

func TestAnUnreadPartIsKeptForAsLongAsItIsUnread(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	e.harvest(t, homelab())

	for range 3 {
		r := e.harvest(t, pve1Only(), off)
		assert.Equal(t, []string{pve2Off + " Marmot kept the 3 assets it already had from there."}, r.Warnings)
		assert.Empty(t, r.StaleEntitiesRemoved)
		assert.Zero(t, r.LineageDeleted)
		for _, m := range []string{pve2, vm101, disk} {
			assert.True(t, e.has(t, m), m)
		}
		for _, l := range [][2]string{{pve2, vm101}, {pve2, nas}, {vm101, disk}, {nas, vm101}} {
			assert.True(t, e.edgeExists(t, l[0], l[1]), l)
		}
	}

	back := e.harvest(t, homelab())
	for m, status := range statusesOf(back) {
		assert.Equal(t, StatusUnchanged, status, m)
	}

	e.harvest(t, pve1Only(), off)
	gone := e.harvest(t, pve1Only())
	assert.ElementsMatch(t, []string{pve2, vm101, disk}, gone.StaleEntitiesRemoved, "a part that was read and is empty goes, however long it was unread before")
}

func TestWhatWasReadStillGoesWhileAnotherPartIsUnread(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	e.harvest(t, homelab())
	r := e.harvest(t, harvest{assets: []CreateAssetInput{lab("node", "pve1"), lab("storage", "nas")}, edges: []LineageInput{edge("CONTAINS", pve1, nas)}}, off)
	assert.Equal(t, []string{vm20}, r.StaleEntitiesRemoved)
	assert.True(t, e.has(t, vm101))
}

func TestAGuestThatMovedOffAnUnreadNode(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	e.harvest(t, homelab())
	e.harvest(t, pve1Only(), off)

	moved := pve1Only()
	moved.assets = append(moved.assets, lab("vm", "101"))
	moved.edges = append(moved.edges, edge("CONTAINS", pve1, vm101))
	r := e.harvest(t, moved, off)
	assert.False(t, e.edgeExists(t, pve2, vm101), "it is on pve1 now")
	assert.True(t, e.edgeExists(t, pve1, vm101))
	assert.True(t, e.edgeExists(t, pve2, nas), "a shared storage has not moved")
	assert.Equal(t, []string{disk}, r.StaleEntitiesRemoved, "pve1 was read and the guest has no disk there")

	r = e.harvest(t, pve1Only(), off)
	assert.Equal(t, []string{vm101}, r.StaleEntitiesRemoved, "it was deleted from pve1, which was read")
}

func TestLeftHolders(t *testing.T) {
	t.Parallel()
	pool, pool2, pve3 := labMRN("pool", "a"), labMRN("pool", "b"), labMRN("node", "pve3")
	for name, tc := range map[string]struct{ before, now, left []string }{
		"found where it was":                 {[]string{pve1}, []string{pve1}, nil},
		"not said where it is":               {[]string{pve1}, nil, nil},
		"moved to another node":              {[]string{pve1}, []string{pve2}, []string{pve1}},
		"moved to another node in its pool":  {[]string{pool, pve1}, []string{pool, pve2}, []string{pve1}},
		"moved to another node and pool":     {[]string{pool, pve1}, []string{pve2, pool2}, []string{pool, pve1}},
		"put in a pool as well":              {[]string{pve1}, []string{pve1, pool}, nil},
		"found in a pool, its node not said": {[]string{pve1}, []string{pool}, nil},
		"shared, and one more shares it":     {[]string{pve1, pve2}, []string{pve1, pve3}, nil},
		"shared, and only a new one is read": {[]string{pve1, pve2}, []string{pve3}, nil},
	} {
		assert.Equal(t, tc.left, leftHolders(tc.before, tc.now), name)
	}
}

func TestATypeThatWasNotRead(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	e.harvest(t, homelab())
	without := harvest{assets: []CreateAssetInput{lab("node", "pve1"), lab("node", "pve2"), lab("storage", "nas")}, edges: []LineageInput{edge("CONTAINS", pve1, nas), edge("CONTAINS", pve2, nas)}}
	r := e.harvest(t, without, NotReadInput{Type: "VM", Reason: "The token can't read guests."})
	require.Len(t, r.Warnings, 1)
	assert.Contains(t, r.Warnings[0], "The token can't read guests. Marmot kept the 3 assets it already had from there. If they are gone from the source, remove them")
	assert.True(t, e.edgeExists(t, nas, vm20))

	r = e.harvest(t, without, NotReadInput{Under: pve2, Type: "vm", Reason: "The token can't read the guests of pve2."})
	assert.Equal(t, []string{vm20}, r.StaleEntitiesRemoved)
	assert.True(t, e.has(t, disk))
}

// A client that lost the right to read the policy leaves the policy out and names it, since sending it without its rules would replace them.
func TestAnAssetThatWasNotReadKeepsItsDetails(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	policyMRN := labMRN("policy", "acl")
	withRules := func(rules string) harvest {
		policy := lab("policy", "acl")
		policy.Metadata = map[string]interface{}{"rules": rules}
		return harvest{assets: []CreateAssetInput{lab("node", "pve1"), policy}, edges: []LineageInput{edge("APPLIES_TO", policyMRN, pve1)}}
	}
	rules := func() interface{} {
		found, err := e.assets.GetByMRNs(context.Background(), []string{policyMRN})
		require.NoError(t, err)
		require.NotNil(t, found[policyMRN])
		return found[policyMRN].Metadata["rules"]
	}
	e.harvest(t, withRules("group:family -> nas"))
	for range 2 {
		r := e.harvest(t, harvest{assets: []CreateAssetInput{lab("node", "pve1")}}, NotReadInput{Under: policyMRN, Reason: "The client can't read the policy."})
		assert.Equal(t, []string{"The client can't read the policy. Marmot kept the asset it already had from there."}, r.Warnings)
		assert.Equal(t, "group:family -> nas", rules())
		assert.True(t, e.edgeExists(t, policyMRN, pve1))
	}
	e.harvest(t, withRules("group:family -> *"))
	assert.Equal(t, "group:family -> *", rules())
}

func TestAnUnreadPartOnTheFirstRunOnlyWarns(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	r := e.harvest(t, pve1Only(), off)
	assert.Equal(t, []string{pve2Off}, r.Warnings)
	assert.False(t, e.has(t, pve2))

	r = e.harvest(t, harvest{assets: []CreateAssetInput{lab("node", "pve1"), lab("storage", "nas")}, edges: []LineageInput{edge("CONTAINS", pve1, nas)}}, off)
	assert.Equal(t, []string{vm20}, r.StaleEntitiesRemoved, "a node that was never read does not keep what another one lost")
}

func TestAParentAFilterLeavesOutStillKeepsWhatItHeld(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	guests := harvest{assets: []CreateAssetInput{lab("vm", "20"), lab("vm", "101")}}
	e.harvest(t, guests)
	r := e.harvest(t, harvest{assets: guests.assets[:1]}, off)
	assert.Empty(t, r.StaleEntitiesRemoved)
}

func TestAPersonCanDeleteAnAssetOfAnUnreadPart(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	e.harvest(t, homelab())
	require.NoError(t, e.assets.Delete(context.Background(), mustID(t, e.assets, vm101)))
	for range 2 {
		e.harvest(t, pve1Only(), off)
		assert.False(t, e.has(t, vm101))
		assert.True(t, e.has(t, disk))
	}
}

// A plugin names every guest the source still lists on a node that is off, and one of them may be new.
func TestTheWarningTellsKnownFromGuessed(t *testing.T) {
	t.Parallel()
	newGuest := NotReadInput{Under: labMRN("vm", "300"), Reason: pve2Off}
	e := newNotReadEnv(t)
	e.harvest(t, homelab())
	r := e.harvest(t, pve1Only(), off, newGuest)
	assert.Equal(t, []string{pve2Off + " Marmot kept the 3 assets it already had from there."}, r.Warnings)

	e = newNotReadEnv(t)
	full := homelab()
	full.assets = append(full.assets, lab("pool", "a"), lab("pool", "b"))
	e.harvest(t, full)
	r = e.harvest(t, pve1Only(), off, newGuest)
	assert.Equal(t, []string{pve2Off + " Marmot kept the 3 assets it already had from there, and 2 more that may belong to it."}, r.Warnings)
}

// A guest that moved to a node after the last run and before that node went off is still known under the node it left.
func TestAGuestNamedByItselfStaysWhenItsNewNodeIsOff(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	e.harvest(t, homelab())
	moved := harvest{assets: []CreateAssetInput{lab("node", "pve1"), lab("storage", "nas")}, edges: []LineageInput{edge("CONTAINS", pve1, nas)}}
	e.harvest(t, moved, off, NotReadInput{Under: vm20, Reason: pve2Off})
	assert.True(t, e.has(t, vm20))
}

func TestAnUnreadTypeKeepsWhatADeletedAssetHeld(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	e.harvest(t, homelab())
	require.NoError(t, e.assets.Delete(context.Background(), mustID(t, e.assets, vm101)))
	noGuests := harvest{assets: []CreateAssetInput{lab("node", "pve1"), lab("node", "pve2"), lab("storage", "nas")}, edges: []LineageInput{edge("CONTAINS", pve1, nas), edge("CONTAINS", pve2, nas)}}
	for range 2 {
		e.harvest(t, noGuests, NotReadInput{Type: "vm", Reason: "The token can't read guests."})
		assert.False(t, e.has(t, vm101))
		assert.True(t, e.has(t, disk), "the guest it is in could not be read")
	}
	e.harvest(t, noGuests)
	assert.False(t, e.has(t, disk))
}

func TestARunThatReadNothingFails(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	e.harvest(t, homelab())
	ctx := context.Background()
	for _, tc := range []struct {
		assets []CreateAssetInput
		part   NotReadInput
	}{
		{nil, off},
		{pve1Only().assets, NotReadInput{Reason: pve2Off}},
		{pve1Only().assets, NotReadInput{Under: pve2}},
		{pve1Only().assets, NotReadInput{Under: "pve2", Reason: pve2Off}},
	} {
		run, err := e.service.StartRunAs(ctx, e.pipeline, "proxmox", "tester", e.owner, plugin.RawPluginConfig{})
		require.NoError(t, err)
		_, err = e.service.ProcessEntities(ctx, run.RunID, tc.assets, nil, nil, nil, nil, e.pipeline, "proxmox", tc.part)
		require.ErrorIs(t, err, ErrInvalidInput)
	}
	assert.True(t, e.has(t, vm101))
	assert.True(t, e.has(t, vm20))
}

func TestAnotherPipelinesAssetIsJudgedByEachPipelineAlone(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	e.harvest(t, homelab())
	e.pipeline = "other"
	e.harvest(t, homelab())
	e.harvest(t, pve1Only())
	assert.True(t, e.has(t, vm101), "the first pipeline still describes it")
	e.pipeline = "lab"
	e.harvest(t, pve1Only(), off)
	assert.True(t, e.has(t, vm101))
	r := e.harvest(t, pve1Only())
	assert.Contains(t, r.StaleEntitiesRemoved, vm101, "nobody describes it any more")
}

func TestTheFirstRunOfAnOwnerTakesOverTheUnreadPart(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	e.owner = ""
	e.harvest(t, homelab())
	e.owner = "schedule:1"
	e.harvest(t, pve1Only(), off)
	assert.True(t, e.has(t, vm101))
	assert.True(t, e.edgeExists(t, pve2, vm101))
	r := e.harvest(t, pve1Only())
	assert.ElementsMatch(t, []string{pve2, vm101, disk}, r.StaleEntitiesRemoved)
	assert.False(t, e.edgeExists(t, pve2, nas))
}

func TestAZoneSetWhileAPartIsUnread(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	e.harvest(t, homelab())
	zoned := pve1Only()
	for i, a := range zoned.assets {
		m := inZone(*a.MRN, "home")
		zoned.assets[i].MRN = &m
	}
	for i, l := range zoned.edges {
		zoned.edges[i].Source, zoned.edges[i].Target = inZone(l.Source, "home"), inZone(l.Target, "home")
	}
	r := e.harvest(t, zoned, NotReadInput{Under: inZone(pve2, "home"), Reason: pve2Off})
	assert.Empty(t, r.StaleEntitiesRemoved)
	assert.True(t, e.has(t, disk))
}

func TestTermsStayWhileAPartIsUnread(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	full := homelab()
	full.terms = []GlossaryTermInput{{Name: "Guest", Definition: "A machine that runs on a node."}}
	e.harvest(t, full)
	assert.Nil(t, e.harvest(t, pve1Only(), off).Glossary)
	r := e.harvest(t, pve1Only())
	require.NotNil(t, r.Glossary)
	assert.Equal(t, 1, r.Glossary.TermsRemoved)
}

// labSource returns one result a run.
type labSource struct{ results []*plugin.DiscoveryResult }

func (s *labSource) Validate(c plugin.RawPluginConfig) (plugin.RawPluginConfig, error) { return c, nil }

func (s *labSource) Discover(context.Context, plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	result := s.results[0]
	s.results = s.results[1:]
	return result, nil
}

func TestAScheduledRunShowsWhatItCouldNotRead(t *testing.T) {
	e := newNotReadEnv(t)
	ctx := context.Background()
	schedules := NewScheduleService(NewSchedulePostgresRepository(e.pool))
	node := func(m string) asset.Asset {
		name := m[len(m)-4:]
		return asset.Asset{Name: &name, MRN: &m, Type: "node", Providers: []string{"Proxmox"}}
	}
	plugin.GetRegistry().Replace(pluginsdk.Meta{ID: "test-not-read"}, &labSource{results: []*plugin.DiscoveryResult{
		{Assets: []asset.Asset{node(pve1), node(pve2)}},
		{Assets: []asset.Asset{node(pve1)}, NotRead: []plugin.NotRead{{Under: pve2, Reason: "The node pve2 at 192.0.2.7 is off."}}},
	}})
	schedule, err := schedules.CreateSchedule(ctx, "lab", "test-not-read", map[string]interface{}{}, "", true, false, false, nil)
	require.NoError(t, err)

	var last *JobRun
	for range 2 {
		run, err := schedules.CreateJobRun(ctx, &schedule.ID, "scheduler")
		require.NoError(t, err)
		require.NoError(t, newWorker(schedules, e.service, nil, plugin.GetRegistry(), false).executeJob(ctx, run))
		last, err = schedules.GetJobRun(ctx, run.ID)
		require.NoError(t, err)
	}

	assert.Equal(t, JobStatusSucceeded, last.Status)
	assert.Equal(t, []string{"The node pve2 at 192.0.2.7 is off. Marmot kept the asset it already had from there."}, last.Warnings)
	assert.True(t, e.has(t, pve2))
	listed, _, err := schedules.ListJobRuns(ctx, &schedule.ID, nil, 10, 0)
	require.NoError(t, err)
	assert.Equal(t, last.Warnings, listed[0].Warnings)
	assert.Empty(t, listed[1].Warnings)

	RedactJobRunConfig(listed[0])
	assert.NotContains(t, listed[0].Warnings[0], "192.0.2.7", "a viewer sees it as they see an error")
}

// tellsOfTheEnd keeps each run as open pages are told of it when it has ended.
type tellsOfTheEnd struct {
	NoopBroadcaster
	runs []*JobRun
}

func (b *tellsOfTheEnd) BroadcastJobRunCompleted(run *JobRun) { b.runs = append(b.runs, run) }

// Whoever waits for a run looks at it as soon as it has ended, and takes one without warnings for one that read everything.
func TestARunNeverEndsBeforeItSaysWhatItCouldNotRead(t *testing.T) {
	all, half := shopResult(true), shopResult(false)
	half.NotRead = []plugin.NotRead{{Type: "Table", Reason: "The login may not list tables."}}
	p := newTesterPipeline(t, "ends-with-warnings", all, half)
	told := &tellsOfTheEnd{}
	p.schedules.SetBroadcaster(told)

	assert.Empty(t, p.run())
	want := p.run()
	require.Len(t, want, 1)
	assert.Contains(t, want[0], "The login may not list tables. Marmot kept the asset it already had from there.")
	require.Len(t, told.runs, 2)
	assert.Equal(t, JobStatusSucceeded, told.runs[1].Status)
	assert.Equal(t, want, told.runs[1].Warnings)
}

func TestAScheduledRunThatFindsNothingSaysWhy(t *testing.T) {
	e := newNotReadEnv(t)
	ctx := context.Background()
	schedules := NewScheduleService(NewSchedulePostgresRepository(e.pool))
	name, m := "pve1", pve1
	node := asset.Asset{Name: &name, MRN: &m, Type: "node", Providers: []string{"Proxmox"}}
	plugin.GetRegistry().Replace(pluginsdk.Meta{ID: "test-nothing"}, &labSource{results: []*plugin.DiscoveryResult{{}, {Assets: []asset.Asset{node}}, {}, {Assets: []asset.Asset{node}}}})
	schedule, err := schedules.CreateSchedule(ctx, "empty lab", "test-nothing", map[string]interface{}{}, "", true, false, false, nil)
	require.NoError(t, err)
	run := func() []string {
		run, err := schedules.CreateJobRun(ctx, &schedule.ID, "scheduler")
		require.NoError(t, err)
		require.NoError(t, newWorker(schedules, e.service, nil, plugin.GetRegistry(), false).executeJob(ctx, run))
		run, err = schedules.GetJobRun(ctx, run.ID)
		require.NoError(t, err)
		assert.Equal(t, JobStatusSucceeded, run.Status, "an empty source is allowed")
		return run.Warnings
	}

	assert.Equal(t, []string{"Marmot found nothing to catalog: check that the pipeline points at the right place and that its login may list what is there, unless the source is empty."}, run())
	assert.Empty(t, run())
	kept := run()
	require.Len(t, kept, 1, "one warning, not two")
	assert.Contains(t, kept[0], "Marmot kept the 1 asset it knew")
	assert.Empty(t, run())
}

// A pipeline that sent no namespaces before has no link that says what is in one. A type it can't read there is kept all the same.
func TestAnUnreadTypeUnderAHolderNoEarlierRunNamed(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	k8s := func(kind, name string) (string, CreateAssetInput) {
		m := "mrn://asset/" + strings.ToLower(kind) + "/kubernetes/" + name
		return m, CreateAssetInput{Name: name, MRN: &m, Type: kind, Providers: []string{"Kubernetes"}}
	}
	prod, cluster := k8s("Cluster", "prod")
	pay, payNamespace := k8s("Namespace", "prod-pay")
	shop, shopNamespace := k8s("Namespace", "prod-shop")
	deployment, api := k8s("Deployment", "prod-pay-api")
	service, front := k8s("Service", "prod-pay-api")
	pod, p1 := k8s("Pod", "prod-pay-p1")
	loose, stays := k8s("Pod", "prod-shop-stays")
	e.harvest(t, harvest{
		assets: []CreateAssetInput{cluster, api, front, p1, stays},
		edges:  []LineageInput{edge("EXPOSES", service, deployment), edge("CONTAINS", deployment, pod)},
	})

	var unread []NotReadInput
	for _, kind := range []string{"Service", "Deployment", "Pod"} {
		for _, under := range []string{pay, shop} {
			unread = append(unread, NotReadInput{Under: under, Type: kind, Reason: "The plugin may not list " + kind + "."})
		}
	}
	e.harvest(t, harvest{
		assets: []CreateAssetInput{cluster, payNamespace, shopNamespace},
		edges:  []LineageInput{edge("CONTAINS", prod, pay), edge("CONTAINS", prod, shop)},
	}, unread...)
	for _, m := range []string{deployment, service, pod, loose} {
		assert.True(t, e.has(t, m), m)
	}
}

// A setting that shows namespaces is turned on in the same run in which some of what is in the namespaces can't be read.
func TestWhatHoldsAnAssetIsNewInThisRun(t *testing.T) {
	t.Parallel()
	flat := things([]string{"cluster/c", "deployment/a", "deployment/b", "pod/a1", "pod/loose"}, [2]string{"cluster/c", "deployment/a"}, [2]string{"deployment/a", "pod/a1"})
	namespaces := func() sent {
		return things([]string{"cluster/c", "namespace/x", "namespace/y"}, [2]string{"cluster/c", "namespace/x"}, [2]string{"cluster/c", "namespace/y"})
	}
	contents := []string{"deployment/a", "deployment/b", "pod/a1", "pod/loose"}
	part := func(under, kind string) NotReadInput {
		return NotReadInput{Under: at(under), Type: kind, Reason: "It can't be read."}
	}
	for name, unread := range map[string][]NotReadInput{
		"types":           {part("namespace/x", "deployment"), part("namespace/x", "pod"), part("namespace/y", "deployment"), part("namespace/y", "pod")},
		"all of one":      {part("namespace/x", "")},
		"all of each":     {part("namespace/x", ""), part("namespace/y", "")},
		"types of only x": {part("namespace/x", "deployment"), part("namespace/x", "pod")},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTrial(t)
			e.ok(t, flat)
			for run := range 3 {
				r := e.ok(t, namespaces(), unread...)
				assert.Empty(t, r.StaleEntitiesRemoved, "unread run %d", run+1)
				for _, m := range contents {
					assert.True(t, e.has(t, at(m)), "%s in unread run %d", m, run+1)
				}
			}
			left := namespaces()
			left.assets = append(left.assets, lab("deployment", "b"), lab("pod", "loose"))
			r := e.ok(t, left)
			assert.ElementsMatch(t, []string{at("deployment/a"), at("pod/a1")}, r.StaleEntitiesRemoved, "everything was read")
			r = e.ok(t, namespaces())
			assert.ElementsMatch(t, []string{at("deployment/b"), at("pod/loose")}, r.StaleEntitiesRemoved, "the last of each type")
		})
	}
}

// The setting is turned on while a node is off and not listed, and the next run lists it.
func TestAHolderThatIsNewAndNotListedYet(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"node/c", "vm/1", "vm/2"}))
	e.ok(t, things([]string{"vm/1", "host/a"}, [2]string{"host/a", "vm/1"}), NotReadInput{Under: at("host/b"), Reason: "b is off."})
	for range 2 {
		e.ok(t, things([]string{"vm/1", "host/a", "host/b"}, [2]string{"host/a", "vm/1"}), NotReadInput{Under: at("host/b"), Reason: "b is off."})
		assert.True(t, e.has(t, at("vm/2")))
	}
	e.ok(t, things([]string{"vm/1", "host/a", "host/b"}, [2]string{"host/a", "vm/1"}))
	assert.False(t, e.has(t, at("vm/2")))
}

// Once Marmot has recorded which namespace holds an asset, another namespace that can't be read does not keep it.
func TestAnAssetKnownToBeElsewhereIsNotKept(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"namespace/x", "namespace/y", "pod/x1", "pod/y1"}, [2]string{"namespace/x", "pod/x1"}, [2]string{"namespace/y", "pod/y1"}))
	r := e.ok(t, things([]string{"namespace/x", "namespace/y"}), NotReadInput{Under: at("namespace/y"), Type: "pod", Reason: "The pods of y can't be read."})
	assert.Equal(t, []string{at("pod/x1")}, r.StaleEntitiesRemoved)
	assert.Equal(t, []string{"The pods of y can't be read. Marmot kept the asset it already had from there."}, r.Warnings)
}

// A person deleted the guest, and then the guests of two nodes can't be read. Its disk may be on either.
func TestAnUnreadTypeUnderAHolderKeepsWhatADeletedAssetHeld(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"cluster/c", "vm/1", "disk/1"}, [2]string{"vm/1", "disk/1"}))
	require.NoError(t, e.assets.Delete(context.Background(), mustID(t, e.assets, at("vm/1"))))
	e.ok(t, things([]string{"cluster/c"}), NotReadInput{Under: at("node/a"), Reason: "The node a is off."})
	e.ok(t, things([]string{"cluster/c"}), NotReadInput{Under: at("node/a"), Type: "vm", Reason: "The guests of a can't be read."})
	assert.True(t, e.has(t, at("disk/1")))
	e.ok(t, things([]string{"cluster/c"}))
	assert.False(t, e.has(t, at("disk/1")))
}

// A node that joins while it is off may hold anything but what was on a node the run read.
func TestANewNodeThatIsOffKeepsWhatWasOnNoNodeThatWasRead(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"cluster/c", "node/a", "node/b", "vm/1", "vm/2", "pool/p"}, [2]string{"node/a", "vm/1"}, [2]string{"node/b", "vm/2"}, [2]string{"cluster/c", "pool/p"}))
	now := func() sent { return things([]string{"cluster/c", "node/a", "node/c"}) }
	r := e.ok(t, now(), NotReadInput{Under: at("node/c"), Reason: "The node c is off."})
	assert.Equal(t, []string{at("vm/1")}, r.StaleEntitiesRemoved)
	assert.Equal(t, []string{"The node c is off. Marmot kept 3 assets that may belong to it."}, r.Warnings)
	r = e.ok(t, now())
	assert.ElementsMatch(t, []string{at("node/b"), at("vm/2"), at("pool/p")}, r.StaleEntitiesRemoved, "everything was read")
}

// Marmot never learned which namespace holds pod y1. Keeping it for the whole of x in one run does not tell that it is in x.
func TestAnAssetKeptAsAGuessIsNotTakenForPlaced(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"cluster/c", "pod/x1", "pod/y1"}))
	noPodsOfY := NotReadInput{Under: at("namespace/y"), Type: "pod", Reason: "The pods of y can't be read."}
	e.ok(t, things([]string{"cluster/c", "namespace/y"}, [2]string{"cluster/c", "namespace/y"}), NotReadInput{Under: at("namespace/x"), Reason: "x can't be read."}, noPodsOfY)
	assert.True(t, e.has(t, at("pod/y1")), "both were unread")
	e.ok(t, things([]string{"cluster/c", "namespace/x", "namespace/y", "pod/x1"}, [2]string{"cluster/c", "namespace/x"}, [2]string{"cluster/c", "namespace/y"}, [2]string{"namespace/x", "pod/x1"}), noPodsOfY)
	assert.True(t, e.has(t, at("pod/y1")), "the pods of y have been unread ever since")
}

// The pods of x can't be read in the run that first shows namespaces, and x itself can't be read in the next.
func TestAnAssetKeptAsAGuessStaysWhenItsHolderIsUnreadNext(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"cluster/c", "pod/x1"}))
	e.ok(t, things([]string{"cluster/c", "namespace/x", "namespace/y"}, [2]string{"cluster/c", "namespace/x"}, [2]string{"cluster/c", "namespace/y"}),
		NotReadInput{Under: at("namespace/x"), Type: "pod", Reason: "The pods of x can't be read."})
	assert.True(t, e.has(t, at("pod/x1")))
	e.ok(t, things([]string{"cluster/c", "namespace/y"}, [2]string{"cluster/c", "namespace/y"}), NotReadInput{Under: at("namespace/x"), Reason: "x can't be read."})
	assert.True(t, e.has(t, at("pod/x1")), "no run could read it since")
}

// Namespaces are hidden for one run in which deployments can't be read. The deployment of x keeps its place and pod x1 is sent without one. When namespaces are shown again x itself can't be read.
func TestAnAssetSentWithoutItsHolderStaysWhenThatIsUnreadNext(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"cluster/c", "namespace/x", "namespace/y", "deployment/x", "pod/x1"},
		[2]string{"cluster/c", "namespace/x"}, [2]string{"cluster/c", "namespace/y"}, [2]string{"namespace/x", "deployment/x"}, [2]string{"namespace/x", "pod/x1"}))
	e.ok(t, things([]string{"cluster/c", "pod/x1"}), NotReadInput{Type: "deployment", Reason: "Deployments can't be read."})
	e.ok(t, things([]string{"cluster/c", "namespace/y"}, [2]string{"cluster/c", "namespace/y"}), NotReadInput{Under: at("namespace/x"), Reason: "x can't be read."})
	assert.True(t, e.has(t, at("deployment/x")))
	assert.True(t, e.has(t, at("pod/x1")), "x could not be read")
}

// A login that was never let into a kind of asset would otherwise bring the same warning on every run.
func TestAKindThePipelineNeverHadBringsNoWarning(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	e.harvest(t, homelab())
	pools := NotReadInput{Type: "pool", Reason: "The pools could not be listed."}
	guests := NotReadInput{Under: pve1, Type: "pool", Reason: "The pools of some nodes could not be listed."}
	r := e.harvest(t, homelab(), pools, guests)
	assert.Empty(t, r.Warnings)

	full := homelab()
	full.assets = append(full.assets, lab("pool", "a"))
	e.harvest(t, full)
	r = e.harvest(t, homelab(), pools)
	require.Len(t, r.Warnings, 1)
	assert.Contains(t, r.Warnings[0], "The pools could not be listed. Marmot kept the asset it already had from there. If they are gone from the source, remove them")
	assert.True(t, e.has(t, labMRN("pool", "a")))
}

// A run names what only some people may see from now on, so that it goes with what only it held, whatever is unread.
func TestWhatARunNamesAsClosedGoesWhateverIsUnread(t *testing.T) {
	t.Parallel()
	closed := labMRN("vm", "101")
	for _, part := range []NotReadInput{
		{Type: "disk", Reason: "The disks could not be listed."},
		{Type: "vm", Reason: "The guests could not be listed."},
		{Under: pve2, Type: "disk", Reason: "The disks of pve2 could not be listed."},
		{Under: labMRN("folder", "other"), Reason: "A folder could not be listed."},
	} {
		e := newNotReadEnv(t)
		e.harvest(t, homelab())
		h := pve1Only()
		h.assets = append(h.assets, lab("node", "pve2"), CreateAssetInput{MRN: &closed, Type: "vm", Providers: []string{"Proxmox"}, AttachOnly: true})
		r := e.harvest(t, h, part)
		assert.ElementsMatch(t, []string{vm101, disk}, r.StaleEntitiesRemoved, part.Reason)
	}
}

// What a container held is kept when a plugin that does not say it reads in full finds the container empty, but not when it names it as closed.
func TestWhatARunNamesAsClosedIsNotTakenForEmpty(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	e.harvest(t, homelab())
	h := pve1Only()
	h.assets = append(h.assets, CreateAssetInput{MRN: &pve2, Type: "node", Providers: []string{"Proxmox"}, AttachOnly: true})
	run, err := e.service.StartRunAs(t.Context(), e.pipeline, "proxmox", "tester", e.owner, plugin.RawPluginConfig{})
	require.NoError(t, err)
	r, err := e.service.ProcessEntities(t.Context(), run.RunID, h.assets, h.edges, nil, nil, nil, e.pipeline, "proxmox", NotReadInput{Type: "disk", Reason: "The disks could not be listed."})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{pve2, vm101, disk}, r.StaleEntitiesRemoved)
}

// A folder that holds folders is named with their type, and what was in a folder the run sent has been read all the same.
func TestWhatWasInAnAssetTheRunSentWasRead(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	top, open, other := labMRN("folder", "top"), labMRN("folder", "open"), labMRN("folder", "other")
	doc, kept := labMRN("doc", "secret"), labMRN("doc", "kept")
	h := harvest{
		assets: []CreateAssetInput{lab("folder", "top"), lab("folder", "open"), lab("folder", "other"), lab("doc", "secret"), lab("doc", "kept")},
		edges:  []LineageInput{edge("CONTAINS", top, open), edge("CONTAINS", top, other), edge("CONTAINS", open, doc), edge("CONTAINS", other, kept)},
	}
	e.harvest(t, h)
	r := e.harvest(t, harvest{assets: h.assets[:2], edges: h.edges[:1]}, NotReadInput{Under: top, Type: "folder", Reason: "The folders of some folders could not be listed."})
	assert.Equal(t, []string{doc}, r.StaleEntitiesRemoved)
	assert.True(t, e.has(t, other))
	assert.True(t, e.has(t, kept))
}

// A run finds a view but not in time what its SQL reads, so it sends the view, names it and leaves its links out.
func TestAnAssetTheRunSentKeepsItsLinksWhenItIsNamedItself(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	orders, slow, quick := labMRN("table", "orders"), labMRN("view", "slow"), labMRN("view", "quick")
	h := harvest{
		assets: []CreateAssetInput{lab("table", "orders"), lab("view", "slow"), lab("view", "quick")},
		edges:  []LineageInput{edge("DEPENDS_ON", orders, slow), edge("DEPENDS_ON", orders, quick)},
	}
	links := func(m string) int {
		var n int
		require.NoError(t, e.pool.QueryRow(t.Context(), `SELECT count(*) FROM lineage_edges WHERE target_mrn = $1`, m).Scan(&n))
		return n
	}
	e.harvest(t, h)
	for range 2 {
		r := e.harvest(t, harvest{assets: h.assets}, NotReadInput{Under: slow, Reason: "The SQL of the view slow took too long to read."})
		assert.Equal(t, []string{"The SQL of the view slow took too long to read."}, r.Warnings)
		assert.Equal(t, 1, links(slow))
		assert.Zero(t, links(quick), "its SQL was read and names no table any more")
	}
	e.harvest(t, harvest{assets: h.assets})
	assert.Zero(t, links(slow), "the run that reads it decides")
}

// A login may never have been let read what gives the links, and then there is nothing to tell of on every run.
func TestAPartCanBeTheLinksOfOneTypeIntoAnAsset(t *testing.T) {
	t.Parallel()
	const reason = "The SQL of 1 view can't be read with this login."
	orders, slow, report := labMRN("table", "orders"), labMRN("view", "slow"), labMRN("view", "report")
	h := harvest{assets: []CreateAssetInput{lab("table", "orders"), lab("table", "stock"), lab("view", "slow"), lab("view", "report")}}
	part := NotReadInput{Under: slow, Type: "DEPENDS_ON", Reason: reason}
	e := newNotReadEnv(t)
	links := func() []string {
		rows, err := e.pool.Query(t.Context(), `SELECT type || ' ' || source_mrn || ' ' || target_mrn FROM lineage_edges ORDER BY 1`)
		require.NoError(t, err)
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		return found
	}
	assert.Empty(t, e.harvest(t, h, part).Warnings, "it never had links")
	assert.Empty(t, e.harvest(t, h, part).Warnings)

	e.harvest(t, harvest{assets: h.assets, edges: []LineageInput{edge("DEPENDS_ON", orders, slow), edge("FEEDS", labMRN("table", "stock"), slow), edge("DEPENDS_ON", slow, report)}})
	require.Len(t, links(), 3)
	for range 2 {
		assert.Equal(t, []string{reason}, e.harvest(t, h, part).Warnings)
		assert.Equal(t, []string{"DEPENDS_ON " + orders + " " + slow}, links(), "the other links were read and are gone")
	}
	assert.Empty(t, e.harvest(t, harvest{assets: h.assets, edges: []LineageInput{edge("DEPENDS_ON", orders, slow)}}, part).Warnings, "the run sent it itself")
	assert.Empty(t, e.harvest(t, h).Warnings)
	assert.Empty(t, links(), "the run that reads it decides")
}

// closedAsset is how a run names something it leaves out because it is closed now.
func closedAsset(kind, m string) CreateAssetInput {
	return CreateAssetInput{MRN: &m, Type: kind, Providers: []string{"Proxmox"}, AttachOnly: true}
}

// Two pipelines read the same source, so each lets go of its own share. What another source describes stays.
func TestWhatARunNamesAsClosedGoesThoughAnotherPipelineHasIt(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	run := func(pipeline string, h harvest) *ProcessAssetsResponse {
		e.pipeline = pipeline
		return e.harvest(t, h)
	}
	run("lab", homelab())
	run("lab two", homelab())
	run("inventory", harvest{assets: []CreateAssetInput{lab("disk", "101-0")}})
	after := harvest{assets: append(pve1Only().assets, lab("node", "pve2"), closedAsset("vm", vm101)), edges: pve1Only().edges}
	for _, pipeline := range []string{"lab", "lab two"} {
		r := run(pipeline, after)
		assert.NotEmpty(t, slices.Concat(r.StaleEntitiesRemoved, r.StaleContributionsWithdrawn), pipeline)
	}
	assert.False(t, e.has(t, vm101))
	assert.True(t, e.has(t, disk), "the inventory describes the disk itself")
	assert.True(t, e.has(t, vm20))

	// A narrower pipeline that never had it names it too, and does not become one of its sources.
	run("lab", homelab())
	run("lab narrow", pve1Only())
	narrow := pve1Only()
	narrow.assets = append(narrow.assets, closedAsset("node", pve2))
	for range 2 {
		r := run("lab narrow", narrow)
		assert.Empty(t, r.Warnings)
		assert.Empty(t, slices.Concat(r.StaleEntitiesRemoved, r.StaleContributionsWithdrawn))
	}
	contribs, err := e.assets.Contributions(t.Context(), e.byMRN(t, pve2).ID)
	require.NoError(t, err)
	require.NotEmpty(t, contribs)
	for _, c := range contribs {
		assert.NotContains(t, c.Writer, "narrow")
	}
	assert.True(t, e.has(t, vm101))
}

// What is open in something closed is named as unread, and stays with what is in it.
func TestWhatIsUnreadInSomethingClosedStays(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	h := homelab()
	h.assets, h.edges = append(h.assets, lab("vm", "102")), append(h.edges, edge("CONTAINS", pve2, labMRN("vm", "102")))
	e.harvest(t, h)
	after := pve1Only()
	after.assets = append(after.assets, closedAsset("node", pve2))
	r := e.harvest(t, after, NotReadInput{Under: vm101, Reason: "The limit was reached."})
	assert.ElementsMatch(t, []string{pve2, labMRN("vm", "102")}, r.StaleEntitiesRemoved)
	assert.True(t, e.has(t, vm101))
	assert.True(t, e.has(t, disk))
}

// When everything is closed at once a run names it all and sends nothing else. An empty run, as a login that lost its rights gives, still removes nothing.
func TestWhenEverythingIsClosedAtOnce(t *testing.T) {
	t.Parallel()
	all := []string{pve1, pve2, vm20, vm101, nas, disk}
	for name, full := range map[string]bool{"read in full": true, "not known to be": false} {
		t.Run(name, func(t *testing.T) {
			e := newNotReadEnv(t)
			process := func(assets ...CreateAssetInput) *ProcessAssetsResponse {
				ctx := t.Context()
				if full {
					ctx = ReadInFull(ctx)
				}
				run, err := e.service.StartRunAs(ctx, e.pipeline, "proxmox", "tester", e.owner, plugin.RawPluginConfig{})
				require.NoError(t, err)
				r, err := e.service.ProcessEntities(ctx, run.RunID, assets, nil, nil, nil, nil, e.pipeline, "proxmox")
				require.NoError(t, err)
				require.NoError(t, e.service.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
				return r
			}
			e.harvest(t, homelab())
			assert.Empty(t, process().StaleEntitiesRemoved)
			for _, m := range all {
				require.True(t, e.has(t, m), m)
			}
			r := process(closedAsset("node", pve2))
			assert.ElementsMatch(t, []string{pve2, vm101, disk}, r.StaleEntitiesRemoved, "the rest was not named")
			process(closedAsset("node", pve1), closedAsset("node", pve2))
			for _, m := range all {
				assert.False(t, e.has(t, m), m)
			}
		})
	}
}

// A login may be left with something closed and nothing else. What the closed thing had goes, though another pipeline still holds the asset, and the rest keeps its links and documents.
func TestARunThatOnlyNamesWhatIsClosedKeepsTheRest(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	process := func(pipeline string, assets []CreateAssetInput, edges []LineageInput, docs ...DocumentationInput) *ProcessAssetsResponse {
		ctx := ReadInFull(t.Context())
		run, err := e.service.StartRunAs(ctx, pipeline, "proxmox", "tester", "schedule:1", plugin.RawPluginConfig{})
		require.NoError(t, err)
		r, err := e.service.ProcessEntities(ctx, run.RunID, assets, edges, docs, nil, nil, pipeline, "proxmox")
		require.NoError(t, err)
		require.NoError(t, e.service.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
		return r
	}
	h := homelab()
	process("inventory", h.assets, nil)
	process("lab", h.assets, h.edges, DocumentationInput{AssetMRN: vm20, Content: "Open.", Type: "markdown"}, DocumentationInput{AssetMRN: vm101, Content: "Closed.", Type: "markdown"})
	documented := func() []string {
		rows, err := e.pool.Query(t.Context(), `SELECT mrn FROM documentation ORDER BY mrn`)
		require.NoError(t, err)
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		return out
	}
	require.Equal(t, []string{vm101, vm20}, documented())

	for range 2 {
		r := process("lab", []CreateAssetInput{closedAsset("node", pve2)}, nil)
		require.Len(t, r.Warnings, 1)
		assert.Contains(t, r.Warnings[0], "kept the 3 assets it knew")
		assert.Equal(t, []string{vm20}, documented())
	}
	r := process("lab", h.assets, h.edges)
	for _, a := range r.Assets {
		if a.MRN == vm20 || a.MRN == pve1 || a.MRN == nas {
			assert.Equal(t, StatusUnchanged, a.Status, a.MRN)
		}
	}
}

// Plugins that attach details to the containers of others say nothing of what is in one they skip.
func TestWhatASkippedContainerWithDetailsHeldIsKept(t *testing.T) {
	t.Parallel()
	for name, parts := range map[string][]NotReadInput{"found empty": nil, "unread": {{Type: "vm", Reason: "The guests could not be listed."}}} {
		t.Run(name, func(t *testing.T) {
			e := newNotReadEnv(t)
			e.harvest(t, homelab())
			h := pve1Only()
			node := lab("node", "pve2")
			node.AttachOnly = true
			h.assets = append(h.assets, node)
			run, err := e.service.StartRunAs(t.Context(), e.pipeline, "proxmox", "tester", e.owner, plugin.RawPluginConfig{})
			require.NoError(t, err)
			r, err := e.service.ProcessEntities(t.Context(), run.RunID, h.assets, h.edges, nil, nil, nil, e.pipeline, "proxmox", parts...)
			require.NoError(t, err)
			assert.NotContains(t, r.StaleEntitiesRemoved, vm101)
			assert.True(t, e.has(t, vm101))
			assert.True(t, e.has(t, disk))
		})
	}
}

// The Markdown plugin sends entries with nothing around them, and names an unread file under every kind it could be.
func TestUnread_AnEntryWhoseFileCannotBeReadStaysAndADeletedOneGoesOnceAllIsRead(t *testing.T) {
	e := newTrial(t)
	e.ok(t, things([]string{"fact/kept", "runbook/locked", "policy/deleted"}))
	const reason = "The file locked.md could not be read: permission denied."
	r := e.ok(t, things([]string{"fact/kept"}), NotReadInput{Under: at("fact/locked"), Reason: reason}, NotReadInput{Under: at("runbook/locked"), Reason: reason})
	assert.True(t, e.has(t, at("runbook/locked")))
	require.Len(t, r.Warnings, 1)
	assert.Contains(t, r.Warnings[0], reason)

	e.ok(t, things([]string{"fact/kept", "runbook/locked"}))
	assert.True(t, e.has(t, at("runbook/locked")))
	assert.False(t, e.has(t, at("policy/deleted")))
}
