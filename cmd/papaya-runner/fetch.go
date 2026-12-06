package main

import (
	"errors"
	"fmt"
	"io"
)

// fetchFile opens relPath beneath root (verified against rootDev/rootIno when
// non-zero) without following symlinks or opening non-regular files for I/O
// (docs/chat/12-review-resolutions.md Part 4–6 R4), and copies it to out. A
// file larger than max (when max > 0) is refused before a byte is written.
func fetchFile(root string, rootDev, rootIno uint64, relPath string, max int64, out io.Writer) error {
	f, err := openContainedRegular(root, rootDev, rootIno, relPath)
	if err != nil {
		return err
	}
	defer f.Close()
	if max > 0 {
		fi, err := f.Stat()
		if err != nil {
			return err
		}
		if fi.Size() > max {
			return fmt.Errorf("file is %d bytes, more than the %d allowed", fi.Size(), max)
		}
		// The file may grow while it is copied: never more than max.
		n, err := io.Copy(out, io.LimitReader(f, max+1))
		if err == nil && n > max {
			return errors.New("file grew past the size allowed while it was read")
		}
		return err
	}
	_, err = io.Copy(out, f)
	return err
}
