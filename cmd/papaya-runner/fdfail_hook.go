//go:build papaya_fdfail

package main

import (
	"errors"
	"os"
)

// Test-only build (go build -tags papaya_fdfail): makes descriptor
// sanitization fail as PAPAYA_TEST_FDFAIL says, so a test can prove the
// daemon refuses to start the agent. Release builds never contain this.
//   - "list": no close_range, /dev/fd and the descriptor limit unreadable;
//   - "set": no close_range, and setting close-on-exec fails.
func init() {
	switch os.Getenv("PAPAYA_TEST_FDFAIL") {
	case "list":
		sysFDOps.closeRangeCloexec = nil
		sysFDOps.list = func() ([]int, error) { return nil, errors.New("test: /dev/fd unavailable") }
		sysFDOps.limit = func() (int, error) { return 0, errors.New("test: no descriptor limit") }
	case "set":
		sysFDOps.closeRangeCloexec = nil
		sysFDOps.setfd = func(int, int) error { return errors.New("test: F_SETFD refused") }
	}
}
