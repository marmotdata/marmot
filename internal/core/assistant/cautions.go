package assistant

import (
	"encoding/json"

	"github.com/google/uuid"

	"github.com/marmotdata/marmot/internal/core/assistant/caution"
)

// cautionWords is what the model is told outside the data tag of each kind of caution, in the order they are said. Why an entry is held back or what replaces it is in the answer, since people wrote that.
var cautionWords = []struct {
	kind  caution.Kind
	words fixedWords
}{
	{caution.Denied, "The query was refused for want of access. Do not rewrite it to get round that: tell the person which access is missing, so that an administrator can give it."},
	{caution.Held, "Do not rely on what has the id %s: Marmot holds it back until someone has looked at it again. If you mention it, say so."},
	{caution.Replaced, "What has the id %s was replaced and is only kept for history: read the entry that replaces it and answer from that."},
	{caution.History, "What has the id %s is no longer in force and only kept for history: do not give it as how things are now."},
	{caution.Pending, "What has the id %s is not in force yet: do not give it as how things are now."},
	{caution.Overdue, "The review of what has the id %s is overdue: say so if your answer rests on it, and that its owners can tell whether it still holds."},
	{caution.Superseded, "People said that another table replaces the one with the id %s, and its card names that one: work from the new one and say why, unless the person asked for this one."},
	{caution.Deprecated, "What has the id %s is tagged deprecated: say so if your answer rests on it, and look for what replaced it."},
	{caution.NoReads, "The source of what has the id %s counted no read of it in the months its card names: say so if your answer rests on it. That alone does not say which table is right."},
	{caution.Stale, "What has the id %s may be out of date, as the pipeline that refreshes it has missed more than two runs: say so if your answer rests on it."},
	{caution.Placeholder, "What has the id %s is known only from lineage, so its details may be missing."},
}

// maxCautioned is how many things one caution names.
const maxCautioned = 10

// besideCautions is what Marmot says beside an answer of the catalogue's tools of what the answer is about, from the answer's metadata, which nothing in the catalogue writes to.
func besideCautions(meta any) spoken {
	raw, err := json.Marshal(meta)
	if err != nil {
		return nil
	}
	var all []caution.Caution
	if json.Unmarshal(raw, &all) != nil {
		return nil
	}
	var out spoken
	for _, k := range cautionWords {
		var ids []string
		about := false
		for _, c := range all {
			if c.Kind != k.kind {
				continue
			}
			about = true
			if uuid.Validate(c.ID) == nil && len(ids) < maxCautioned {
				ids = append(ids, c.ID)
			}
		}
		switch {
		case k.kind == caution.Denied && about:
			out = out.and(besideTag(k.words))
		case len(ids) > 0:
			out = out.and(told("\n\n"), told(k.words, ids))
		}
	}
	return out
}
