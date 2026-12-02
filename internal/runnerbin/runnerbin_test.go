package runnerbin_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/runnerbin"
)

// TestCrossBuildRunnersVersionMatchAndUnameLookup verifies that:
//   - all three papaya-runner targets (linux/amd64, linux/arm64, darwin/arm64)
//     build with CGO_ENABLED=0 and carry valid ELF / Mach-O headers;
//   - the hub and native runner report the exact same build-stamped version;
//   - LookupUname / DirProvider return the exact right binary per remote
//     `uname -s` / `uname -m` output and fail clearly for unsupported platforms.
func TestCrossBuildRunnersVersionMatchAndUnameLookup(t *testing.T) {
	const stampedVersion = "0.9.9-packtest"
	ldflags := "-s -w -X github.com/martoast/papaya/internal/version.Version=" + stampedVersion

	binDir := t.TempDir()
	built := make(map[string][]byte)

	for _, p := range runnerbin.SupportedPlatforms {
		name, err := runnerbin.BinaryName(p.GOOS, p.GOARCH)
		require.NoError(t, err)
		outPath := filepath.Join(binDir, name)

		cmd := exec.Command("go", "build", "-trimpath", "-ldflags", ldflags, "-o", outPath, "../../cmd/papaya-runner")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+p.GOOS, "GOARCH="+p.GOARCH)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "build papaya-runner %s/%s failed: %s", p.GOOS, p.GOARCH, string(out))

		data, err := os.ReadFile(outPath)
		require.NoError(t, err)
		require.Greater(t, len(data), 1024, "built binary %s should be non-trivial", name)

		switch p.GOOS {
		case "linux":
			require.True(t, bytes.HasPrefix(data, []byte{0x7f, 'E', 'L', 'F'}), "%s must be an ELF binary", name)
		case "darwin":
			// 64-bit Mach-O little-endian magic (0xcffaedfe).
			require.True(t, bytes.HasPrefix(data, []byte{0xcf, 0xfa, 0xed, 0xfe}), "%s must be a Mach-O 64-bit binary", name)
		}
		built[p.GOOS+"/"+p.GOARCH] = data
	}

	// Build the hub binary with the exact same ldflags and verify both hub and
	// native runner report the identical stamped version.
	hubPath := filepath.Join(t.TempDir(), "papaya")
	hubBuild := exec.Command("go", "build", "-trimpath", "-ldflags", ldflags, "-o", hubPath, "../../cmd/papaya")
	hubBuild.Env = append(os.Environ(), "CGO_ENABLED=0")
	hubOut, err := hubBuild.CombinedOutput()
	require.NoError(t, err, "build papaya hub failed: %s", string(hubOut))

	hubVerOut, err := exec.Command(hubPath, "-version").CombinedOutput()
	require.NoError(t, err, "papaya -version failed: %s", string(hubOut))
	require.Equal(t, stampedVersion, strings.TrimSpace(string(hubVerOut)))

	nativeName, err := runnerbin.BinaryName(runtime.GOOS, runtime.GOARCH)
	require.NoError(t, err)
	runnerVerOut, err := exec.Command(filepath.Join(binDir, nativeName), "version").CombinedOutput()
	require.NoError(t, err, "papaya-runner version failed: %s", string(runnerVerOut))
	var vr struct {
		Version string `json:"version"`
		OS      string `json:"os"`
		Arch    string `json:"arch"`
	}
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(runnerVerOut), &vr))
	require.Equal(t, stampedVersion, vr.Version, "runner and hub must report the exact same stamped version")
	require.Equal(t, runtime.GOOS, vr.OS)
	require.Equal(t, runtime.GOARCH, vr.Arch)

	// Verify LookupUname maps remote `uname -s` / `uname -m` strings to the exact right binary.
	unameCases := []struct {
		unameS string
		unameM string
		want   string
	}{
		{"Linux", "x86_64", "linux/amd64"},
		{"Linux\n", "amd64\n", "linux/amd64"},
		{"Linux", "aarch64", "linux/arm64"},
		{"linux", "arm64", "linux/arm64"},
		{"Darwin", "arm64", "darwin/arm64"},
		{"Darwin", "aarch64", "darwin/arm64"},
	}
	for _, tc := range unameCases {
		got, err := runnerbin.LookupUname(binDir, tc.unameS, tc.unameM)
		require.NoError(t, err, "uname %q/%q", tc.unameS, tc.unameM)
		require.Equal(t, built[tc.want], got, "uname %q/%q must return %s binary", tc.unameS, tc.unameM, tc.want)
	}

	// Verify unsupported platforms return a clear error.
	unsupported := []struct {
		unameS string
		unameM string
	}{
		{"Darwin", "x86_64"},
		{"Linux", "armv7l"},
		{"FreeBSD", "amd64"},
		{"MINGW64_NT", "x86_64"},
	}
	for _, tc := range unsupported {
		_, err := runnerbin.LookupUname(binDir, tc.unameS, tc.unameM)
		require.Error(t, err, "unsupported uname %q/%q must fail", tc.unameS, tc.unameM)
		require.Contains(t, err.Error(), "unsupported")
	}

	// Missing directory / missing file returns a clear error.
	_, err = runnerbin.DirProvider(t.TempDir())("linux", "amd64")
	require.Error(t, err)
	require.Contains(t, err.Error(), "papaya-runner-linux-amd64")
}
