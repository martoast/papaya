//go:build !unix

package httpapi

import "errors"

func statDisk(string) (uint64, uint64, error) { return 0, 0, errors.New("not available") }
