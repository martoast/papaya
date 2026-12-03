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

// home makes a private HOME for one test.
func home(t *testing.T) string {
	t.Helper()
	h := filepath.Join(t.TempDir(), "home", "dev")
	if err := os.MkdirAll(h, 0o700); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestResolveAgentFoundInPATH(t *testing.T) {
	h := home(t)
	bin := filepath.Join(t.TempDir(), "tools")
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
	for _, s := range []string{"skipped as unsafe", filepath.Join(h, ".local", "bin", "claude") + " (writable by group or others)", "folder " + shared + " is writable by group or others"} {
		if !strings.Contains(err.Error(), s) {
			t.Fatalf("the error %q does not say %q", err, s)
		}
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
	abs := filepath.Join(t.TempDir(), "claude")
	writeExe(t, abs, 0o755)
	if got, err := resolveAgent(abs, "", ""); err != nil || got != abs {
		t.Fatalf("absolute: %q, %v", got, err)
	}
	if _, err := resolveAgent("/nonexistent-papaya-test/claude", "", ""); err == nil || !strings.Contains(err.Error(), "is not an executable file on this machine") {
		t.Fatalf("a missing absolute path: %v", err)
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
