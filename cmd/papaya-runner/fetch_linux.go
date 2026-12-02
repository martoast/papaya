//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

const (
	sysOpenat2     = 437       // __NR_openat2 on Linux amd64 and arm64
	oPath          = 0x200000  // O_PATH on Linux amd64 and arm64
	resolveBeneath = 0x08      // RESOLVE_BENEATH
)

type openHow struct {
	Flags   uint64
	Mode    uint64
	Resolve uint64
}

// openContainedRegular implements 12 Part 6 R4 on Linux:
//  1. Open root with O_RDONLY|O_DIRECTORY|O_NOFOLLOW|O_CLOEXEC and verify
//     pinned (dev, ino) when supplied.
//  2. Open relPath beneath root via openat2(O_PATH|O_NOFOLLOW|O_CLOEXEC,
//     RESOLVE_BENEATH) — a metadata handle, never opening a FIFO/device/socket for I/O.
//  3. fstat that O_PATH handle and continue only for a regular file.
//  4. Open /proc/self/fd/<handle> with O_RDONLY|O_CLOEXEC (same kernel object,
//     no second name lookup) and confirm dev+ino+regular-file match.
func openContainedRegular(root string, rootDev, rootIno uint64, relPath string) (*os.File, error) {
	if root == "" || relPath == "" {
		return nil, errors.New("root and path are required")
	}
	if filepath.IsAbs(relPath) || strings.HasPrefix(relPath, "/") {
		return nil, errors.New("target path must be relative to root")
	}

	rootFD, err := syscall.Open(root, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open root %s: %w", root, err)
	}
	defer syscall.Close(rootFD)

	var rootSt syscall.Stat_t
	if err := syscall.Fstat(rootFD, &rootSt); err != nil {
		return nil, fmt.Errorf("fstat root: %w", err)
	}
	if rootDev != 0 && uint64(rootSt.Dev) != rootDev {
		return nil, errors.New("root device mismatch")
	}
	if rootIno != 0 && uint64(rootSt.Ino) != rootIno {
		return nil, errors.New("root inode mismatch")
	}

	cpath, err := syscall.BytePtrFromString(relPath)
	if err != nil {
		return nil, fmt.Errorf("invalid path: %w", err)
	}
	how := openHow{
		Flags:   oPath | syscall.O_NOFOLLOW | syscall.O_CLOEXEC,
		Resolve: resolveBeneath,
	}
	r1, _, errno := syscall.Syscall6(
		sysOpenat2,
		uintptr(rootFD),
		uintptr(unsafe.Pointer(cpath)),
		uintptr(unsafe.Pointer(&how)),
		unsafe.Sizeof(how),
		0, 0,
	)
	if errno != 0 {
		return nil, fmt.Errorf("openat2 %s: %w", relPath, errno)
	}
	pathFD := int(r1)
	defer syscall.Close(pathFD)

	var pathSt syscall.Stat_t
	if err := syscall.Fstat(pathFD, &pathSt); err != nil {
		return nil, fmt.Errorf("fstat target handle: %w", err)
	}
	if pathSt.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return nil, errors.New("target is not a regular file")
	}

	// Open the exact same kernel object via /proc/self/fd/<pathFD> without a
	// second path lookup.
	procPath := fmt.Sprintf("/proc/self/fd/%d", pathFD)
	readFD, err := syscall.Open(procPath, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("reopen target fd: %w", err)
	}

	var readSt syscall.Stat_t
	if err := syscall.Fstat(readFD, &readSt); err != nil {
		syscall.Close(readFD)
		return nil, fmt.Errorf("fstat opened file: %w", err)
	}
	if readSt.Dev != pathSt.Dev || readSt.Ino != pathSt.Ino || readSt.Mode&syscall.S_IFMT != syscall.S_IFREG {
		syscall.Close(readFD)
		return nil, errors.New("target identity changed between classify and open")
	}

	return os.NewFile(uintptr(readFD), relPath), nil
}
