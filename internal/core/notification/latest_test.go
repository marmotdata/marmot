package notification

import (
	"slices"
	"testing"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// An agent that runs all day leaves one unread notification of each kind of news, the latest, and takes away nothing else.
func TestAnAgentsLatestResultReplacesTheUnreadOne(t *testing.T) {
	db := pgtest.TempDB(t)
	users := map[string]string{}
	for _, name := range []string{"ines", "omar"} {
		var id string
		if err := db.QueryRow(t.Context(), `INSERT INTO users (username, name) VALUES ($1, $1) RETURNING id`, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		users[name] = id
	}
	svc := NewService(NewPostgresRepository(db), nil, WithDB(db))
	send := func(user, kind, title, message, task string) {
		t.Helper()
		if _, err := svc.CreateSync(t.Context(), CreateNotificationInput{Recipients: []Recipient{{Type: RecipientTypeUser, ID: users[user]}}, Type: kind, Title: title, Message: message, Data: map[string]interface{}{"task_id": task}}); err != nil {
			t.Fatal(err)
		}
	}
	unread := func(user string) []string {
		t.Helper()
		rows, err := db.Query(t.Context(), `SELECT message FROM notifications WHERE user_id = $1 AND NOT read ORDER BY message`, users[user])
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var m string
			if err := rows.Scan(&m); err != nil {
				t.Fatal(err)
			}
			out = append(out, m)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}

	send("ines", TypeAgentResult, "Stock has a new result", "a1", "stock")
	send("ines", TypeAgentResult, "Stock failed", "a2 failed", "stock")
	send("omar", TypeAgentResult, "Stock has a new result", "b1", "stock")
	send("ines", TypeAgentResult, "Stock has a new result", "c1", "another agent of that name")
	send("ines", TypeSystem, "Stock has a new result", "d1", "stock")
	for _, m := range []string{"a3", "a4", "a5"} {
		send("ines", TypeAgentResult, "Stock has a new result", m, "stock")
	}
	if got, want := unread("ines"), []string{"a2 failed", "a5", "c1", "d1"}; !slices.Equal(got, want) {
		t.Errorf("Ines has %q unread, want %q", got, want)
	}
	if got := unread("omar"); !slices.Equal(got, []string{"b1"}) {
		t.Errorf("Omar has %q unread", got)
	}

	if err := svc.MarkAllAsRead(t.Context(), users["ines"]); err != nil {
		t.Fatal(err)
	}
	send("ines", TypeAgentResult, "Stock has a new result", "a6", "stock")
	var all int
	if err := db.QueryRow(t.Context(), `SELECT count(*) FROM notifications WHERE user_id = $1`, users["ines"]).Scan(&all); err != nil {
		t.Fatal(err)
	}
	if got := unread("ines"); !slices.Equal(got, []string{"a6"}) || all != 5 {
		t.Errorf("after reading them all: %q unread of %d", got, all)
	}
}
