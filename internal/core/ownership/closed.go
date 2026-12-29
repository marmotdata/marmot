// Package ownership holds the one rule for naming owners to a model or in an answer: nobody whose account is closed is offered as someone to ask. They are left out without a word, since that an account is closed is not for a model to tell either. The pages of Marmot still show them.
package ownership

import "slices"

// ClosedSQL is true for a row of users, under the alias u, whose account is closed. An invited person's is only not open yet, and a team, which has no such row, is never closed.
const ClosedSQL = `COALESCE(NOT u.active AND NOT EXISTS (SELECT 1 FROM user_invites inv WHERE inv.user_id = u.id), false)`

// ToAsk are the owners who can be asked. Where none is left the words must be the same as for a thing nobody was made owner of, and true of both.
func ToAsk[O any](owners []O, closed func(O) bool) []O {
	return slices.DeleteFunc(slices.Clone(owners), closed)
}
