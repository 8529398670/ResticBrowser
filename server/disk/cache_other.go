//go:build !linux

package disk

import (
	os "os"
)

// ForgetCached does nothing here: only Linux can have the system forget what it
// holds of a file.
func ForgetCached( file *os.File ) {}
