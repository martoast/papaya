//go:build !darwin

package main

import "time"

// hostBootTime: Linux tells boots apart by id (Meta.BootID).
func hostBootTime() time.Time { return time.Time{} }
