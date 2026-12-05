//go:build !linux && !darwin

package main

import (
	"errors"
	"net"
)

// Where the peer of a socket cannot be checked the credential socket is not
// served and the hello does not offer the capability.
const peerCredSupported = false

func peerUID(*net.UnixConn) (int, error) {
	return -1, errors.New("the peer of a socket cannot be checked on this platform")
}
