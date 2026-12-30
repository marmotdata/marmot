package suggest

import (
	"regexp"
	"slices"
)

// madeUser is the user that a Docker official image makes when nobody names another, by its documentation. Marmot sees the names of a container's variables and never their values, so with one of unless among them it knows no user.
type madeUser struct {
	name   string
	unless []string
}

// The page of the mysql image does not say from where its root may sign in, so there is none for it.
var madeUsers = map[string]madeUser{
	"postgres": {"postgres", []string{"POSTGRES_USER", "POSTGRES_USER_FILE"}},
	"mariadb": {"root", []string{
		"MARIADB_USER", "MARIADB_USER_FILE", "MYSQL_USER", "MYSQL_USER_FILE",
		"MARIADB_ROOT_HOST", "MARIADB_ROOT_HOST_FILE", "MYSQL_ROOT_HOST", "MYSQL_ROOT_HOST_FILE",
	}},
}

// dockerOfficial matches a Docker official image and nothing of another registry or publisher.
var dockerOfficial = regexp.MustCompile(`^(?:(?:docker\.io/)?library/|docker\.io/)?([a-z0-9]+)(?::[\w.-]+)?(?:@sha256:[0-9a-f]{64})?$`)

// user returns the user to offer for a container, or nothing when it may have another. No names at all mean that they were not read, since these images set some of their own.
func (c container) user() string {
	m := dockerOfficial.FindStringSubmatch(c.Image)
	if m == nil || len(c.Environment) == 0 {
		return ""
	}
	made := madeUsers[m[1]]
	if slices.ContainsFunc(made.unless, func(name string) bool { return slices.Contains(c.Environment, name) }) {
		return ""
	}
	return made.name
}
