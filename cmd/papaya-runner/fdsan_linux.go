package main

import (
	"math"

	"golang.org/x/sys/unix"
)

// platformCloseRangeCloexec is close_range(first, ~0, CLOSE_RANGE_CLOEXEC):
// Linux 5.11 and later. An older kernel answers ENOSYS or EINVAL, and the
// caller falls back to listing.
func platformCloseRangeCloexec(first int) error {
	return unix.CloseRange(uint(first), math.MaxUint32, unix.CLOSE_RANGE_CLOEXEC)
}
