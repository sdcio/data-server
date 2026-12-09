package types

import (
	"cmp"
	"math"
	"strings"
)

// Precedence ranks competing values for the same path. The lower priority
// value wins; on equal priority the older timestamp wins, so a value that is
// already in place is not taken over by a later intent of the same priority.
// The owner name makes the order total when timestamps are equal or unknown (0).
type Precedence struct {
	Priority  int32
	Timestamp int64
	Owner     string
}

// LowestPrecedence ranks below the Precedence of any stored value.
var LowestPrecedence = Precedence{Priority: math.MaxInt32, Timestamp: math.MaxInt64}

// Compare returns a negative number if p wins over o, a positive number if o
// wins over p, and zero if both are equal.
func (p Precedence) Compare(o Precedence) int {
	if c := cmp.Compare(p.Priority, o.Priority); c != 0 {
		return c
	}
	if c := cmp.Compare(p.Timestamp, o.Timestamp); c != 0 {
		return c
	}
	return strings.Compare(p.Owner, o.Owner)
}

// Wins reports whether p takes precedence over o.
func (p Precedence) Wins(o Precedence) bool {
	return p.Compare(o) < 0
}
