//go:build windows

package updater

import "os"

// fileOwner is unavailable on Windows; ownership falls back to mode checks.
func fileOwner(os.FileInfo) (int, bool) { return 0, false }
