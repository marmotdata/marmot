package asset

import (
	"cmp"
	"strings"
	"time"
)

// ReplacedBy is a table that somebody said replaces another.
type ReplacedBy struct {
	ID   string `json:"id"`
	MRN  string `json:"mrn"`
	Name string `json:"name"`
	// SaidBy is the person who said it.
	SaidBy string    `json:"said_by"`
	SaidAt time.Time `json:"said_at"`
	// Confirmed is set once an owner of the replaced table said it too, or a second person where it has no owner. Only then does the new table go before the old one.
	Confirmed bool `json:"confirmed"`
	// ConfirmedBy is who confirmed what another person said.
	ConfirmedBy string `json:"confirmed_by,omitempty"`
	// Owned is whether the replaced table has an owner, who is then the one to confirm it.
	Owned bool `json:"owned"`
} // @name AssetReplacedBy

func (r ReplacedBy) phrase() string {
	s := r.Name + " (" + r.MRN + "), as " + cmp.Or(r.SaidBy, "somebody") + " said on " + r.SaidAt.UTC().Format("2 January 2006")
	switch {
	case r.Confirmed && r.ConfirmedBy != "":
		s += " and " + r.ConfirmedBy + " confirmed"
	case r.Confirmed:
	case r.Owned:
		s += ", which none of its owners has confirmed"
	default:
		s += ", which nobody else has confirmed"
	}
	return s
}

// Replaced says by which table one is replaced, as far as whoever asks may view that one.
type Replaced struct {
	ReplacedBy
	// Then is the last of the tables that replaced that one in turn.
	Then *ReplacedBy `json:"then,omitempty"`
	// CanConfirm is whether it would be confirmed if whoever asks said it too.
	CanConfirm bool `json:"can_confirm,omitempty"`
	// SaidByID is the account of who said it.
	SaidByID string `json:"-"`
	// Newer are the IDs of the tables to take in its place, the best first, by confirmed words alone.
	Newer []string `json:"-"`
} // @name AssetReplaced

// Line says it on one line, for models and in answers.
func (r *Replaced) Line() string {
	if r == nil {
		return ""
	}
	s := "Replaced by " + r.phrase() + "."
	if r.Then != nil {
		s += " That one is replaced in turn by " + r.Then.phrase() + "."
	}
	return strings.Join(strings.Fields(s), " ")
}

// Advice is Line with what to do about it, where it is confirmed.
func (r *Replaced) Advice() string {
	if r == nil || !r.Confirmed {
		return r.Line()
	}
	return r.Line() + " Use the new one and say why, unless this one was asked for."
}

// NewFirst puts what replaces another of a list right before it. The rest keeps its order, and nothing is added or taken away.
func NewFirst[T any](list []T, id func(T) string, replaced map[string]*Replaced) []T {
	if len(replaced) == 0 {
		return list
	}
	at := make(map[string]int, len(list))
	for i, item := range list {
		if _, twice := at[id(item)]; !twice {
			at[id(item)] = i
		}
	}
	out, placed := make([]T, 0, len(list)), make([]bool, len(list))
	place := func(i int) {
		if !placed[i] {
			placed[i], out = true, append(out, list[i])
		}
	}
	for i, item := range list {
		if r := replaced[id(item)]; r != nil && !placed[i] {
			for _, newer := range r.Newer {
				if j, ok := at[newer]; ok {
					place(j)
				}
			}
		}
		place(i)
	}
	return out
}
