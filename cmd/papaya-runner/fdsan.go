package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// Descriptor sanitization before the agent starts (reviews/hotfix-0.4.1-
// 9534efb.md). Whatever this process inherited without close-on-exec (from
// an SSH session, a CI job, the shell that ran start) would pass on to the
// agent, since exec closes only descriptors marked so. Marking them is a
// security boundary, so it fails closed: if it cannot be established, the
// daemon refuses to start and the agent is never spawned.

// maxScanFDs bounds the fallback scan used when the descriptors cannot be
// listed: a soft descriptor limit above it cannot be covered, and refuses.
const maxScanFDs = 1 << 20

// fdOps are the primitives markInheritedCloseOnExec uses; tests replace
// them to make each one fail.
type fdOps struct {
	// closeRangeCloexec marks every descriptor >= first close-on-exec in
	// one checked call (Linux close_range with CLOSE_RANGE_CLOEXEC). Nil
	// where the platform has none; an error means "not available", and the
	// listing path is used instead.
	closeRangeCloexec func(first int) error
	// list returns this process's open descriptors (/dev/fd).
	list func() ([]int, error)
	// limit is the soft descriptor limit: no descriptor is at or above it.
	limit func() (int, error)
	getfd func(fd int) (int, error)
	setfd func(fd, flags int) error
}

// sysFDOps are the real primitives. A test-only build (fdfail_hook.go)
// replaces them.
var sysFDOps = fdOps{
	closeRangeCloexec: platformCloseRangeCloexec,
	list:              listDevFD,
	limit:             nofileLimit,
	getfd:             func(fd int) (int, error) { return unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0) },
	setfd:             func(fd, flags int) error { _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, flags); return err },
}

// markInheritedCloseOnExec marks every open descriptor above stderr
// close-on-exec, and returns an error unless that is established: the
// checked one-call primitive where the platform has it, otherwise every
// listed descriptor set and read back (or, when the listing is unavailable,
// every descriptor below the soft limit). Descriptor 3, the ready pipe,
// stays usable by this process: close-on-exec only keeps it from the agent.
func markInheritedCloseOnExec(o fdOps) error {
	if o.closeRangeCloexec != nil && o.closeRangeCloexec(3) == nil {
		return nil
	}
	fds, err := o.list()
	if err != nil {
		max, lerr := o.limit()
		if lerr != nil {
			return fmt.Errorf("list open descriptors: %v; descriptor limit: %v", err, lerr)
		}
		if max > maxScanFDs {
			return fmt.Errorf("list open descriptors: %v; descriptor limit %d too high to scan", err, max)
		}
		fds = fds[:0]
		for fd := 3; fd < max; fd++ {
			fds = append(fds, fd)
		}
	}
	for _, fd := range fds {
		if fd <= 2 {
			continue
		}
		flags, err := o.getfd(fd)
		if errors.Is(err, unix.EBADF) {
			continue // not open (the listing's own descriptor, now closed)
		}
		if err != nil {
			return fmt.Errorf("descriptor %d: read flags: %w", fd, err)
		}
		if flags&unix.FD_CLOEXEC != 0 {
			continue
		}
		if err := o.setfd(fd, flags|unix.FD_CLOEXEC); err != nil {
			return fmt.Errorf("descriptor %d: set close-on-exec: %w", fd, err)
		}
		got, err := o.getfd(fd)
		if err != nil {
			return fmt.Errorf("descriptor %d: read flags back: %w", fd, err)
		}
		if got&unix.FD_CLOEXEC == 0 {
			return fmt.Errorf("descriptor %d: close-on-exec did not take", fd)
		}
	}
	return nil
}

// listDevFD lists this process's descriptors: /dev/fd on Linux and macOS
// alike.
func listDevFD() ([]int, error) {
	entries, err := os.ReadDir("/dev/fd")
	if err != nil {
		return nil, err
	}
	fds := make([]int, 0, len(entries))
	for _, e := range entries {
		fd, err := strconv.Atoi(e.Name())
		if err != nil {
			return nil, fmt.Errorf("/dev/fd: unexpected entry %q", e.Name())
		}
		fds = append(fds, fd)
	}
	return fds, nil
}

func nofileLimit() (int, error) {
	var r unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &r); err != nil {
		return 0, err
	}
	if r.Cur > maxScanFDs {
		return maxScanFDs + 1, nil
	}
	return int(r.Cur), nil
}
