package home

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/user"
)

type world struct {
	changes     []*actions.Proposal
	changeTotal int
	changeErr   error
	pipelines   []*runs.Schedule
	reviews     []knowledge.Summary
	asked       []string
	filter      runs.ScheduleFilter
	review      knowledge.ListFilter
	failed      *Failed
	failedErr   error
}

func (w *world) List(_ context.Context, _ auth.Principal, f actions.Filter) ([]*actions.Proposal, int, error) {
	w.asked = append(w.asked, "changes")
	if !f.Ready {
		return nil, 0, errors.New("asked for more than what they may approve now")
	}
	return w.changes, max(w.changeTotal, len(w.changes)), w.changeErr
}

func (w *world) SearchSchedules(_ context.Context, f runs.ScheduleFilter) ([]*runs.Schedule, int, error) {
	w.asked, w.filter = append(w.asked, "pipelines"), f
	return w.pipelines, len(w.pipelines), nil
}

func (w *world) Failed(context.Context, auth.Principal) (*Failed, error) {
	return w.failed, w.failedErr
}

type entries struct{ *world }

func (e entries) List(_ context.Context, f knowledge.ListFilter) ([]knowledge.Summary, int, error) {
	e.asked, e.review = append(e.asked, "reviews"), f
	return e.reviews, len(e.reviews), nil
}

func (w *world) needs(t *testing.T, may ...string) *Needs {
	t.Helper()
	return NewService(w, w, entries{w}, w).Needs(t.Context(), person(may...))
}

func person(may ...string) auth.Principal {
	role := user.Role{Name: "some"}
	for i := 0; i+1 < len(may); i += 2 {
		role.Permissions = append(role.Permissions, user.Permission{ResourceType: may[i], Action: may[i+1]})
	}
	return auth.NewUserPrincipal(&user.User{ID: "me", Username: "me", Active: true, Roles: []user.Role{role}})
}

var everything = []string{"tool", "use", "ingestion", "view", "ingestion", "manage", "assets", "view", "assets", "manage"}

func change(id string, approvers ...actions.ApproverRef) *actions.Proposal {
	return &actions.Proposal{ID: id, Summary: "Restart " + id, Source: "k8s", Approvers: approvers}
}

func pipeline(id, ownerType, owner string) *runs.Schedule {
	s := &runs.Schedule{ID: id, Name: id}
	if ownerType != "" {
		s.OwnerType, s.OwnerID = &ownerType, &owner
	}
	return s
}

func ids(n *Needs) []string {
	out := []string{}
	for _, r := range n.Rows {
		out = append(out, r.ID+" "+r.Why)
	}
	return out
}

func TestWhatWaitsForThePersonComesFirst(t *testing.T) {
	me, team := actions.ApproverRef{Type: "user", ID: "me"}, actions.ApproverRef{Type: "team", ID: "payments"}
	w := &world{
		changes:   []*actions.Proposal{change("mine", team, me), change("ours", team), change("anyones")},
		pipelines: []*runs.Schedule{pipeline("my pipeline", "user", "me"), pipeline("our pipeline", "team", "payments"), pipeline("nobodys pipeline", "", "")},
	}
	n := w.needs(t, everything...)
	assert.Equal(t, []string{"mine you", "my pipeline you", "ours team"}, ids(n))
	assert.Equal(t, []Count{{KindChange, 3}, {KindPipeline, 3}, {KindReview, 0}}, n.Looked)
	assert.Empty(t, n.Unread)
}

func TestAtMostThreeRowsAndEveryOneCounted(t *testing.T) {
	w := &world{changes: []*actions.Proposal{change("a"), change("b"), change("c")}, changeTotal: 5000, reviews: []knowledge.Summary{{AssetID: "r", Name: "Refunds"}}}
	n := w.needs(t, everything...)
	assert.Equal(t, []string{"r team", "a may", "b may"}, ids(n))
	assert.Equal(t, []Count{{KindChange, 5000}, {KindPipeline, 0}, {KindReview, 1}}, n.Looked)
}

func TestAPipelineSomebodySetUpAndNobodyOwnsIsTheirs(t *testing.T) {
	me, them := "me", "them"
	a, b := pipeline("a", "", ""), pipeline("b", "", "")
	a.CreatedBy, b.CreatedBy = &them, &me
	assert.Equal(t, []string{"b set_up", "a nobody"}, ids((&world{pipelines: []*runs.Schedule{a, b}}).needs(t, everything...)))
}

func TestAReviewSaysWhoOwnsIt(t *testing.T) {
	w := &world{reviews: []knowledge.Summary{{AssetID: "ours", Owners: []knowledge.Owner{{ID: "t", Type: "team"}}}, {AssetID: "mine", Owners: []knowledge.Owner{{ID: "me", Type: "user"}}}}}
	assert.Equal(t, []string{"mine you", "ours team"}, ids(w.needs(t, everything...)))
	assert.True(t, w.review.ReviewDue)
	assert.Equal(t, "me", w.review.OwnerID)
}

func TestWhatCouldNotBeReadIsSaid(t *testing.T) {
	w := &world{changeErr: errors.New("no database")}
	n := w.needs(t, everything...)
	assert.Equal(t, []Kind{KindChange}, n.Unread)
	assert.Equal(t, []Count{{KindPipeline, 0}, {KindReview, 0}}, n.Looked)
}

func TestOnlyWhatThePersonMayLookAtIsLookedAt(t *testing.T) {
	for name, c := range map[string]struct{ may, asked []string }{
		"nothing":                     {nil, nil},
		"assets alone":                {[]string{"assets", "view"}, nil},
		"changes":                     {[]string{"tool", "use"}, []string{"changes"}},
		"pipelines":                   {[]string{"ingestion", "view"}, []string{"pipelines"}},
		"entries, and to review them": {[]string{"assets", "view", "assets", "manage"}, []string{"reviews"}},
	} {
		w := &world{}
		n := w.needs(t, c.may...)
		assert.Equal(t, c.asked, w.asked, name)
		assert.Len(t, n.Looked, len(c.asked), name)
	}
	w := &world{}
	w.needs(t, "ingestion", "view")
	require.NotNil(t, w.filter.LooksAfter)
	assert.Equal(t, runs.LooksAfter{UserID: "me"}, *w.filter.LooksAfter, "a pipeline nobody owns waits for those who may mend it")
	w.needs(t, "ingestion", "view", "ingestion", "manage")
	assert.Equal(t, runs.LooksAfter{UserID: "me", Unowned: true}, *w.filter.LooksAfter)
	assert.Equal(t, runs.JobStatusFailed, w.filter.Status)
	assert.True(t, *w.filter.Enabled, "a paused pipeline waits for nobody")
}

func TestNothingWaitsForWhoIsNobodyInParticular(t *testing.T) {
	w := &world{changes: []*actions.Proposal{change("a")}}
	admin := auth.NewUserPrincipal(&user.User{ID: "me", Username: "me", Roles: []user.Role{{Name: auth.AdminRoleName}}})
	for name, p := range map[string]auth.Principal{"nobody": nil, "a channel": auth.Narrow(admin, admin)} {
		n := NewService(w, w, entries{w}, w).Needs(t.Context(), p)
		assert.Equal(t, &Needs{Rows: []Row{}, Looked: []Count{}, Unread: []Kind{}}, n, name)
	}
	assert.Empty(t, w.asked)
}

func TestAJobThatFailedIsToldOnlyToWhoeverMayViewAssets(t *testing.T) {
	w := &world{failed: &Failed{ID: "load_payouts"}}
	n := w.needs(t, "assets", "view")
	assert.Equal(t, w.failed, n.Failed)
	assert.Empty(t, n.Rows, "it waits for nobody")
	assert.Nil(t, w.needs(t, "ingestion", "view").Failed)

	w = &world{failedErr: errors.New("no")}
	n = w.needs(t, "assets", "view")
	assert.Equal(t, []Kind{KindJob}, n.Unread, "what could not be read is said to be")
	assert.Nil(t, n.Failed)
}
