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

// TestUnameMappingAndDirProvider is an always-on fast unit test covering
// remote `uname -s` / `uname -m` normalization, DirProvider / LookupUname
// lookup, unsupported platforms, and missing/empty files.
func TestUnameMappingAndDirProvider(t *testing.T) {
	binDir := t.TempDir()
	want := map[string][]byte{
		"linux/amd64":  []byte("fake-elf-linux-amd64"),
		"linux/arm64":  []byte("fake-elf-linux-arm64"),
		"darwin/arm64": []byte("fake-macho-darwin-arm64"),
	}
	for _, p := range runnerbin.SupportedPlatforms {
		name, err := runnerbin.BinaryName(p.GOOS, p.GOARCH)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(binDir, name), want[p.GOOS+"/"+p.GOARCH], 0o700))
	}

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
		require.Equal(t, want[tc.want], got, "uname %q/%q must return %s binary", tc.unameS, tc.unameM, tc.want)
	}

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

	// Missing file returns a clear error naming the expected binary.
	_, err := runnerbin.DirProvider(t.TempDir())("linux", "amd64")
	require.Error(t, err)
	require.Contains(t, err.Error(), "papaya-runner-linux-amd64")

	// Empty file is rejected.
	emptyDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(emptyDir, "papaya-runner-linux-amd64"), nil, 0o700))
	_, err = runnerbin.DirProvider(emptyDir)("linux", "amd64")
	require.Error(t, err)
	require.Contains(t, err.Error(), "empty binary")
}

// TestCrossBuildRunnersVersionMatchAndUnameLookup cross-compiles all three
// papaya-runner targets (linux/amd64, linux/arm64, darwin/arm64) plus the hub
// binary (cmd/papaya) with CGO_ENABLED=0 and an identical stamped version.
//
// Because building cmd/papaya (tailscale.com + gVisor) takes ~2-3 minutes on
// small hosts, this test is gated behind PAPAYA_TEST_CROSSBUILD=1 and skipped
// under -short. Run it explicitly with:
//
//	PAPAYA_TEST_CROSSBUILD=1 go test -count=1 -timeout 5m -v ./internal/runnerbin/...
func TestCrossBuildRunnersVersionMatchAndUnameLookup(t *testing.T) {
	if testing.Short() || os.Getenv("PAPAYA_TEST_CROSSBUILD") != "1" {
		t.Skip("set PAPAYA_TEST_CROSSBUILD=1 (without -short) to run full cross-build version test")
	}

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

	for _, p := range runnerbin.SupportedPlatforms {
		got, err := runnerbin.DirProvider(binDir)(p.GOOS, p.GOARCH)
		require.NoError(t, err)
		require.Equal(t, built[p.GOOS+"/"+p.GOARCH], got)
	}
}
