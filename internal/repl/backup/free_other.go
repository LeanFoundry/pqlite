//go:build !unix

package backup

// freeBytes is unavailable on this platform.
func freeBytes(string) (uint64, bool) { return 0, false }
