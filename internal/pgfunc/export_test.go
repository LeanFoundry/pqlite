package pgfunc

import "slices"

// RegisteredOIDs returns the OIDs of every registered function, in order.
func RegisteredOIDs() []int32 {
	out := make([]int32, len(registry))
	for i, e := range registry {
		out[i] = e.oid
	}
	return out
}

// SwapRegistry empties the registry and returns the function that puts it back.
func SwapRegistry() (restore func()) {
	saved := slices.Clone(registry)
	registry = nil
	return func() { registry = saved }
}

// FormatG is formatG.
var FormatG = formatG
