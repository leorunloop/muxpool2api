//go:build unix

package updater

import (
	"os"
	"syscall"
)

// fileOwner returns the file's numeric owner on Unix-like systems.
func fileOwner(info os.FileInfo) (int, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0, false
	}
	return int(st.Uid), true
}
