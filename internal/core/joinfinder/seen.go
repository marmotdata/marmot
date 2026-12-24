package joinfinder

import "time"

// Side is one side of a join a witness saw: a table by its asset ID, and its columns, paired by position with the other side's.
type Side struct {
	Table   string
	Columns []string
}

// Seen is a join that something other than a count names.
type Seen struct {
	A, B Side
	// Directed means that B holds the key. SQL never says so.
	Directed bool
	// Converted means that a side was cast or changed before it was compared.
	Converted bool
	// Where is said to people as it stands: "the dbt model orders", "the view sales.open_orders". Names only, no SQL and no value.
	Where string
	// Asset is the ID of the asset Where names, for asking whether someone may view it. Empty when it is none.
	Asset string
	// At is the day it was last run, changed or seen in its place, zero when not known.
	At time.Time
}
