//go:build darwin

package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// openContainedRegular on macOS, which has neither openat2 nor O_PATH: only
// a file directly in root (relPath one name, as the hub asks for a shared
// file), opened relative to root's descriptor with O_NOFOLLOW (a symlink is
// refused) and O_NONBLOCK (a FIFO cannot hold the open), then kept only if
// fstat says it is a regular file.
func openContainedRegular(root string, rootDev, rootIno uint64, relPath string) (*os.File, error) {
	if root == "" || relPath == "" {
		return nil, errors.New("root and path are required")
	}
	if strings.Contains(relPath, "/") || relPath == "." || relPath == ".." {
		return nil, errors.New("target path must be one name in root on this platform")
	}
	rootFD, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open root %s: %w", root, err)
	}
	defer unix.Close(rootFD)
	var rootSt unix.Stat_t
	if err := unix.Fstat(rootFD, &rootSt); err != nil {
		return nil, fmt.Errorf("fstat root: %w", err)
	}
	if rootDev != 0 && uint64(rootSt.Dev) != rootDev {
		return nil, errors.New("root device mismatch")
	}
	if rootIno != 0 && rootSt.Ino != rootIno {
		return nil, errors.New("root inode mismatch")
	}
	fd, err := unix.Openat(rootFD, relPath, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", relPath, err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("fstat target: %w", err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		unix.Close(fd)
		return nil, errors.New("target is not a regular file")
	}
	// Reads block as usual: O_NONBLOCK only kept the open from waiting.
	if err := unix.SetNonblock(fd, false); err != nil {
		unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), relPath), nil
}
