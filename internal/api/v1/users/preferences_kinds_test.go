package users

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// kindsIn returns the kinds of notification that pattern's group finds in part of a file of the console, from the line that holds from up to the first line that is to.
func kindsIn(t *testing.T, file, from, to, pattern string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("../../../../web/marmot/src", file))
	require.NoError(t, err)
	_, rest, found := strings.Cut(string(raw), from)
	require.True(t, found, "%s has no %q", file, from)
	part, _, found := strings.Cut(rest, "\n"+to)
	require.True(t, found, "%s has no end to %q", file, from)
	var kinds []string
	for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(part, -1) {
		kinds = append(kinds, m[1])
	}
	slices.Sort(kinds)
	require.NotEmpty(t, kinds)
	return kinds
}

// The account page has a switch for every kind of notification the server lets a person turn off, and none it refuses.
func TestTheConsoleAndTheServerKnowTheSameKinds(t *testing.T) {
	// These have no switch, since each asks the person to do something or tells them what they now belong to
	noSwitch := []string{notification.TypeAccessRequest, notification.TypeTeamInvite}
	var want []string
	for _, kind := range notification.Kinds {
		if !slices.Contains(noSwitch, kind) {
			want = append(want, kind)
		}
	}
	slices.Sort(want)

	assert.Equal(t, want, kindsIn(t, "lib/stores/notificationPreferences.ts", "const defaultPreferences", "};", `(?m)^\t(\w+): true`), "what the console sends")
	assert.Equal(t, want, kindsIn(t, "components/auth/NotificationPreferences.svelte", "const types", "\t];", `type: '(\w+)'`), "the switches on the account page")
}

// Every switch saves, whether it is sent alone or with all the others.
func TestEveryNotificationSwitchSaves(t *testing.T) {
	db := pgtest.TempDB(t)
	userSvc := user.NewService(user.NewPostgresRepository(db))
	authSvc := auth.NewService(auth.NewPostgresRepository(db), userSvc)
	update := wire(t, NewHandler(userSvc, authSvc, &config.Config{}), http.MethodPut, "/api/v1/users/preferences")
	var id string
	require.NoError(t, db.QueryRow(t.Context(), `INSERT INTO users (username, name, active) VALUES ('robin', 'Robin', true) RETURNING id`).Scan(&id))
	u, err := userSvc.Get(t.Context(), id)
	require.NoError(t, err)
	token, err := authSvc.GenerateToken(t.Context(), u, nil)
	require.NoError(t, err)

	kinds := kindsIn(t, "lib/stores/notificationPreferences.ts", "const defaultPreferences", "};", `(?m)^\t(\w+): true`)
	put := func(prefs map[string]bool) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"preferences": map[string]any{"notifications": prefs}})
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPut, "/api/v1/users/preferences", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		update(rec, req)
		assert.Equal(t, http.StatusOK, rec.Code, "%v: %s", prefs, rec.Body)
	}
	for _, off := range kinds {
		all := map[string]bool{}
		for _, kind := range kinds {
			all[kind] = kind != off
		}
		put(all)
		put(map[string]bool{off: true})
		put(map[string]bool{off: false})
		got, err := userSvc.Get(t.Context(), id)
		require.NoError(t, err)
		saved, _ := got.Preferences["notifications"].(map[string]any)
		for _, kind := range kinds {
			assert.Equal(t, kind != off, saved[kind], "%s, with %s off", kind, off)
		}
	}
}
