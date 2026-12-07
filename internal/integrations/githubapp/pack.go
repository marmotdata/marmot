package githubapp

import (
	"encoding/binary"
	"errors"
	"slices"
)

// packIDs encodes positive ids, sorted and deduplicated, as varint deltas,
// so the sealed result a browser carries back stays small even at maxRepos.
func packIDs(ids []int64) []byte {
	s := slices.Clone(ids)
	slices.Sort(s)
	s = slices.Compact(s)
	out := make([]byte, 0, len(s)*4)
	var prev int64
	for _, id := range s {
		out = binary.AppendUvarint(out, uint64(id-prev)) //nolint:gosec // G115: ids are sorted so the delta is never negative
		prev = id
	}
	return out
}

func unpackIDs(b []byte) ([]int64, error) {
	var out []int64
	var prev int64
	for len(b) > 0 {
		d, n := binary.Uvarint(b)
		if n <= 0 || d == 0 || d > 1<<62 {
			return nil, errors.New("bad id list")
		}
		prev += int64(d)
		if prev <= 0 {
			return nil, errors.New("bad id list")
		}
		out = append(out, prev)
		if len(out) > maxRepos {
			return nil, errors.New("too many ids")
		}
		b = b[n:]
	}
	return out, nil
}
