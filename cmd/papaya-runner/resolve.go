package main

// Finding the agent's executable (16-cutover.md F3) and deciding whether it
// may be started (reviews/chat-wire-d039b30.md, blocking 2).
//
// The hub's launch spec names the agent by its bare name ("claude"). The hub
// reaches the machine over a non-interactive SSH login, whose PATH commonly
// lacks the folders a person's own installs live in: the installers of the
// agents put them in ~/.local/bin or ~/.claude/local and add those to the
// PATH in a shell rc file that a non-interactive login never reads. So the
// runner looks for the agent itself, before it starts it, in a fixed order:
//
//  1. an absolute path in the spec;
//  2. each absolute entry of PATH as the runner was started with it, in
//     order (relative entries are ignored, as exec.LookPath refuses them);
//  3. a short fixed list of places installers use (runner.AgentSearchDirs:
//     ~/.local/bin, ~/bin, ~/.claude/local relative to the runner's HOME,
//     /usr/local/bin and /opt/homebrew/bin).
//
// Every candidate, wherever it was found, must pass the same trusted-
// executable rule (trustedExecutable) before it is taken: it is started with
// the account's full authority (and, in full access, unattended), so nobody
// but the account or root may have been able to put it there or change it.
// A candidate that fails is skipped, its reason remembered, and the search
// goes on; when nothing passes, the error lists what was found and why each
// was refused. The hub's readiness probe asks this same code (papaya-runner
// resolve), so readiness and launch cannot disagree.
//
// No shell is run to find it and no rc file is read: either would run code
// the account keeps for interactive use.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/martoast/papaya/internal/runner"
)

// resolveAgent returns the absolute path of the executable to start for the
// spec's argv[0], or an error a person can act on. pathEnv is the PATH to
// search and home the runner's HOME ("" skips the places relative to it).
// The path returned is the candidate as found (a symlink stays a symlink, so
// a program that looks at its own argv[0] sees its install path); the whole
// chain it resolves through was checked.
func resolveAgent(name, pathEnv, home string) (string, error) {
	if name == "" {
		return "", errors.New("the launch spec names no agent executable")
	}
	if filepath.IsAbs(name) {
		// The hub chose it, but it must be as trustworthy as one found.
		if _, err := os.Lstat(name); errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("%s was not found on this machine", name)
		}
		if why := trustedExecutable(name); why != "" {
			return "", fmt.Errorf("%s cannot be started: %s", name, why)
		}
		return name, nil
	}
	if strings.ContainsRune(name, '/') {
		// A relative path would depend on the working directory.
		return "", fmt.Errorf("the agent executable %q is neither a bare name nor an absolute path", name)
	}
	var dirs []string
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir != "" && filepath.IsAbs(dir) {
			dirs = append(dirs, dir)
		}
	}
	for _, d := range runner.AgentSearchDirs {
		if dir, ok := expandHome(d, home); ok {
			dirs = append(dirs, dir)
		}
	}
	var refused []string
	seen := map[string]bool{}
	for _, dir := range dirs {
		cand := filepath.Join(dir, name)
		if seen[cand] {
			continue
		}
		seen[cand] = true
		if _, err := os.Lstat(cand); err != nil {
			continue // not there
		}
		if why := trustedExecutable(cand); why != "" {
			refused = append(refused, cand+" ("+why+")")
			continue
		}
		return cand, nil
	}
	msg := runner.AgentNotFound(name)
	if len(refused) > 0 {
		msg = name + " was found on this machine but cannot be started safely: " + strings.Join(refused, "; ") +
			". Papaya starts only an executable that no other account could have replaced: the file and every folder above it must be owned by this account or root and not writable by group or others"
	}
	return "", errors.New(msg)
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

// maxLinks bounds the symlinks followed resolving one candidate, as the
// kernel's own limit does (ELOOP).
const maxLinks = 40

// trustedExecutable is the one trusted-executable rule. It says why the
// absolute path p must not be started, or "" when it may.
//
// p is resolved one component at a time from the root, following every
// symlink met (in a folder of the path or at its end) in place, as the
// kernel would. Every folder the resolution passes through must be owned by
// this account or root and not writable by group or others; a world-writable
// folder with the sticky bit (such as /tmp) is refused too, since its other
// users can still create names in it. The folder holding each symlink is one
// of those folders, so a link, and every hop of a chain of links, can only
// have been placed by the account or root; a link's own mode and owner are
// not consulted (they grant nothing: replacing a link needs write access to
// its folder). The final target must be a regular file, executable, owned by
// this account or root, and not writable by group or others.
//
// A home folder of mode 0750 or 0755 passes; nothing requires 0700.
func trustedExecutable(p string) string {
	if !filepath.IsAbs(p) {
		return "not an absolute path"
	}
	if why := trustedDir("/"); why != "" {
		return why
	}
	resolved := "/"
	pending := splitPath(p)
	links := 0
	for len(pending) > 0 {
		c := pending[0]
		pending = pending[1:]
		switch c {
		case "", ".":
			continue
		case "..":
			// resolved has no symlinks in it, so its parent is the real one.
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, c)
		info, err := os.Lstat(next)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return next + " does not exist"
			}
			return "cannot inspect " + next + ": " + err.Error()
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			links++
			if links > maxLinks {
				return "too many symbolic links (a loop?)"
			}
			target, err := os.Readlink(next)
			if err != nil {
				return "cannot read the link " + next + ": " + err.Error()
			}
			if filepath.IsAbs(target) {
				resolved = "/"
			}
			pending = append(splitPath(target), pending...)
			continue
		}
		if len(pending) > 0 && !onlyDots(pending) {
			if !info.IsDir() {
				return next + " is not a folder"
			}
			if why := trustedDir(next); why != "" {
				return why
			}
			resolved = next
			continue
		}
		// The end of the path (possibly followed by "." components).
		if why := trustedFile(next, info); why != "" {
			return why
		}
		return ""
	}
	return p + " is a folder, not an executable file"
}

func splitPath(p string) []string { return strings.Split(p, "/") }

func onlyDots(cs []string) bool {
	for _, c := range cs {
		if c != "" && c != "." {
			return false
		}
	}
	return true
}

// trustedDir says why the folder dir (already resolved, no symlinks) must
// not hold, or lead to, an executable that is started, or "".
func trustedDir(dir string) string {
	info, err := os.Stat(dir)
	if err != nil {
		return "cannot inspect the folder " + dir + ": " + err.Error()
	}
	if why := ownerNotTrusted(info); why != "" {
		return "the folder " + dir + " is " + why
	}
	if perm := info.Mode().Perm(); perm&0o022 != 0 {
		what := "writable by group or others"
		if info.Mode()&fs.ModeSticky != 0 && perm&0o002 != 0 {
			what = "shared with every account (sticky and world-writable)"
		}
		return fmt.Sprintf("the folder %s is %s (mode %s); run chmod go-w %s, or install the agent elsewhere", dir, what, info.Mode().Perm(), dir)
	}
	return ""
}

// trustedFile says why the final target p (not a symlink) must not be
// started, or "".
func trustedFile(p string, info fs.FileInfo) string {
	if !info.Mode().IsRegular() {
		return p + " is not a regular file"
	}
	perm := info.Mode().Perm()
	if perm&0o111 == 0 {
		return p + " is not executable"
	}
	if why := ownerNotTrusted(info); why != "" {
		return p + " is " + why
	}
	if perm&0o022 != 0 {
		return fmt.Sprintf("%s is writable by group or others (mode %s); run chmod go-w %s", p, perm, p)
	}
	return ""
}

// ownerNotTrusted says whose a file or folder is when it is neither this
// account's (the effective uid) nor root's, or "".
func ownerNotTrusted(info fs.FileInfo) string {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "of an owner that cannot be read"
	}
	if st.Uid != 0 && int(st.Uid) != os.Geteuid() {
		return fmt.Sprintf("owned by uid %d, not by this account or root", st.Uid)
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
