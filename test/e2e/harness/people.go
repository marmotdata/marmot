//go:build e2e

package harness

import (
	"net/http"
	"testing"
	"time"
)

// Person is a user a test made, and a client signed in as them with a session of their own.
type Person struct {
	*Client
	ID       string
	Username string
}

// NewPerson makes a user with roles, who has chosen a password of their own, and signs them in. The user is deleted when the test ends. Marmot takes about ten sign-ins a minute from one address, so make few and share them between subtests.
func (c *Client) NewPerson(t testing.TB, username string, roles ...string) *Person {
	t.Helper()
	const given, own = "E2e-given-Pw1!", "E2e-own-Pw1!"
	r := c.Do(t, http.MethodPost, "/api/v1/users", map[string]any{"name": username, "username": username, "password": given, "role_names": roles})
	if r.Status != http.StatusOK && r.Status != http.StatusCreated {
		t.Fatalf("creating %s: status %d: %s", username, r.Status, truncate(r.Body))
	}
	var u struct {
		ID string `json:"id"`
	}
	r.Decode(t, &u)
	if u.ID == "" {
		t.Fatalf("creating %s returned no id: %s", username, truncate(r.Body))
	}
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/users/"+u.ID, nil) })
	token, err := Login(c.T.URL, username, given)
	if err != nil {
		t.Fatalf("signing in as %s: %v", username, err)
	}
	as := *c
	as.Token = token
	// A password someone else chose has to be replaced at the first sign-in, which ends that session and answers with the next.
	var next struct {
		AccessToken string `json:"access_token"`
	}
	as.JSON(t, http.MethodPost, "/api/v1/users/update-password", map[string]any{"new_password": own}, http.StatusOK, &next)
	if next.AccessToken == "" {
		t.Fatalf("changing the password of %s returned no token", username)
	}
	as.Token = next.AccessToken
	return &Person{Client: &as, ID: u.ID, Username: username}
}

// Until waits for something Marmot does in its own time, such as a run ending, and fails the test when it has not happened within timeout. It never retries an assertion: done only says whether it has happened.
func Until(t testing.TB, timeout time.Duration, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(timeout); !done(); time.Sleep(500 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %s", what, timeout)
		}
	}
}
