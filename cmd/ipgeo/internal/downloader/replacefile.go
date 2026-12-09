//go:build !windows

package downloader

import "os"

// replaceFile atomically replaces destPath with srcPath. On failure the
// destination is left untouched, which callers rely on after validation.
func replaceFile(srcPath, destPath string) error {
	return os.Rename(srcPath, destPath)
}
