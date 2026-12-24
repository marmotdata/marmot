// Package taglist holds what is the same for the tags of assets, data products, glossary terms and teams.
package taglist

import "slices"

// Clean is a list of tags without empty ones, each once, in the order they came in. A nil list stays nil, since an update without tags changes none.
func Clean(tags []string) []string {
	if tags == nil {
		return nil
	}
	out := make([]string, 0, len(tags))
	for _, tag := range tags {
		if tag != "" && !slices.Contains(out, tag) {
			out = append(out, tag)
		}
	}
	return out
}
