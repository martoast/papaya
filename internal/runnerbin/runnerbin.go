// Package runnerbin locates pre-built papaya-runner binaries for remote target
// platforms so the hub's runner.Client.EnsureBinary can upload the right
// executable without compiling at run time.
package runnerbin

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultDir is the standard directory where the release container image
// stores pre-built papaya-runner binaries.
const DefaultDir = "/usr/local/share/papaya/runners"

// Platform identifies a supported (GOOS, GOARCH) target for papaya-runner.
type Platform struct {
	GOOS   string
	GOARCH string
}

// SupportedPlatforms lists the remote platforms carried by the release image.
var SupportedPlatforms = []Platform{
	{GOOS: "linux", GOARCH: "amd64"},
	{GOOS: "linux", GOARCH: "arm64"},
	{GOOS: "darwin", GOARCH: "arm64"},
}

// NormalizeUname maps raw `uname -s` and `uname -m` strings from a remote
// machine to a supported (goos, goarch) pair, returning a clear error for
// unsupported platforms.
func NormalizeUname(unameS, unameM string) (goos, goarch string, err error) {
	switch strings.ToLower(strings.TrimSpace(unameS)) {
	case "linux":
		goos = "linux"
	case "darwin":
		goos = "darwin"
	default:
		return "", "", fmt.Errorf("runnerbin: unsupported remote OS %q", strings.TrimSpace(unameS))
	}
	switch strings.ToLower(strings.TrimSpace(unameM)) {
	case "x86_64", "amd64":
		goarch = "amd64"
	case "aarch64", "arm64":
		goarch = "arm64"
	default:
		return "", "", fmt.Errorf("runnerbin: unsupported remote arch %q", strings.TrimSpace(unameM))
	}
	if _, err := BinaryName(goos, goarch); err != nil {
		return "", "", err
	}
	return goos, goarch, nil
}

// BinaryName returns the expected filename for a supported (goos, goarch)
// target inside the runners directory, or a clear error if unsupported.
func BinaryName(goos, goarch string) (string, error) {
	osNorm := strings.ToLower(strings.TrimSpace(goos))
	archNorm := strings.ToLower(strings.TrimSpace(goarch))
	for _, p := range SupportedPlatforms {
		if p.GOOS == osNorm && p.GOARCH == archNorm {
			return fmt.Sprintf("papaya-runner-%s-%s", p.GOOS, p.GOARCH), nil
		}
	}
	return "", fmt.Errorf("runnerbin: unsupported runner platform %s/%s (supported: linux/amd64, linux/arm64, darwin/arm64)", osNorm, archNorm)
}

// DirProvider returns a BinaryProvider compatible with
// runner.SSHClientConfig.BinaryProvider that loads pre-built papaya-runner
// binaries from dir (falling back to DefaultDir when dir is empty).
func DirProvider(dir string) func(goos, goarch string) ([]byte, error) {
	if strings.TrimSpace(dir) == "" {
		dir = DefaultDir
	}
	return func(goos, goarch string) ([]byte, error) {
		name, err := BinaryName(goos, goarch)
		if err != nil {
			return nil, err
		}
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("runnerbin: load %s for %s/%s: %w", path, goos, goarch, err)
		}
		if len(data) == 0 {
			return nil, fmt.Errorf("runnerbin: empty binary %s for %s/%s", path, goos, goarch)
		}
		return data, nil
	}
}

// LookupUname maps raw `uname -s` and `uname -m` output from a remote machine
// and loads the matching papaya-runner binary from dir (or DefaultDir if empty).
func LookupUname(dir, unameS, unameM string) ([]byte, error) {
	goos, goarch, err := NormalizeUname(unameS, unameM)
	if err != nil {
		return nil, err
	}
	return DirProvider(dir)(goos, goarch)
}
