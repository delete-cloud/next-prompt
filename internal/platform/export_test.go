package platform

import "os"

// CountPrivateTempFiles instruments the shared creation path for the external store test.
func CountPrivateTempFiles() (count *int, restore func()) {
	original := createPrivateTempFileFn
	count = new(int)
	createPrivateTempFileFn = func(dir, prefix string) (*os.File, error) {
		(*count)++
		return original(dir, prefix)
	}
	return count, func() { createPrivateTempFileFn = original }
}
