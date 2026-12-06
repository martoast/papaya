//go:build !linux && !darwin

package main

import (
	"errors"
	"os"
)

// openContainedRegular refuses fetch on platforms without O_PATH + /proc/self/fd
// (docs/chat/12-review-resolutions.md Part 6 R4).
func openContainedRegular(string, uint64, uint64, string) (*os.File, error) {
	return nil, errors.New("fetch is not supported on this platform")
}
