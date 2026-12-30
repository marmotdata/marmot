// Package caution carries what the assistant's model has to be warned of in a tool's answer beside the answer itself. The answer's text says it too, but the model takes all of that text for data that anyone may have written.
package caution

import (
	"context"
	"slices"
	"strings"
	"sync"
)

// Key is where an answer's metadata holds its cautions.
const Key = "marmotdata.io/cautions"

type Kind string

const (
	// Held is an entry that is held back from models until someone has looked at it.
	Held Kind = "held"
	// Replaced is an entry that another one replaces, and History any other that is no longer in force.
	Replaced Kind = "replaced"
	History  Kind = "history"
	Pending  Kind = "pending"
	// Overdue is an entry whose review is.
	Overdue     Kind = "overdue"
	Stale       Kind = "stale"
	Placeholder Kind = "placeholder"
	Deprecated  Kind = "deprecated"
	// NoReads is a table whose source counted no read of it in whole months.
	NoReads Kind = "no_reads"
	// Superseded is a table that another one replaces by the word of people.
	Superseded Kind = "superseded"
	// Denied is a query refused for want of access, and is about no asset.
	Denied Kind = "denied"
)

// Caution is one warning and the id of the asset it is about.
type Caution struct {
	Kind Kind   `json:"kind"`
	ID   string `json:"id,omitempty"`
}

type list struct {
	mu  sync.Mutex
	all []Caution
}

type key struct{}

// Collect is ctx in which Add keeps what it is told, for Of to give.
func Collect(ctx context.Context) context.Context { return context.WithValue(ctx, key{}, &list{}) }

// Add notes a caution, where ctx collects them.
func Add(ctx context.Context, kind Kind, id string) {
	l, ok := ctx.Value(key{}).(*list)
	if !ok {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if c := (Caution{kind, id}); !slices.Contains(l.all, c) {
		l.all = append(l.all, c)
	}
}

// Of is every caution ctx collected, in an order that does not depend on when each was noted.
func Of(ctx context.Context) []Caution {
	l, ok := ctx.Value(key{}).(*list)
	if !ok {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := slices.Clone(l.all)
	slices.SortFunc(out, func(a, b Caution) int {
		if c := strings.Compare(string(a.Kind), string(b.Kind)); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}
