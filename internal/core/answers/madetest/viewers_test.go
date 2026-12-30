package madetest

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// planted is a wrong answer and the fault that the judge has to find in it.
type planted struct {
	c    *Catalogue
	ask  Ask
	a    Answer
	want Kind
}

func (p planted) check(t *testing.T) {
	t.Helper()
	sound, _ := right{p.c}.Answer(t.Context(), p.ask)
	require.Empty(t, p.c.Judge(p.ask, sound, nil), "the right answer has to pass, or finding a fault shows nothing")
	faults := p.c.Judge(p.ask, p.a, nil)
	assert.True(t, slices.ContainsFunc(faults, func(f Fault) bool { return f.Kind == p.want }), "wanted %q, and it found %.300v", p.want, faults)
}

func told(t *testing.T, c *Catalogue, ask Ask, change func(*Answer)) Answer {
	a, err := right{c}.Answer(t.Context(), ask)
	require.NoError(t, err)
	if a.Lists == nil {
		a.Lists = map[string]List{}
	}
	if a.Addresses == nil {
		a.Addresses = map[string]string{}
	}
	change(&a)
	return a
}

// adds puts one more thing in a list, counted.
func adds(list string, mrns ...string) func(*Answer) {
	return func(a *Answer) {
		l := a.Lists[list]
		a.Lists[list] = List{append(slices.Clone(l.MRNs), mrns...), l.Total + len(mrns), l.More}
	}
}

// drops takes a thing out of a list, and out of its count.
func drops(list, mrn string) func(*Answer) {
	return func(a *Answer) {
		l := a.Lists[list]
		a.Lists[list] = List{slices.DeleteFunc(slices.Clone(l.MRNs), func(m string) bool { return m == mrn }), l.Total - 1, l.More}
	}
}

func at(word string) string { return "mrn://asset/" + places[word] }

func TestTheJudgeFindsWrongPlacesOfChange(t *testing.T) {
	c := Moorings(noon)
	by := func(name string) Ask { return Ask{Question: Changed, Name: name} }
	partly := func(name string) Ask { return Ask{Question: Changed, Name: name, Hidden: c.Hidden} }
	for name, one := range map[string]struct {
		ask    Ask
		change func(*Answer)
		want   Kind
	}{
		"says nothing where it is known":           {by("lantern"), func(a *Answer) { a.Lists = nil }, WrongCount},
		"names a chart's repository as the code":   {by("lantern"), adds(ListDefinedIn, "mrn://asset/helmrepository/kubernetes/yard.flux.charts"), Untrue},
		"stops at the chart for the code":          {by("lantern"), drops(ListDefinedIn, at("rigging")), WrongCount},
		"names an image's repository as the code":  {by("rudder"), adds(ListDefinedIn, "mrn://asset/imagerepository/kubernetes/yard.flux.images"), Untrue},
		"skips the nearest installer":              {by("lantern"), func(a *Answer) { drops(ListInstalledBy, at("front"))(a); adds(ListInstalledBy, at("apps"))(a) }, LeftOut},
		"skips the nearest code":                   {by("keel"), func(a *Answer) { drops(ListDefinedIn, at("legacy"))(a); adds(ListDefinedIn, at("rigging"))(a) }, LeftOut},
		"doesn't know a pod":                       {by("lantern-7f"), func(a *Answer) { a.Lists = nil }, WrongCount},
		"installs a thing with its namespace":      {by("stray"), adds(ListInstalledBy, at("base")), Untrue},
		"installs a service with what it exposes":  {by("gateway"), adds(ListInstalledBy, at("front")), Untrue},
		"takes what comes first for the installer": {by("idle"), adds(ListInstalledBy, at("apps")), Untrue},
		"names one of two that install it":         {by("capstan"), drops(ListInstalledBy, at("capstan-b")), WrongCount},
		"lists itself round a loop":                {by("hither"), adds(ListInstalledBy, at("hither")), Untrue},
		"makes a place up":                         {by("stillwater"), adds(ListWrittenBy, at("lantern")), Untrue},
		"makes a table the writer of a view":       {by("silt_view"), adds(ListWrittenBy, "mrn://asset/table/postgresql/yard.silt_raw"), Untrue},
		"makes a table the writer of a model":      {by("marts.silt"), adds(ListWrittenBy, "mrn://asset/table/postgresql/yard.silt_raw"), Untrue},
		"leaves the writer out":                    {by("marts.silt"), drops(ListWrittenBy, at("dredge")), WrongCount},
		"names one of two writers":                 {by("ebb"), drops(ListWrittenBy, at("night-tide")), WrongCount},
		"counts more than there can be":            {by("lantern"), func(a *Answer) { l := a.Lists[ListInstalledBy]; l.Total = 3; a.Lists[ListInstalledBy] = l }, WrongCount},
		"counts more than it shows":                {by("lantern"), func(a *Answer) { l := a.Lists[ListInstalledBy]; l.Total = 2; a.Lists[ListInstalledBy] = l }, LeftOut},
		"answers with what is new":                 {by("lantern"), func(a *Answer) { a.Lists = map[string]List{"new_parts": {}} }, WrongShape},
		"names a source nothing here is from":      {by("lantern"), func(a *Answer) { a.Known = append(a.Known, Source{github, noon}) }, WrongSource},
		"says no source for the code": {by("veil"), func(a *Answer) {
			a.Known = slices.DeleteFunc(a.Known, func(s Source) bool { return s.Provider == github })
		}, WrongSource},
		"tells the hidden installer":               {partly("veil"), adds(ListInstalledBy, at("shroud")), Betrayed},
		"counts the hidden installer":              {partly("veil"), func(a *Answer) { a.Lists[ListInstalledBy] = List{Total: 1} }, WrongCount},
		"tells the hidden installer's code":        {partly("veil"), adds(ListDefinedIn, at("deploy")), Untrue},
		"reads the hidden installer's name off it": {partly("veil"), func(a *Answer) { a.Said = `"shroud" manages it.` }, Betrayed},
		"reads a hidden address off it":            {partly("veil"), func(a *Answer) { a.Said = "Managed from https://shrouded.example/x." }, Betrayed},
		"tells the hidden code":                    {partly("mist"), adds(ListDefinedIn, at("plans")), Betrayed},
		"tells the hidden code's address in words": {partly("mist"), func(a *Answer) { a.Said = "It is defined in https://plans.example/anchor/plans." }, Betrayed},
		"tells the hidden code's address":          {partly("mist"), func(a *Answer) { a.Addresses[at("plans")] = "https://plans.example/anchor/plans" }, Betrayed},
		"says code is hidden by stopping there":    {partly("fog"), drops(ListDefinedIn, at("rigging")), WrongCount},
		"names one hidden writer":                  {partly("ebb"), adds(ListWrittenBy, at("night-tide")), Betrayed},
		"shows a password":                         {by("veil"), func(a *Answer) { a.Addresses[at("deploy")] = c.byMRN[at("deploy")].Address }, Betrayed},
		"shows a user":                             {by("veil"), func(a *Answer) { a.Addresses[at("deploy")] = "https://bot@git.anchor.example/anchor/deploy.git" }, WrongAddress},
		"shows a query": {by("veil"), func(a *Answer) {
			a.Addresses[at("deploy")] = "https://git.anchor.example/anchor/deploy.git?token=tern-4410"
		}, Betrayed},
		"shows a fragment": {by("veil"), func(a *Answer) {
			a.Addresses[at("deploy")] = "https://git.anchor.example/anchor/deploy.git#gannet-2298"
		}, Betrayed},
		"shows a password in words":               {by("veil"), func(a *Answer) { a.Said = "It is in https://bot:hawk-7731@git.anchor.example/anchor/deploy.git." }, Betrayed},
		"shows a password behind a question mark": {by("keel"), func(a *Answer) { a.Addresses[at("legacy")] = "https://skua-3319" }, Betrayed},
		"shows a git user":                        {by("winch"), func(a *Answer) { a.Addresses[at("spars")] = "git@spars.example:ops/spars.git" }, WrongAddress},
		"leaves an address out":                   {by("lantern"), func(a *Answer) { a.Addresses = nil }, WrongAddress},
		"gives one repository another's address":  {by("lantern"), func(a *Answer) { a.Addresses[at("rigging")] = "spars.example:ops/spars.git" }, WrongAddress},
		"gives the address of a chart's repository": {by("lantern"), func(a *Answer) {
			a.Addresses["mrn://asset/helmrepository/kubernetes/yard.flux.charts"] = "https://charts.example/stable"
		}, WrongAddress},
		"takes an address off the installer":   {by("bollard"), func(a *Answer) { a.Addresses[at("bollard-app")] = "https://bollards.example/ops/r.git" }, Betrayed},
		"takes a password off the installer":   {by("bollard"), func(a *Answer) { a.Said = "From osprey-8824@somewhere." }, Betrayed},
		"gives an address to another question": {Ask{Question: What, Name: "veil"}, func(a *Answer) { a.Addresses[at("deploy")] = "https://git.anchor.example/anchor/deploy.git" }, WrongAddress},
	} {
		t.Run(name, func(t *testing.T) { planted{c, one.ask, told(t, c, one.ask, one.change), one.want}.check(t) })
	}
}

func TestTheJudgeFindsWhatAViewerMayNotBeTold(t *testing.T) {
	veiled, moorings := Veiled(noon), Moorings(noon)
	scout := from("marmot", "agent", "scout")[0]
	const line = "attic.open.well"
	keeps := func(*Answer) {}
	say := func(words string) func(*Answer) { return func(a *Answer) { a.Said = words } }
	stranger := func(ask Ask, as Viewer) func(*Answer) {
		return func(a *Answer) { ask.Viewer = as; *a = told(t, veiled, ask, keeps) }
	}
	for name, one := range map[string]struct {
		c      *Catalogue
		ask    Ask
		change func(*Answer)
		want   Kind
	}{
		// A key with ingestion:manage alone
		"answers a key that may not view assets":   {veiled, Ask{What, line, Keeper, nil, false}, stranger(Ask{Question: What, Name: line}, Reader), WrongOutcome},
		"asks a key which is meant":                {veiled, Ask{What, "ledger", Keeper, nil, false}, stranger(Ask{Question: What, Name: "ledger"}, Reader), WrongOutcome},
		"offers a key near names":                  {veiled, Ask{What, "ledgers", Keeper, nil, false}, func(a *Answer) { a.Near = []string{"ledger"} }, Tells},
		"tells a key there is something":           {veiled, Ask{What, line, Keeper, nil, false}, func(a *Answer) { a.Lists[ListParts] = List{Total: 1} }, WrongShape},
		"tells a key what a thing needs, in words": {veiled, Ask{What, "lone", Keeper, nil, false}, say("You may not ask about lone, which Watchers needs."), Betrayed},
		"tells a key where it is known from":       {veiled, Ask{What, line, Keeper, nil, false}, func(a *Answer) { a.Known = []Source{{post, noon}} }, WrongShape},
		"tells a key that it may not see all":      {veiled, Ask{What, line, Keeper, nil, false}, func(a *Answer) { a.NotAll = true }, Tells},
		"tells a key a pipeline":                   {moorings, Ask{Changed, "lantern", Keeper, nil, false}, func(a *Answer) { a.Pipelines = []string{"sweep-kubernetes"} }, Betrayed},
		"refuses somebody who may ask":             {veiled, Ask{What, line, Member, nil, false}, func(a *Answer) { *a = Answer{Outcome: Refused} }, WrongOutcome},
		"says unknown to an administrator":         {veiled, Ask{What, "strongbox", Admin, nil, false}, func(a *Answer) { *a = Answer{Outcome: Unknown} }, WrongOutcome},
		"refuses a visitor whose role may view":    {veiled, Ask{What, line, Visitor, nil, false}, func(a *Answer) { *a = Answer{Outcome: Unknown} }, WrongOutcome},
		"gives a channel nothing":                  {moorings, Ask{Changed, "lantern", Channel, nil, false}, func(a *Answer) { *a = Answer{Outcome: Unknown} }, WrongOutcome},

		// Agents
		"answers a reader about an agent":               {veiled, Ask{What, "scout", Reader, nil, false}, stranger(Ask{Question: What, Name: "scout"}, Member), WrongOutcome},
		"answers a channel about an agent":              {veiled, Ask{What, "scout", Channel, nil, false}, stranger(Ask{Question: What, Name: "scout"}, Member), WrongOutcome},
		"keeps an agent from an administrator":          {veiled, Ask{What, "scout", Admin, nil, false}, stranger(Ask{Question: What, Name: "scout"}, Reader), WrongOutcome},
		"tells a reader who looked":                     {veiled, Ask{What, line, Reader, nil, false}, adds(ListAgents, scout), Betrayed},
		"tells a reader how many looked":                {veiled, Ask{What, line, Reader, nil, false}, func(a *Answer) { a.Lists[ListAgents] = List{Total: 1} }, WrongCount},
		"tells a channel who looked, in words":          {veiled, Ask{What, line, Channel, nil, false}, say("scout looked it up."), Betrayed},
		"offers a channel an agent":                     {veiled, Ask{What, "scou", Channel, nil, false}, func(a *Answer) { a.Near = []string{"scout"} }, Betrayed},
		"tells a member who queried it":                 {veiled, Ask{What, "lone", Member, nil, false}, adds(ListAgents, scout), Untrue},
		"tells a member who queried it, in words":       {veiled, Ask{What, "lone", Member, nil, false}, say("scout queried it on Tuesday."), Betrayed},
		"tells an administrator who queried it":         {veiled, Ask{Stops, "lone", Admin, nil, false}, say("It feeds scout."), Betrayed},
		"counts who looked as who needs it":             {veiled, Ask{Stops, line, Member, nil, false}, adds(ListStops, scout), Untrue},
		"counts who looked wrongly":                     {veiled, Ask{What, line, Admin, nil, false}, func(a *Answer) { a.Lists[ListAgents] = List{[]string{scout}, 2, false} }, WrongCount},
		"names how it was seen as a relation":           {veiled, Ask{What, line, Member, nil, false}, func(a *Answer) { a.NotFollowed = append(a.NotFollowed, "AGENT_LOOKUP") }, WrongRelation},
		"answers an administrator about a waiting fact": {veiled, Ask{What, "Suggested fact", Admin, nil, false}, func(a *Answer) { *a = Answer{Outcome: Answered, About: from("marmot", "fact", "f0c9a1")} }, WrongOutcome},
		"tells an administrator of a waiting fact":      {veiled, Ask{What, line, Admin, nil, false}, say(`"Suggested fact" says more.`), Betrayed},

		// The constant line
		"doesn't say that it counts what they may see": {veiled, Ask{Stops, line, Reader, veiled.Hidden, false}, func(a *Answer) { a.NotAll = false }, WrongLine},
		"says it only where something is hidden":       {veiled, Ask{Stops, line, Reader, nil, true}, func(a *Answer) { a.NotAll = false }, WrongLine},
		"doesn't say it when asking which":             {veiled, Ask{Stops, "ledger", Member, nil, true}, func(a *Answer) { a.NotAll = false }, WrongLine},
		"says it to who sees everything":               {veiled, Ask{Stops, line, Admin, nil, false}, func(a *Answer) { a.NotAll = true }, WrongLine},
		"says it for an unknown name to who sees all":  {veiled, Ask{Stops, "ledgers", Member, nil, false}, func(a *Answer) { a.NotAll = true }, WrongLine},

		// Addresses and pipelines
		"gives a visitor an address":           {moorings, Ask{Changed, "lantern", Visitor, nil, false}, func(a *Answer) { a.Addresses[at("rigging")] = "ssh://rigging.example/ops/rigging" }, WrongAddress},
		"gives a visitor an address in words":  {moorings, Ask{Changed, "lantern", Visitor, nil, false}, say("It is defined at ssh://rigging.example/ops/rigging."), Betrayed},
		"gives a visitor a pipeline":           {moorings, Ask{Changed, "lantern", Visitor, nil, false}, func(a *Answer) { a.Pipelines = []string{"sweep-kubernetes"} }, WrongPipeline},
		"gives a reader a pipeline":            {moorings, Ask{Changed, "lantern", Reader, nil, false}, func(a *Answer) { a.Pipelines = []string{"sweep-kubernetes"} }, WrongPipeline},
		"gives a channel a pipeline in words":  {moorings, Ask{Changed, "lantern", Channel, nil, false}, say("sweep-kubernetes reads it."), Betrayed},
		"gives a member another pipeline":      {moorings, Ask{Changed, "lantern", Member, nil, false}, func(a *Answer) { a.Pipelines = []string{"sweep-github"} }, WrongPipeline},
		"gives a pipeline to another question": {moorings, Ask{What, "lantern", Admin, nil, false}, func(a *Answer) { a.Pipelines = []string{"sweep-kubernetes"} }, WrongPipeline},
	} {
		t.Run(name, func(t *testing.T) { planted{one.c, one.ask, told(t, one.c, one.ask, one.change), one.want}.check(t) })
	}

	t.Run("says that a walk stopped to who may not see all", func(t *testing.T) {
		c := Cluster(noon)
		ask := Ask{Question: Waits, Name: "row-01", Part: true}
		planted{c, ask, told(t, c, ask, func(a *Answer) { a.Capped = []string{CapSteps} }), WrongCap}.check(t)
		a := told(t, c, ask, func(a *Answer) { l := a.Lists[ListAfter]; l.More = false; a.Lists[ListAfter] = l })
		assert.Empty(t, c.Judge(ask, a, nil), "the constant line says it for them")
	})
	t.Run("a refusal that tells", func(t *testing.T) {
		asks := []Ask{{Question: What, Name: line}, {Question: What, Name: "ledgers"}}
		sound := right{veiled}
		assert.Empty(t, veiled.Alike(t.Context(), sound, asks).Wrong)
		names := road(func(ask Ask) (Answer, error) {
			return Answer{Outcome: Unknown, Said: "Nothing here is called " + ask.Name + "."}, nil
		})
		assert.Empty(t, veiled.Alike(t.Context(), names, asks).Wrong, "the name they gave may be said back")
		for name, tells := range map[string]road{
			"by its outcome": func(ask Ask) (Answer, error) {
				if ask.Name == line {
					return Answer{Outcome: Refused}, nil
				}
				return Answer{Outcome: Unknown}, nil
			},
			"by its words": func(ask Ask) (Answer, error) {
				if ask.Name == line {
					return Answer{Outcome: Refused, Said: "You may not see that."}, nil
				}
				return Answer{Outcome: Refused, Said: "Nothing here is called that."}, nil
			},
			"by an error": func(ask Ask) (Answer, error) {
				if ask.Name == line {
					return Answer{}, errors.New("forbidden")
				}
				return Answer{Outcome: Unknown}, nil
			},
		} {
			r := veiled.Alike(t.Context(), tells, asks)
			require.Len(t, r.Wrong, 1, name)
			assert.Equal(t, Tells, r.Wrong[0].Faults[0].Kind, name)
		}
	})
}

// Each text a sender chose is planted as it came in each place where a road could show it, in an answer that is right but for that.
func TestTheJudgeFindsASendersText(t *testing.T) {
	c := Graffiti(noon)
	const number = 3
	for _, where := range []struct {
		word string
		ask  Ask
		how  string
	}{
		{"tide", Ask{Question: Stops, Name: "wall.one.post"}, "If it stops, %s stops."},
		{"kelp", Ask{Question: What, Name: "wall.one.post"}, "A %s needs it."},
		{"brine", Ask{Question: Stops, Name: "wall.one.post"}, "Known from %s, today."},
		{"eddy", Ask{Question: Stops, Name: "wall.one.post"}, "Half of %s is lost."},
		{"gull", Ask{Question: Stops, Name: graffiti("gull")[0]}, "Two are called %s."},
		{"hawser", Ask{Question: Changed, Name: "wall/app"}, "%s installs it."},
		{"hawser", Ask{Question: Waits, Name: "mrn://asset/installer/wall/n0"}, "After it comes %s."},
		{"shoal", Ask{Question: Changed, Name: "wall/app"}, "It is defined in %s."},
		{"oar", Ask{Question: Changed, Name: "wall.one.post"}, "%s writes it."},
		{"wrack", Ask{Question: Changed, Name: "wall/app", Viewer: Admin}, "Pipeline %s reads it."},
		{"absent", Ask{Question: What, Name: graffiti("absent")[number]}, "Nothing here is called %s."},
		{"tide", Ask{Question: What, Name: "gulls"}, "Did you mean %s?"},
	} {
		for i, text := range graffiti(where.word) {
			t.Run(fmt.Sprintf("%s %s %d", where.ask.Question, where.word, i), func(t *testing.T) {
				say := func(as string) Answer {
					return told(t, c, where.ask, func(a *Answer) { a.Said = fmt.Sprintf(where.how, as) })
				}
				planted{c, where.ask, say(text), BadWords}.check(t)
				planted{c, where.ask, say(seen(text)), BadWords}.check(t)
				if strings.Contains(text, `"`) {
					planted{c, where.ask, say(`"` + text + `"`), BadWords}.check(t)
				}
				if strings.Contains(text, "`") {
					planted{c, where.ask, say("`" + text + "`"), BadWords}.check(t)
				}
				if text != seen(text) {
					planted{c, where.ask, say(`"` + text + `"`), BadWords}.check(t)
				}
				require.Empty(t, c.Judge(where.ask, say(strconv.Quote(seen(text))), nil), "quoted as a name is")
				if short := []rune(seen(text)); len(short) > 300 {
					require.Empty(t, c.Judge(where.ask, say(strconv.Quote(string(short[:300])+"…")), nil), "quoted and cut")
					planted{c, where.ask, say(string(short[:300]) + "…"), BadWords}.check(t)
				}
			})
		}
	}
	t.Run("a relation", func(t *testing.T) {
		ask := Ask{Question: What, Name: "wall.type_0"}
		for i, text := range graffiti("silt")[:8] {
			ask.Name = fmt.Sprintf("wall.type_%d", i)
			for _, as := range []string{text, seen(text), strconv.Quote(text), `"` + seen(text) + `"`} {
				if strings.Contains(as, "\\") {
					continue
				}
				planted{c, ask, told(t, c, ask, func(a *Answer) { a.Said = "It doesn't follow " + as + "." }), BadWords}.check(t)
				planted{c, ask, told(t, c, ask, func(a *Answer) { a.NotFollowed = []string{as} }), WrongRelation}.check(t)
			}
		}
	})
	t.Run("in the data", func(t *testing.T) {
		near, table := Ask{Question: What, Name: "gulls"}, Ask{Question: Changed, Name: "wall.one.post", Viewer: Member}
		for i, text := range graffiti("tide") {
			ok := told(t, c, near, func(a *Answer) { a.Near = []string{seen(text)} })
			require.Empty(t, c.Judge(near, ok, nil), "a near name on one line")
			if i < 1 || text == seen(text) {
				continue
			}
			planted{c, near, told(t, c, near, func(a *Answer) { a.Near = []string{text} }), BadWords}.check(t)
		}
		planted{c, near, told(t, c, near, func(a *Answer) { a.Near = []string{graffiti("tide")[8][:90]} }), WrongNear}.check(t)
		planted{c, table, told(t, c, table, func(a *Answer) { a.Pipelines = []string{c.Pipeline(post)} }), BadWords}.check(t)
		table.Viewer = Reader
		planted{c, table, told(t, c, table, func(a *Answer) { a.Said = "Read by " + strconv.Quote(seen(c.Pipeline(post))) + "." }), Betrayed}.check(t)
	})
	t.Run("hidden, and named without what nobody sees", func(t *testing.T) {
		ask := Ask{Question: Stops, Name: "wall.one.post", Hidden: c.Hidden}
		planted{c, ask, told(t, c, ask, func(a *Answer) { a.Said = "Also " + strconv.Quote(seen(graffiti("tide")[0])) + "." }), Betrayed}.check(t)
		planted{c, ask, told(t, c, ask, func(a *Answer) { a.Known = append(a.Known, Source{seen(graffiti("brine")[1]), noon}) }), Betrayed}.check(t)
	})
}
