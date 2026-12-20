package pgfunc

import "github.com/LeanFoundry/pqlite/internal/pgerr"

// Accountant counts the bytes that one statement holds in Go for data that grows with the number of
// rows (plan WP2.6, Part D). Reserve before the allocation and Release when it is freed.
type Accountant struct{ limit, used int64 }

// NewAccountant returns an Accountant that allows limit bytes.
func NewAccountant(limit int64) *Accountant { return &Accountant{limit: limit} }

// Reserve takes n bytes, or returns 53200 and takes nothing when that would pass the limit. A nil Accountant has no limit.
func (a *Accountant) Reserve(n int64) error {
	if a == nil {
		return nil
	}
	if n > a.limit-a.used {
		return pgerr.New(pgerr.OutOfMemory, "out of memory")
	}
	a.used += n
	return nil
}

// Release gives n bytes back.
func (a *Accountant) Release(n int64) {
	if a != nil {
		a.used -= n
	}
}
