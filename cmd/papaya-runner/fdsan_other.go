//go:build !linux

package main

// platformCloseRangeCloexec: no one-call primitive here (macOS); the caller
// lists /dev/fd and checks each descriptor.
var platformCloseRangeCloexec func(first int) error
