// Package version holds the build-stamped version shared identically by the
// papaya hub and papaya-runner so EnsureBinary's version check matches.
package version

// Version is stamped at build time via:
//
//	-ldflags="-X github.com/martoast/papaya/internal/version.Version=<ver>"
//
// Defaults to "0.1.0" for local/dev builds.
var Version = "0.1.0"
