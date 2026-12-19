package plugin

import (
	"fmt"
	"regexp"
	"strings"
)

// A plugin ID is either a core ID, one word such as "postgresql", or a community ID, "<owner>/<name>", where the owner is the publisher's namespace. Core IDs never hold a slash, so no community plugin can take a core plugin's name, and everything that tells the two apart looks for the slash alone.

// MaxIDLength bounds a plugin ID, so it fits every column and file name it is stored in.
const MaxIDLength = 79

var (
	coreIDPattern        = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	communityOwner       = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,37}[a-z0-9])?$`)
	communityNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,38}$`)
)

// IsCommunityID reports whether id names a community plugin, which is any ID with a namespace in front of its name.
func IsCommunityID(id string) bool {
	return strings.Contains(id, "/")
}

// SplitCommunityID splits a community plugin's ID into its owner and name.
func SplitCommunityID(id string) (owner, name string, err error) {
	owner, name, found := strings.Cut(id, "/")
	if !found || len(id) > MaxIDLength || !communityOwner.MatchString(owner) || !communityNamePattern.MatchString(name) {
		return "", "", fmt.Errorf("%q is not a community plugin ID: it is written <owner>/<name> in lower case, where the owner holds letters, digits and hyphens and the name starts with a letter or digit and holds 2 to 39 letters, digits and hyphens", id)
	}
	return owner, name, nil
}

// ValidateCommunityName refuses a name the name part of a community plugin's ID may not have.
func ValidateCommunityName(name string) error {
	if !communityNamePattern.MatchString(name) {
		return fmt.Errorf("%q is not a plugin name: it starts with a lower-case letter or a digit and holds 2 to 39 lower-case letters, digits and hyphens", name)
	}
	return nil
}

// ValidateCoreID refuses an ID a core or locally installed plugin may not have: anything but lower-case letters, digits, hyphens and underscores, which leaves out the slash of a community ID and every character a path or a key could be confused by.
func ValidateCoreID(id string) error {
	if !coreIDPattern.MatchString(id) {
		return fmt.Errorf("%q is not a plugin ID: it starts with a lower-case letter or a digit and holds at most 63 lower-case letters, digits, hyphens and underscores", id)
	}
	return nil
}

// ValidateID refuses an ID that is neither a core ID nor a community ID.
func ValidateID(id string) error {
	if IsCommunityID(id) {
		_, _, err := SplitCommunityID(id)
		return err
	}
	return ValidateCoreID(id)
}

// FileNameForID returns the name a plugin's ID has inside a file or directory name: the ID itself for a core plugin, and "<owner>@<name>" for a community plugin. Neither part of an ID can hold "@", so two IDs never share a name and the name is one path element.
func FileNameForID(id string) string {
	owner, name, found := strings.Cut(id, "/")
	if !found {
		return id
	}
	return owner + "@" + name
}
