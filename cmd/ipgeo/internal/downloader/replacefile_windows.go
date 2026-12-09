//go:build windows

package downloader

import "golang.org/x/sys/windows"

// replaceFile atomically replaces destPath with srcPath. MOVEFILE_WRITE_THROUGH
// makes the rename durable before success is reported; os.Rename does not
// guarantee that on Windows. On failure the destination is left untouched.
func replaceFile(srcPath, destPath string) error {
	src, err := windows.UTF16PtrFromString(srcPath)
	if err != nil {
		return err
	}
	dest, err := windows.UTF16PtrFromString(destPath)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(src, dest, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}
