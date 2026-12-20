//go:build unix

package backup

import "syscall"

// freeBytes returns the bytes available to unprivileged writers on the
// volume that holds dir.
func freeBytes(dir string) (uint64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, false
	}
	return uint64(st.Bavail) * uint64(st.Bsize), true // field types differ by platform
}
