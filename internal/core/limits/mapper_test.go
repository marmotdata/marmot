package limits

import (
	"errors"
	"fmt"
	"testing"
)

// storageRefusal stands in for the error a storage layer that enforces a limit raises.
type storageRefusal struct{ limit int64 }

func (e storageRefusal) Error() string { return "storage refused the insert" }

func init() {
	RegisterErrorMapper(func(err error) (*ErrLimitExceeded, bool) {
		var r storageRefusal
		if errors.As(err, &r) {
			return &ErrLimitExceeded{Resource: ResourceAssets, Current: r.limit, Limit: r.limit}, true
		}
		return nil, false
	})
}

// A registered mapper turns a storage refusal, however deeply wrapped, into the limit error, and leaves other errors and nil alone.
func TestAsLimitExceededConsultsRegisteredMappers(t *testing.T) {
	le, ok := AsLimitExceeded(fmt.Errorf("inserting asset: %w", storageRefusal{limit: 7}))
	if !ok || le.Resource != ResourceAssets || le.Limit != 7 {
		t.Fatalf("mapped = %+v, %v; want assets 7 of 7", le, ok)
	}
	if le.Error() != "You have reached the limit of 7 assets for this Marmot instance." {
		t.Fatalf("message = %q", le.Error())
	}
	if _, ok := AsLimitExceeded(errors.New("connection reset")); ok {
		t.Fatal("an unrelated error was taken for a limit")
	}
	if _, ok := AsLimitExceeded(nil); ok {
		t.Fatal("nil was taken for a limit")
	}
	direct := &ErrLimitExceeded{Resource: ResourceUsers, Limit: 2}
	if got, ok := AsLimitExceeded(fmt.Errorf("wrapped: %w", direct)); !ok || got != direct {
		t.Fatal("a wrapped *ErrLimitExceeded is still returned as is")
	}
}
