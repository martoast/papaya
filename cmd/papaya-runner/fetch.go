package main

import (
	"io"
)

// fetchFile opens relPath beneath root (verified against rootDev/rootIno when
// non-zero) without following symlinks or opening non-regular files for I/O
// (docs/chat/12-review-resolutions.md Part 4–6 R4).
func fetchFile(root string, rootDev, rootIno uint64, relPath string, out io.Writer) error {
	f, err := openContainedRegular(root, rootDev, rootIno, relPath)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(out, f)
	return err
}
