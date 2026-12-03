package main

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/runner"
)

// writeExe makes an executable file at path (its folder created 0700).
func writeExe(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// trustedTemp makes a private folder for one test under the account's own
// home folder. The trusted-executable rule refuses anything under a folder
// other accounts can write to, and the system temp folder (/tmp, sticky and
// world-writable) is one, so the tests' executables cannot live there.
func trustedTemp(t *testing.T) string {
	t.Helper()
	base, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("no home folder to make test files in: %v", err)
	}
	d, err := os.MkdirTemp(base, ".papaya-resolve-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	if err := os.Chmod(d, 0o700); err != nil {
		t.Fatal(err)
	}
	probe := filepath.Join(d, "probe")
	writeExe(t, probe, 0o755)
	if why := trustedExecutable(probe); why != "" {
		t.Fatalf("these tests need a home folder whose folders are this account's or root's and not writable by others: %s", why)
	}
	return d
}

// home makes a private HOME for one test.
func home(t *testing.T) string {
	t.Helper()
	h := filepath.Join(trustedTemp(t), "home", "dev")
	if err := os.MkdirAll(h, 0o700); err != nil {
		t.Fatal(err)
	}
	return h
}

func mkdirMode(t *testing.T, dir string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func TestResolveAgentFoundInPATH(t *testing.T) {
	h := home(t)
	bin := filepath.Join(trustedTemp(t), "tools")
	writeExe(t, filepath.Join(bin, "claude"), 0o755)
	// One in ~/.local/bin too: PATH comes first.
	writeExe(t, filepath.Join(h, ".local", "bin", "claude"), 0o755)
	got, err := resolveAgent("claude", "relative/dir:"+bin, h)
	if err != nil || got != filepath.Join(bin, "claude") {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestResolveAgentFoundInLocalBin(t *testing.T) {
	h := home(t)
	want := filepath.Join(h, ".local", "bin", "claude")
	writeExe(t, want, 0o755)
	got, err := resolveAgent("claude", "/nonexistent-papaya-test", h)
	if err != nil || got != want {
		t.Fatalf("got %q, %v", got, err)
	}
}

// An installer's symlink in ~/.local/bin to the real file elsewhere in HOME
// is followed for the checks; the path that runs is the link's.
func TestResolveAgentFollowsASafeSymlink(t *testing.T) {
	h := home(t)
	target := filepath.Join(h, ".local", "share", "claude", "versions", "2.1.0")
	writeExe(t, target, 0o755)
	link := filepath.Join(h, ".local", "bin", "claude")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	got, err := resolveAgent("claude", "", h)
	if err != nil || got != link {
		t.Fatalf("got %q, %v", got, err)
	}
}

// The layout of a normal per-user install: a home folder of mode 0750 or
// 0755, ~/.local/bin 0755 with the agent a (relative) symlink into
// ~/.local/share/..., and a system bin folder (0755) holding a second
// symlink to the first. Both pass, by name on PATH and by absolute path.
func TestResolveAgentNormalInstallLayoutPasses(t *testing.T) {
	for _, homeMode := range []os.FileMode{0o750, 0o755} {
		h := home(t)
		mkdirMode(t, h, homeMode)
		real := filepath.Join(h, ".local", "share", "claude", "versions", "2.1.0")
		writeExe(t, real, 0o755)
		for _, d := range []string{".local", ".local/share", ".local/share/claude", ".local/share/claude/versions"} {
			mkdirMode(t, filepath.Join(h, d), 0o755)
		}
		userBin := filepath.Join(h, ".local", "bin")
		mkdirMode(t, userBin, 0o755)
		symlink(t, "../share/claude/versions/2.1.0", filepath.Join(userBin, "claude"))
		sysBin := filepath.Join(trustedTemp(t), "usr", "local", "bin")
		mkdirMode(t, sysBin, 0o755)
		symlink(t, filepath.Join(userBin, "claude"), filepath.Join(sysBin, "claude"))

		if got, err := resolveAgent("claude", "", h); err != nil || got != filepath.Join(userBin, "claude") {
			t.Fatalf("home %v, ~/.local/bin: got %q, %v", homeMode, got, err)
		}
		if got, err := resolveAgent("claude", sysBin, ""); err != nil || got != filepath.Join(sysBin, "claude") {
			t.Fatalf("home %v, the system bin folder on PATH: got %q, %v", homeMode, got, err)
		}
		if got, err := resolveAgent(filepath.Join(sysBin, "claude"), "", ""); err != nil {
			t.Fatalf("home %v, by absolute path: got %q, %v", homeMode, got, err)
		}
	}
}

// A candidate anyone else could have replaced is skipped, and the next place
// is looked in: a group-writable file, and a file in a group-writable folder.
func TestResolveAgentSkipsAGroupWritableCandidate(t *testing.T) {
	h := home(t)
	writeExe(t, filepath.Join(h, ".local", "bin", "claude"), 0o775)
	shared := filepath.Join(h, "bin")
	writeExe(t, filepath.Join(shared, "claude"), 0o755)
	if err := os.Chmod(shared, 0o775); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(h, ".claude", "local", "claude")
	writeExe(t, want, 0o755)
	got, err := resolveAgent("claude", "", h)
	if err != nil || got != want {
		t.Fatalf("got %q, %v", got, err)
	}

	if err := os.Remove(want); err != nil {
		t.Fatal(err)
	}
	_, err = resolveAgent("claude", "", h)
	if err == nil {
		t.Fatal("an unsafe candidate was accepted")
	}
	local := filepath.Join(h, ".local", "bin", "claude")
	for _, s := range []string{
		"claude was found on this machine but cannot be started safely: ",
		local + " (" + local + " is writable by group or others (mode -rwxrwxr-x); run chmod go-w " + local + ")",
		filepath.Join(shared, "claude") + " (the folder " + shared + " is writable by group or others (mode -rwxrwxr-x); run chmod go-w " + shared + ", or install the agent elsewhere)",
		"the file and every folder above it must be owned by this account or root and not writable by group or others",
	} {
		if !strings.Contains(err.Error(), s) {
			t.Fatalf("the error %q does not say %q", err, s)
		}
	}
}

// A hit on PATH passes the same rule as any other candidate: a writable file
// on PATH, and a file in a PATH folder writable by others, are skipped and
// the search goes on to the next PATH entry and then the fixed places.
func TestResolveAgentSkipsAnUntrustedPATHCandidate(t *testing.T) {
	h := home(t)
	root := trustedTemp(t)
	writable := filepath.Join(root, "a")
	writeExe(t, filepath.Join(writable, "claude"), 0o757)
	open := filepath.Join(root, "b")
	writeExe(t, filepath.Join(open, "claude"), 0o755)
	mkdirMode(t, open, 0o777)
	want := filepath.Join(h, ".local", "bin", "claude")
	writeExe(t, want, 0o755)
	got, err := resolveAgent("claude", writable+":"+open, h)
	if err != nil || got != want {
		t.Fatalf("got %q, %v", got, err)
	}
	// With nothing trusted, the error names both and why.
	if err := os.Remove(want); err != nil {
		t.Fatal(err)
	}
	_, err = resolveAgent("claude", writable+":"+open, h)
	if err == nil {
		t.Fatal("an untrusted PATH candidate was accepted")
	}
	for _, s := range []string{filepath.Join(writable, "claude") + " (", "is writable by group or others", "the folder " + open + " is writable by group or others"} {
		if !strings.Contains(err.Error(), s) {
			t.Fatalf("the error %q does not say %q", err, s)
		}
	}
}

// The whole chain counts: a candidate whose parent, or grandparent, is
// writable by others is skipped, and so is one under a sticky
// world-writable folder (other accounts can create names there).
func TestResolveAgentChecksEveryFolderAbove(t *testing.T) {
	for _, tc := range []struct {
		name  string
		which string // the folder made unsafe, relative to the root
		mode  os.FileMode
		says  string
	}{
		{"parent writable by others", "g/p", 0o757, "is writable by group or others"},
		{"grandparent writable by others", "g", 0o777, "is writable by group or others"},
		{"grandparent group-writable", "g", 0o775, "is writable by group or others"},
		{"sticky world-writable grandparent", "g", 0o777 | os.ModeSticky, "shared with every account (sticky and world-writable)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := trustedTemp(t)
			exe := filepath.Join(root, "g", "p", "claude")
			writeExe(t, exe, 0o755)
			mkdirMode(t, filepath.Join(root, "g"), 0o755)
			mkdirMode(t, filepath.Join(root, "g", "p"), 0o755)
			bad := filepath.Join(root, tc.which)
			if err := os.Chmod(bad, tc.mode); err != nil {
				t.Fatal(err)
			}
			_, err := resolveAgent("claude", filepath.Dir(exe), "")
			if err == nil {
				t.Fatal("accepted")
			}
			if !strings.Contains(err.Error(), "the folder "+bad+" is ") || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("the error %q does not name %s as %q", err, bad, tc.says)
			}
			if _, err := resolveAgent(exe, "", ""); err == nil || !strings.Contains(err.Error(), exe+" cannot be started: the folder "+bad) {
				t.Fatalf("by absolute path: %v", err)
			}
		})
	}
}

// Symlinks are followed and every folder the resolution passes through is
// checked: a link in a trusted folder pointing into a folder writable by
// others is refused, and so is a link sitting in such a folder that points
// at a trusted file (whoever can write its folder can replace the link), and
// a chain of links whose middle hop is in such a folder.
func TestResolveAgentSymlinkIntoAnUntrustedFolder(t *testing.T) {
	root := trustedTemp(t)
	untrusted := filepath.Join(root, "shared")
	mkdirMode(t, untrusted, 0o777)
	trusted := filepath.Join(root, "safe")
	mkdirMode(t, trusted, 0o755)

	writeExe(t, filepath.Join(untrusted, "real"), 0o755)
	symlink(t, filepath.Join(untrusted, "real"), filepath.Join(trusted, "into"))
	writeExe(t, filepath.Join(trusted, "real"), 0o755)
	symlink(t, filepath.Join(trusted, "real"), filepath.Join(untrusted, "hop"))
	symlink(t, filepath.Join(untrusted, "hop"), filepath.Join(trusted, "chain"))
	symlink(t, filepath.Join(trusted, "real"), filepath.Join(untrusted, "fromhere"))

	for _, p := range []string{filepath.Join(trusted, "into"), filepath.Join(trusted, "chain"), filepath.Join(untrusted, "fromhere")} {
		why := trustedExecutable(p)
		if !strings.Contains(why, "the folder "+untrusted+" is writable by group or others") {
			t.Fatalf("%s: %q", p, why)
		}
	}
	if why := trustedExecutable(filepath.Join(trusted, "real")); why != "" {
		t.Fatalf("the trusted file itself: %q", why)
	}
	// A link loop is refused, not followed for ever.
	symlink(t, filepath.Join(trusted, "loop2"), filepath.Join(trusted, "loop1"))
	symlink(t, filepath.Join(trusted, "loop1"), filepath.Join(trusted, "loop2"))
	if why := trustedExecutable(filepath.Join(trusted, "loop1")); !strings.Contains(why, "too many symbolic links") {
		t.Fatalf("a loop: %q", why)
	}
}

// A file or folder owned by another account is refused (root can make one).
func TestResolveAgentRefusesAnotherAccountsFile(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("making a file owned by another account needs root")
	}
	root := trustedTemp(t)
	exe := filepath.Join(root, "d", "claude")
	writeExe(t, exe, 0o755)
	mkdirMode(t, filepath.Dir(exe), 0o755)
	if err := os.Chown(exe, 4242, 4242); err != nil {
		t.Fatal(err)
	}
	if why := trustedExecutable(exe); why != exe+" is owned by uid 4242, not by this account or root" {
		t.Fatalf("a file: %q", why)
	}
	if err := os.Chown(exe, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(filepath.Dir(exe), 4242, 4242); err != nil {
		t.Fatal(err)
	}
	if why := trustedExecutable(exe); why != "the folder "+filepath.Dir(exe)+" is owned by uid 4242, not by this account or root" {
		t.Fatalf("a folder: %q", why)
	}
}

func TestResolveAgentNotFoundSaysWhereItLooked(t *testing.T) {
	h := home(t)
	_, err := resolveAgent("claude", "/nonexistent-papaya-test", h)
	want := "claude was not found on this machine: looked in PATH and ~/.local/bin, ~/bin, ~/.claude/local, /usr/local/bin, /opt/homebrew/bin. Install it, or put it on the PATH of a non-interactive SSH login"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v, want %q", err, want)
	}
}

func TestResolveAgentAbsoluteAndBadNames(t *testing.T) {
	abs := filepath.Join(trustedTemp(t), "claude")
	writeExe(t, abs, 0o755)
	if got, err := resolveAgent(abs, "", ""); err != nil || got != abs {
		t.Fatalf("absolute: %q, %v", got, err)
	}
	if _, err := resolveAgent("/nonexistent-papaya-test/claude", "", ""); err == nil ||
		err.Error() != "/nonexistent-papaya-test/claude was not found on this machine" {
		t.Fatalf("a missing absolute path: %v", err)
	}
	// An absolute path in the spec passes the same rule as a found one.
	writable := filepath.Join(trustedTemp(t), "claude")
	writeExe(t, writable, 0o775)
	if _, err := resolveAgent(writable, "", ""); err == nil || !strings.Contains(err.Error(), "is writable by group or others") {
		t.Fatalf("a writable absolute path: %v", err)
	}
	for _, bad := range []string{"", "./claude", "bin/claude"} {
		if _, err := resolveAgent(bad, "/usr/bin", ""); err == nil {
			t.Fatalf("%q was accepted", bad)
		}
	}
}

// A start by bare name with a PATH that lacks the agent finds it in
// ~/.local/bin, runs it, and its start record names the path that ran; with
// the agent nowhere, the daemon refuses with the message and starts nothing.
func TestDaemonStartsTheResolvedAgentAndRecordsIt(t *testing.T) {
	h := home(t)
	agentPath := filepath.Join(h, ".local", "bin", "papaya-test-agent")
	writeExe(t, agentPath, 0o755)
	if err := os.WriteFile(agentPath, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", h)
	t.Setenv("PATH", "/nonexistent-papaya-test:/bin:/usr/bin")

	parent, dir := makePrivateThreadDir(t)
	ready := make(chan Meta, 1)
	done := make(chan error, 1)
	go func() {
		done <- runDaemon(daemonConfig{
			threadDir:       dir,
			ancestorStopDir: parent,
			spec:            runner.Spec{Thread: "t_resolve", Agent: "fake", Argv: []string{"papaya-test-agent"}, Cwd: dir},
			intWait:         200 * time.Millisecond,
			termWait:        200 * time.Millisecond,
			readyNotify:     func(m Meta) { ready <- m },
		})
	}()
	var m Meta
	select {
	case m = <-ready:
	case err := <-done:
		t.Fatalf("the daemon ended: %v", err)
	}
	c := dialRunnerSock(t, dir)
	r := bufio.NewReader(c)
	if err := writeFrame(c, sockHello{Kind: "attach", Gen: 1, After: 0}); err != nil {
		t.Fatal(err)
	}
	var start runner.Event
	for {
		f := readFrame(t, r)
		if f.Kind == "synced" {
			break
		}
		var ev runner.Event
		if f.Kind == "line" && f.Src == runner.SrcRunner && json.Unmarshal(f.Line, &ev) == nil && ev.Event == runner.EventStart {
			start = ev
		}
	}
	if start.Proc != m.Proc || start.Exe != agentPath {
		t.Fatalf("the start record %+v, want proc %s and exe %s", start, m.Proc, agentPath)
	}
	if err := writeFrame(c, runner.HubFrame{Kind: "stop", Force: true}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// Nowhere to be found: refused before anything starts.
	if err := os.Remove(agentPath); err != nil {
		t.Fatal(err)
	}
	_, dir2 := makePrivateThreadDir(t)
	err := runDaemon(daemonConfig{
		threadDir:       dir2,
		ancestorStopDir: filepath.Dir(dir2),
		spec:            runner.Spec{Thread: "t_resolve2", Agent: "fake", Argv: []string{"papaya-test-agent"}, Cwd: dir2},
		readyNotify:     func(Meta) { t.Error("the daemon reported ready") },
	})
	if err == nil || !strings.HasPrefix(err.Error(), "papaya-test-agent was not found on this machine: looked in PATH and ~/.local/bin") {
		t.Fatalf("got %v", err)
	}
}
