package main

// Finding the agent's executable (16-cutover.md F3).
//
// The hub's launch spec names the agent by its bare name ("claude"). The hub
// reaches the machine over a non-interactive SSH login, whose PATH commonly
// lacks the folders a person's own installs live in: the installers of the
// agents put them in ~/.local/bin or ~/.claude/local and add those to the
// PATH in a shell rc file that a non-interactive login never reads. So the
// runner looks for the agent itself, before it starts it, in a fixed order:
//
//  1. an absolute path in the spec, used as given (the hub chose it);
//  2. PATH as the runner was started with it, exactly as exec.LookPath reads
//     it (unchanged from before: what is on PATH is what the account asked
//     for);
//  3. a short fixed list of places installers use: ~/.local/bin, ~/bin,
//     ~/.claude/local (relative to the runner's HOME), /usr/local/bin and
//     /opt/homebrew/bin. Those are not on the account's PATH, so nothing
//     there was chosen by it: a candidate is taken only when nobody but the
//     account (or root) could have put it there. The file, after symlinks,
//     must be a regular executable owned by the account or root and not
//     writable by group or others, and neither the listed folder nor the
//     file's own folder may be writable by group or others. Anything else
//     is skipped, and the error says so.
//
// No shell is run to find it and no rc file is read: either would run code
// the account keeps for interactive use.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// agentSearchDirs are the places looked in after PATH, "~/" meaning the
// runner's HOME, in this order.
var agentSearchDirs = []string{"~/.local/bin", "~/bin", "~/.claude/local", "/usr/local/bin", "/opt/homebrew/bin"}

// resolveAgent returns the absolute path of the executable to start for the
// spec's argv[0], or an error a person can act on. pathEnv is the PATH to
// search and home the runner's HOME ("" skips the places relative to it).
func resolveAgent(name, pathEnv, home string) (string, error) {
	if name == "" {
		return "", errors.New("the launch spec names no agent executable")
	}
	if filepath.IsAbs(name) {
		return name, nil
	}
	if strings.ContainsRune(name, '/') {
		// A relative path would depend on the working directory.
		return "", fmt.Errorf("the agent executable %q is neither a bare name nor an absolute path", name)
	}
	if p, err := lookPathIn(name, pathEnv); err == nil {
		return p, nil
	}
	var skipped []string
	for _, d := range agentSearchDirs {
		dir, ok := expandHome(d, home)
		if !ok {
			continue
		}
		cand := filepath.Join(dir, name)
		if _, err := os.Lstat(cand); err != nil {
			continue // not there
		}
		if why := unsafeCandidate(dir, cand); why != "" {
			skipped = append(skipped, cand+" ("+why+")")
			continue
		}
		return cand, nil
	}
	msg := fmt.Sprintf("%s was not found on this machine: looked in PATH and %s. Install it, or put it on the PATH of a non-interactive SSH login",
		name, strings.Join(agentSearchDirs, ", "))
	if len(skipped) > 0 {
		msg += "; skipped as unsafe: " + strings.Join(skipped, "; ")
	}
	return "", errors.New(msg)
}

// lookPathIn is exec.LookPath over the given PATH rather than the process's.
// Relative entries are ignored, as exec.LookPath refuses a result from one
// (exec.ErrDot).
func lookPathIn(name, pathEnv string) (string, error) {
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		if found, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
			return found, nil
		}
	}
	return "", exec.ErrNotFound
}

func expandHome(d, home string) (string, bool) {
	rest, ok := strings.CutPrefix(d, "~/")
	if !ok {
		return d, true
	}
	if home == "" || !filepath.IsAbs(home) {
		return "", false
	}
	return filepath.Join(home, rest), true
}

// unsafeCandidate says why cand, found in the listed folder dir, must not be
// started, or "" when it may.
func unsafeCandidate(dir, cand string) string {
	if why := writableByOthers(dir); why != "" {
		return why
	}
	target, err := filepath.EvalSymlinks(cand)
	if err != nil {
		return "cannot resolve: " + err.Error()
	}
	info, err := os.Stat(target)
	if err != nil {
		return err.Error()
	}
	if !info.Mode().IsRegular() {
		return "not a regular file"
	}
	if info.Mode().Perm()&0o111 == 0 {
		return "not executable"
	}
	if info.Mode().Perm()&0o022 != 0 {
		return "writable by group or others"
	}
	if why := ownerNotTrusted(info); why != "" {
		return why
	}
	if parent := filepath.Dir(target); parent != dir {
		if why := writableByOthers(parent); why != "" {
			return why
		}
	}
	return ""
}

// writableByOthers says why dir is not a safe folder to take an executable
// from, or "".
func writableByOthers(dir string) string {
	info, err := os.Stat(dir)
	if err != nil {
		return err.Error()
	}
	if info.Mode().Perm()&0o022 != 0 {
		return "folder " + dir + " is writable by group or others"
	}
	return ""
}

func ownerNotTrusted(info fs.FileInfo) string {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "cannot read its owner"
	}
	if st.Uid != 0 && int(st.Uid) != os.Geteuid() {
		return fmt.Sprintf("owned by uid %d", st.Uid)
	}
	return ""
}

// cmdResolve is `papaya-runner resolve NAME`: it finds NAME as a start would
// and prints {"path": ...}, or fails with the start's own error. The hub
// asks it when a thread is created, so an agent that cannot be found is
// reported before anything is sent.
func cmdResolve(args []string, stdout io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: papaya-runner resolve NAME")
	}
	home, _ := os.UserHomeDir()
	p, err := resolveAgent(args[0], os.Getenv("PATH"), home)
	if err != nil {
		return err
	}
	return writeFrame(stdout, map[string]string{"path": p})
}
