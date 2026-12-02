// Package gitx implements git checkpoints, per-turn diffs, and safe revert
// over SSH exec channels (docs/chat/07-git.md). Each operation runs as one
// shell script over sshx.OpenExec (one round trip) and never touches the
// user's branch, real staging index, or commit history during checkpoints.
package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/sshx"
)

const (
	// PhaseBefore, PhaseAfter, and PhasePreRevert are the allowed checkpoint phases.
	PhaseBefore    = "before"
	PhaseAfter     = "after"
	PhasePreRevert = "pre-revert"

	defaultCheckpointTimeout = 5 * time.Second
	defaultOpTimeout         = 30 * time.Second
	maxPatchBytes            = 8 << 20 // 8 MiB cap on diff patch output
	exitNotGitRepo           = 42
	exitBadRef               = 43
	exitWorkspaceMismatch    = 44
	exitCheckpointFailed     = 45
)

var (
	// ErrNotGitRepo is returned when cwd is not inside a git work tree.
	ErrNotGitRepo = errors.New("gitx: not a git repository")
	// ErrInvalidArg is returned when a thread id, phase, ref, oid, or path is invalid.
	ErrInvalidArg = errors.New("gitx: invalid argument")
	// ErrRevertUnsafe is returned when revert is refused (e.g., another live
	// thread shares the same canonical checkout).
	ErrRevertUnsafe = errors.New("gitx: revert refused")
	// ErrWorkspaceChanged is returned when cwd resolves to a different canonical
	// repository or git directory than the one approved at preview time.
	ErrWorkspaceChanged = errors.New("gitx: workspace identity changed since preview")
	// ErrRevertInProgress is returned when a revert currently holds exclusive
	// access to the canonical workspace.
	ErrRevertInProgress = errors.New("gitx: revert in progress for workspace")
	// ErrRevertOutcomeUnknown is returned when the connection drops or the
	// command fails after handing off the mutation-capable revert script without
	// positive proof of pre-mutation failure; the safety ref is preserved and
	// returned alongside this error for reconciliation.
	ErrRevertOutcomeUnknown = errors.New("gitx: revert outcome unknown; reconcile from safety checkpoint")
	// ErrRefNotFound is returned when a target ref/commit does not exist in the repo.
	ErrRefNotFound = errors.New("gitx: ref not found")

	safeThreadIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	safeRefRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9/_.-]{0,255}$`)
	safeOIDRe      = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
)

// WorkspaceGuard enforces canonical workspace exclusion shared between thread
// start and git revert. Callers pass the canonical git repository root (from
// Client.CanonicalRoot) together with the target host so symlinks and
// subdirectories of the same checkout serialize on one key.
type WorkspaceGuard struct {
	mu     sync.Mutex
	spaces map[workspaceKey]*workspaceState
}

type workspaceKey struct {
	host          string
	canonicalRoot string
}

type workspaceState struct {
	threads      map[string]int
	revertActive bool
}

// NewWorkspaceGuard creates a shared workspace exclusion guard.
func NewWorkspaceGuard() *WorkspaceGuard {
	return &WorkspaceGuard{spaces: make(map[workspaceKey]*workspaceState)}
}

// AcquireThread registers a live thread in (host, canonicalRoot). It fails with
// ErrRevertInProgress if a revert currently holds exclusive access to that
// workspace. Call the returned release function when the thread stops.
func (g *WorkspaceGuard) AcquireThread(host, canonicalRoot, threadID string) (func(), error) {
	if canonicalRoot == "" || threadID == "" {
		return nil, fmt.Errorf("%w: canonicalRoot and threadID are required", ErrInvalidArg)
	}
	key := workspaceKey{host: host, canonicalRoot: canonicalRoot}
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.spaces[key]
	if st == nil {
		st = &workspaceState{threads: make(map[string]int)}
		g.spaces[key] = st
	}
	if st.revertActive {
		return nil, fmt.Errorf("%w: %s:%s", ErrRevertInProgress, host, canonicalRoot)
	}
	st.threads[threadID]++
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			cur := g.spaces[key]
			if cur == nil {
				return
			}
			if cur.threads[threadID] <= 1 {
				delete(cur.threads, threadID)
			} else {
				cur.threads[threadID]--
			}
			if len(cur.threads) == 0 && !cur.revertActive {
				delete(g.spaces, key)
			}
		})
	}, nil
}

// AcquireExclusiveRevert claims exclusive revert access to (host, canonicalRoot)
// on behalf of allowedThreadID. It fails with ErrRevertInProgress if another
// revert is active, or ErrRevertUnsafe if any other thread is active in the
// same canonical workspace. While held, AcquireThread on that workspace fails
// with ErrRevertInProgress.
func (g *WorkspaceGuard) AcquireExclusiveRevert(host, canonicalRoot, allowedThreadID string) (func(), error) {
	if canonicalRoot == "" {
		return nil, fmt.Errorf("%w: canonicalRoot is required", ErrInvalidArg)
	}
	key := workspaceKey{host: host, canonicalRoot: canonicalRoot}
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.spaces[key]
	if st == nil {
		st = &workspaceState{threads: make(map[string]int)}
		g.spaces[key] = st
	}
	if st.revertActive {
		return nil, fmt.Errorf("%w: %s:%s", ErrRevertInProgress, host, canonicalRoot)
	}
	for tid := range st.threads {
		if tid != allowedThreadID {
			return nil, fmt.Errorf("%w: thread %s is active in workspace %s", ErrRevertUnsafe, tid, canonicalRoot)
		}
	}
	st.revertActive = true
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			cur := g.spaces[key]
			if cur == nil {
				return
			}
			cur.revertActive = false
			if len(cur.threads) == 0 {
				delete(g.spaces, key)
			}
		})
	}, nil
}

// Target identifies the remote host and SSH user where git commands run.
type Target struct {
	Host string
	User string
}

// TransportAcquirer acquires an authenticated, identity-verified *ssh.Client
// for a Target so callers (such as B7) can enforce verified transports.
type TransportAcquirer interface {
	Acquire(ctx context.Context, t Target) (*ssh.Client, func(), error)
}

type poolAcquirer struct {
	pool *sshx.Pool
}

func (p poolAcquirer) Acquire(ctx context.Context, t Target) (*ssh.Client, func(), error) {
	return p.pool.Acquire(ctx, t.Host, t.User)
}

// Config configures a gitx Client.
type Config struct {
	Acquirer          TransportAcquirer
	Pool              *sshx.Pool
	Guard             *WorkspaceGuard // optional; shared with thread start
	CheckpointTimeout time.Duration   // default 5 s (07-git.md §7.1)
	OpTimeout         time.Duration   // default 30 s
}

// Client runs git checkpoint, diff, and revert scripts over sshx.OpenExec.
type Client struct {
	cfg               Config
	acquirer          TransportAcquirer
	guard             *WorkspaceGuard
	onRevertLocked    func() // test hook called while exclusive revert lock is held
	beforeMarkersHook string // test-only shell snippet injected before __PAPAYA_SAFETY_OID__
	afterMutatingHook string // test-only shell snippet injected after __PAPAYA_MUTATING__
}

// NewClient constructs a gitx Client backed by cfg.Acquirer (or cfg.Pool when
// cfg.Acquirer is nil).
func NewClient(cfg Config) (*Client, error) {
	acquirer := cfg.Acquirer
	if acquirer == nil {
		if cfg.Pool == nil {
			return nil, errors.New("gitx: TransportAcquirer or sshx.Pool is required")
		}
		acquirer = poolAcquirer{pool: cfg.Pool}
	}
	guard := cfg.Guard
	if guard == nil {
		guard = NewWorkspaceGuard()
	}
	if cfg.CheckpointTimeout <= 0 {
		cfg.CheckpointTimeout = defaultCheckpointTimeout
	}
	if cfg.OpTimeout <= 0 {
		cfg.OpTimeout = defaultOpTimeout
	}
	return &Client{cfg: cfg, acquirer: acquirer, guard: guard}, nil
}

// Guard returns the WorkspaceGuard used by this client so thread-start callers
// can share the same canonical workspace exclusion.
func (c *Client) Guard() *WorkspaceGuard { return c.guard }

func validateOID(oid string) error {
	if !safeOIDRe.MatchString(oid) {
		return fmt.Errorf("%w: invalid commit oid %q (must be 40-char hex)", ErrInvalidArg, oid)
	}
	return nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func validateThreadID(id string) error {
	if !safeThreadIDRe.MatchString(id) || strings.Contains(id, "..") {
		return fmt.Errorf("%w: invalid thread id %q", ErrInvalidArg, id)
	}
	return nil
}

func validateRef(ref string) error {
	if !safeRefRe.MatchString(ref) || strings.Contains(ref, "..") || strings.HasPrefix(ref, "-") {
		return fmt.Errorf("%w: invalid git ref %q", ErrInvalidArg, ref)
	}
	return nil
}

func validatePhase(phase string) error {
	switch phase {
	case PhaseBefore, PhaseAfter, PhasePreRevert:
		return nil
	default:
		return fmt.Errorf("%w: invalid checkpoint phase %q", ErrInvalidArg, phase)
	}
}

func checkpointRef(threadID string, runOrdinal int, phase string) string {
	return fmt.Sprintf("refs/papaya/checkpoints/%s/%d-%s", threadID, runOrdinal, phase)
}

// openExecContext bounds SSH session creation and exec acceptance by ctx.
func openExecContext(ctx context.Context, client *ssh.Client, cmd string) (*sshx.Exec, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	type res struct {
		ex  *sshx.Exec
		err error
	}
	ch := make(chan res, 1)
	go func() {
		ex, err := sshx.OpenExec(client, cmd)
		ch <- res{ex: ex, err: err}
	}()
	select {
	case r := <-ch:
		return r.ex, r.err
	case <-ctx.Done():
		go func() {
			if r := <-ch; r.err == nil && r.ex != nil {
				_ = r.ex.Close()
			}
		}()
		return nil, ctx.Err()
	}
}

type execResult struct {
	stdout        []byte
	stderr        []byte
	exitCode      int
	hasExitStatus bool
	handedOff     bool
	err           error
}

func (c *Client) execScript(ctx context.Context, t Target, timeout time.Duration, script string, maxOut int64) (stdout, stderr []byte, exitCode int, err error) {
	res := c.execScriptDetail(ctx, t, timeout, script, maxOut)
	return res.stdout, res.stderr, res.exitCode, res.err
}

func (c *Client) execScriptDetail(ctx context.Context, t Target, timeout time.Duration, script string, maxOut int64) execResult {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	sshClient, release, err := c.acquirer.Acquire(runCtx, t)
	if err != nil {
		return execResult{exitCode: -1, err: err}
	}
	defer release()

	ex, err := openExecContext(runCtx, sshClient, script)
	if err != nil {
		// If ctx cancelled while OpenExec was already in flight, the remote side
		// may have accepted the exec request; treat as handedOff.
		handedOff := runCtx.Err() != nil
		return execResult{exitCode: -1, handedOff: handedOff, err: err}
	}
	defer ex.Close()

	waitDone := make(chan struct{})
	go func() {
		select {
		case <-runCtx.Done():
			_ = ex.Close()
		case <-waitDone:
		}
	}()

	var outBuf, errBuf bytes.Buffer
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if maxOut > 0 {
			_, _ = io.Copy(&outBuf, io.LimitReader(ex.Stdout(), maxOut))
			// Drain any remaining output so the remote process never stalls on a full SSH window.
			_, _ = io.Copy(io.Discard, ex.Stdout())
		} else {
			_, _ = io.Copy(&outBuf, ex.Stdout())
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(&errBuf, io.LimitReader(ex.Stderr(), 64<<10))
		_, _ = io.Copy(io.Discard, ex.Stderr())
	}()

	_ = ex.CloseStdin()
	waitErr := ex.Wait()
	close(waitDone)
	wg.Wait()

	if runCtx.Err() != nil {
		return execResult{
			stdout:    outBuf.Bytes(),
			stderr:    errBuf.Bytes(),
			exitCode:  -1,
			handedOff: true,
			err:       runCtx.Err(),
		}
	}
	if waitErr != nil {
		code, hasStatus := extractExitStatus(waitErr)
		return execResult{
			stdout:        outBuf.Bytes(),
			stderr:        errBuf.Bytes(),
			exitCode:      code,
			hasExitStatus: hasStatus,
			handedOff:     true,
			err:           waitErr,
		}
	}
	return execResult{
		stdout:        outBuf.Bytes(),
		stderr:        errBuf.Bytes(),
		exitCode:      0,
		hasExitStatus: true,
		handedOff:     true,
	}
}

func extractExitStatus(err error) (int, bool) {
	if err == nil {
		return 0, true
	}
	// golang.org/x/crypto/ssh.ExitError exposes ExitStatus() int.
	// ssh.ExitMissingError (connection dropped before exit status) does NOT.
	type exitStatuser interface {
		ExitStatus() int
	}
	var es exitStatuser
	if errors.As(err, &es) {
		return es.ExitStatus(), true
	}
	return -1, false
}

// Checkpoint snapshots the working tree in cwd into a hidden ref under
// refs/papaya/checkpoints/<thread>/<run>-<phase> using a temporary index file.
// The user's branch, real staging index, and commit history are never modified.
func (c *Client) Checkpoint(ctx context.Context, t Target, cwd, threadID string, runOrdinal int, phase string) (oid string, ref string, err error) {
	if cwd == "" {
		return "", "", fmt.Errorf("%w: cwd is empty", ErrInvalidArg)
	}
	if err := validateThreadID(threadID); err != nil {
		return "", "", err
	}
	if runOrdinal <= 0 {
		return "", "", fmt.Errorf("%w: runOrdinal must be positive", ErrInvalidArg)
	}
	if err := validatePhase(phase); err != nil {
		return "", "", err
	}

	ref = checkpointRef(threadID, runOrdinal, phase)
	msg := fmt.Sprintf("papaya checkpoint thread=%s run=%d at=%s", threadID, runOrdinal, phase)

	// One shell script, one round trip (07-git.md §7.1).
	// GIT_INDEX_FILE points inside a private temporary directory removed on EXIT
	// so the real staging area is never touched and git creates a fresh index.
	script := fmt.Sprintf(
		`umask 077
cd %s || exit 1
git rev-parse --is-inside-work-tree >/dev/null 2>&1 || exit %d
tmp_dir=$(mktemp -d) || exit 1
trap 'rm -rf "$tmp_dir"' EXIT
export GIT_INDEX_FILE="$tmp_dir/index"
export GIT_AUTHOR_NAME="${GIT_AUTHOR_NAME:-papaya}"
export GIT_AUTHOR_EMAIL="${GIT_AUTHOR_EMAIL:-papaya@local}"
export GIT_COMMITTER_NAME="${GIT_COMMITTER_NAME:-papaya}"
export GIT_COMMITTER_EMAIL="${GIT_COMMITTER_EMAIL:-papaya@local}"
if git rev-parse --verify HEAD >/dev/null 2>&1; then
  git read-tree --reset HEAD || exit 1
  git add -A || exit 1
  tree=$(git write-tree) || exit 1
  oid=$(git commit-tree "$tree" -p HEAD -m %s) || exit 1
else
  git add -A || exit 1
  tree=$(git write-tree) || exit 1
  oid=$(git commit-tree "$tree" -m %s) || exit 1
fi
git update-ref %s "$oid" || exit 1
printf '%%s\n' "$oid"`,
		shellQuote(cwd), exitNotGitRepo, shellQuote(msg), shellQuote(msg), shellQuote(ref),
	)

	timeout := c.cfg.OpTimeout
	if phase == PhaseBefore {
		timeout = c.cfg.CheckpointTimeout
	}
	stdout, stderr, code, err := c.execScript(ctx, t, timeout, script, 4096)
	if code == exitNotGitRepo {
		return "", "", ErrNotGitRepo
	}
	if err != nil {
		return "", "", fmt.Errorf("gitx: checkpoint %s: %w (%s)", ref, err, strings.TrimSpace(string(stderr)))
	}
	oid = strings.TrimSpace(string(stdout))
	if oid == "" {
		return "", "", fmt.Errorf("gitx: checkpoint %s produced empty oid", ref)
	}
	return oid, ref, nil
}

// DiffSummary returns the list of files changed between beforeRef and afterRef
// with their change kind and line additions/deletions (07-git.md §7.2).
func (c *Client) DiffSummary(ctx context.Context, t Target, cwd, beforeRef, afterRef string) ([]agent.CheckpointFile, error) {
	if cwd == "" {
		return nil, fmt.Errorf("%w: cwd is empty", ErrInvalidArg)
	}
	if err := validateRef(beforeRef); err != nil {
		return nil, err
	}
	if err := validateRef(afterRef); err != nil {
		return nil, err
	}

	script := fmt.Sprintf(
		`cd %s || exit 1
git rev-parse --is-inside-work-tree >/dev/null 2>&1 || exit %d
git diff --no-renames --numstat %s %s -- || exit 1
printf '__PAPAYA_STATUS__\n'
git diff --no-renames --name-status %s %s -- || exit 1`,
		shellQuote(cwd), exitNotGitRepo,
		shellQuote(beforeRef), shellQuote(afterRef),
		shellQuote(beforeRef), shellQuote(afterRef),
	)

	stdout, stderr, code, err := c.execScript(ctx, t, c.cfg.OpTimeout, script, 2<<20)
	if code == exitNotGitRepo {
		return nil, ErrNotGitRepo
	}
	if err != nil {
		return nil, fmt.Errorf("gitx: diff summary: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	return parseDiffSummary(string(stdout)), nil
}

func parseDiffSummary(out string) []agent.CheckpointFile {
	numPart, statusPart, _ := strings.Cut(out, "__PAPAYA_STATUS__\n")

	kinds := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSpace(statusPart), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 2 {
			continue
		}
		code := fields[0]
		path := fields[len(fields)-1]
		switch {
		case strings.HasPrefix(code, "A"):
			kinds[path] = "add"
		case strings.HasPrefix(code, "D"):
			kinds[path] = "delete"
		case strings.HasPrefix(code, "R"):
			kinds[path] = "rename"
		default:
			kinds[path] = "modify"
		}
	}

	var files []agent.CheckpointFile
	for _, line := range strings.Split(strings.TrimSpace(numPart), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 3 {
			continue
		}
		add, _ := strconv.Atoi(fields[0])
		del, _ := strconv.Atoi(fields[1])
		path := fields[2]
		kind := kinds[path]
		if kind == "" {
			kind = "modify"
		}
		files = append(files, agent.CheckpointFile{
			Path:      path,
			Kind:      kind,
			Additions: add,
			Deletions: del,
		})
	}
	return files
}

// DiffPatch returns the unified diff between beforeRef and afterRef, optionally
// filtered to specific file paths (bounded to maxPatchBytes).
func (c *Client) DiffPatch(ctx context.Context, t Target, cwd, beforeRef, afterRef string, paths ...string) (string, error) {
	if cwd == "" {
		return "", fmt.Errorf("%w: cwd is empty", ErrInvalidArg)
	}
	if err := validateRef(beforeRef); err != nil {
		return "", err
	}
	if err := validateRef(afterRef); err != nil {
		return "", err
	}
	var quotedPaths strings.Builder
	for _, p := range paths {
		if p == "" {
			continue
		}
		quotedPaths.WriteByte(' ')
		quotedPaths.WriteString(shellQuote(p))
	}

	script := fmt.Sprintf(
		`cd %s || exit 1
git rev-parse --is-inside-work-tree >/dev/null 2>&1 || exit %d
git diff --no-color %s %s --%s`,
		shellQuote(cwd), exitNotGitRepo,
		shellQuote(beforeRef), shellQuote(afterRef), quotedPaths.String(),
	)

	stdout, stderr, code, err := c.execScript(ctx, t, c.cfg.OpTimeout, script, maxPatchBytes)
	if code == exitNotGitRepo {
		return "", ErrNotGitRepo
	}
	if err != nil {
		return "", fmt.Errorf("gitx: diff patch: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	return string(stdout), nil
}

// RevertApproval binds a user's revert approval to both the immutable target
// commit and the exact physical workspace identity (canonical top-level root
// and git directory) observed during PreviewRevert.
type RevertApproval struct {
	TargetOID     string
	CanonicalRoot string
	GitDir        string
}

// RevertPreview is the bound approval and file-change preview returned by
// PreviewRevert. Callers pass Approval (never the mutable ref or an unbound
// commit) to Revert so neither a ref move nor a symlink/directory retarget
// after preview can mutate another repository or commit.
type RevertPreview struct {
	Approval      RevertApproval
	TargetOID     string // convenience mirror of Approval.TargetOID
	CanonicalRoot string // convenience mirror of Approval.CanonicalRoot
	Files         []agent.CheckpointFile
}

// CanonicalRoot resolves the physical top-level directory of the git checkout
// containing cwd (resolving symlinks and subdirectories to one canonical key).
func (c *Client) CanonicalRoot(ctx context.Context, t Target, cwd string) (string, error) {
	if cwd == "" {
		return "", fmt.Errorf("%w: cwd is empty", ErrInvalidArg)
	}
	script := fmt.Sprintf(
		`cd %s || exit 1
git rev-parse --is-inside-work-tree >/dev/null 2>&1 || exit %d
top=$(git rev-parse --show-toplevel) || exit 1
cd "$top" && pwd -P`,
		shellQuote(cwd), exitNotGitRepo,
	)
	stdout, stderr, code, err := c.execScript(ctx, t, c.cfg.OpTimeout, script, 4096)
	if code == exitNotGitRepo {
		return "", ErrNotGitRepo
	}
	if err != nil {
		return "", fmt.Errorf("gitx: canonical root: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	root := strings.TrimSpace(string(stdout))
	if root == "" {
		return "", fmt.Errorf("gitx: canonical root returned empty path")
	}
	return root, nil
}

// PreviewRevert resolves targetRef to an immutable commit OID and physical
// workspace identity (CanonicalRoot + GitDir), returning the files that would
// change if the working tree in cwd were reverted to that commit, without
// modifying the working tree or real index (07-git.md §7.3).
func (c *Client) PreviewRevert(ctx context.Context, t Target, cwd, targetRef string) (RevertPreview, error) {
	if cwd == "" {
		return RevertPreview{}, fmt.Errorf("%w: cwd is empty", ErrInvalidArg)
	}
	if err := validateRef(targetRef); err != nil {
		return RevertPreview{}, err
	}

	script := fmt.Sprintf(
		`umask 077
cd %s || exit 1
git rev-parse --is-inside-work-tree >/dev/null 2>&1 || exit %d
target_oid=$(git rev-parse --verify --quiet %s^{commit}) || exit %d
top=$(git rev-parse --show-toplevel) || exit 1
canon_root=$(cd "$top" && pwd -P) || exit 1
git_dir_raw=$(git rev-parse --git-dir) || exit 1
git_dir=$(cd "$git_dir_raw" && pwd -P) || exit 1
tmp_dir=$(mktemp -d) || exit 1
trap 'rm -rf "$tmp_dir"' EXIT
export GIT_INDEX_FILE="$tmp_dir/index"
if git rev-parse --verify HEAD >/dev/null 2>&1; then
  git read-tree --reset HEAD || exit 1
fi
git add -A || exit 1
cur_tree=$(git write-tree) || exit 1
printf '__PAPAYA_TARGET_OID__:%%s\n' "$target_oid"
printf '__PAPAYA_CANON_ROOT__:%%s\n' "$canon_root"
printf '__PAPAYA_GIT_DIR__:%%s\n' "$git_dir"
printf '__PAPAYA_NUMSTAT__\n'
git diff --no-renames --numstat "$cur_tree" "$target_oid" -- || exit 1
printf '__PAPAYA_STATUS__\n'
git diff --no-renames --name-status "$cur_tree" "$target_oid" -- || exit 1`,
		shellQuote(cwd), exitNotGitRepo, shellQuote(targetRef), exitBadRef,
	)

	stdout, stderr, code, err := c.execScript(ctx, t, c.cfg.OpTimeout, script, 2<<20)
	if code == exitNotGitRepo {
		return RevertPreview{}, ErrNotGitRepo
	}
	if code == exitBadRef {
		return RevertPreview{}, fmt.Errorf("%w: %s", ErrRefNotFound, targetRef)
	}
	if err != nil {
		return RevertPreview{}, fmt.Errorf("gitx: preview revert: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	return parseRevertPreview(string(stdout))
}

func parseRevertPreview(out string) (RevertPreview, error) {
	var p RevertPreview
	const numstatMarker = "__PAPAYA_NUMSTAT__\n"
	idx := strings.Index(out, numstatMarker)
	if idx < 0 {
		return RevertPreview{}, fmt.Errorf("gitx: preview revert: missing numstat section")
	}
	header := out[:idx]
	body := out[idx+len(numstatMarker):]
	for _, line := range strings.Split(strings.TrimSpace(header), "\n") {
		if v, ok := strings.CutPrefix(line, "__PAPAYA_TARGET_OID__:"); ok {
			p.Approval.TargetOID = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(line, "__PAPAYA_CANON_ROOT__:"); ok {
			p.Approval.CanonicalRoot = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(line, "__PAPAYA_GIT_DIR__:"); ok {
			p.Approval.GitDir = strings.TrimSpace(v)
		}
	}
	if err := validateOID(p.Approval.TargetOID); err != nil {
		return RevertPreview{}, fmt.Errorf("gitx: preview revert: %w", err)
	}
	if p.Approval.CanonicalRoot == "" || p.Approval.GitDir == "" {
		return RevertPreview{}, fmt.Errorf("gitx: preview revert: missing canonical workspace identity")
	}
	p.TargetOID = p.Approval.TargetOID
	p.CanonicalRoot = p.Approval.CanonicalRoot
	p.Files = parseDiffSummary(body)
	return p, nil
}

// Revert restores the working tree in cwd to the immutable approved commit and
// workspace identity in approval (from PreviewRevert.Approval) while preserving
// the user's real staging index untouched (07-git.md §7.3):
//   - Acquires exclusive workspace access on approval.CanonicalRoot via c.guard
//     (shared with thread start), holding it through the entire single-exec
//     verification, safety checkpoint, and worktree restore.
//   - Inside the mutation exec, before creating any checkpoint or modifying any
//     file, verifies that cwd still resolves to the exact approved physical
//     CanonicalRoot and GitDir (failing with ErrWorkspaceChanged on retarget).
//   - Never modifies the real .git/index, so staged changes are preserved on
//     both success and failure.
//   - Once the mutation-capable exec has been handed off, any failure without
//     positive proof of pre-mutation exit (including SSH disconnect before any
//     stdout marker arrives) is classified as ErrRevertOutcomeUnknown with
//     safetyRef preserved and returned for reconciliation.
func (c *Client) Revert(ctx context.Context, t Target, cwd string, approval RevertApproval, threadID string, runOrdinal int) (safetyOID, safetyRef string, err error) {
	if cwd == "" {
		return "", "", fmt.Errorf("%w: cwd is empty", ErrInvalidArg)
	}
	if err := validateThreadID(threadID); err != nil {
		return "", "", err
	}
	if runOrdinal <= 0 {
		return "", "", fmt.Errorf("%w: runOrdinal must be positive", ErrInvalidArg)
	}
	if err := validateOID(approval.TargetOID); err != nil {
		return "", "", err
	}
	if approval.CanonicalRoot == "" || approval.GitDir == "" {
		return "", "", fmt.Errorf("%w: approval must include CanonicalRoot and GitDir from PreviewRevert", ErrInvalidArg)
	}

	releaseGuard, err := c.guard.AcquireExclusiveRevert(t.Host, approval.CanonicalRoot, threadID)
	if err != nil {
		return "", "", err
	}
	defer releaseGuard()

	if c.onRevertLocked != nil {
		c.onRevertLocked()
	}

	safetyRef = checkpointRef(threadID, runOrdinal, PhasePreRevert)
	msg := fmt.Sprintf("papaya checkpoint thread=%s run=%d at=%s", threadID, runOrdinal, PhasePreRevert)

	// Single SSH exec:
	//  1. Verify work tree and exact physical workspace identity (CanonicalRoot
	//     and GitDir) BEFORE touching any ref or file.
	//  2. Verify immutable targetOID^{commit}.
	//  3. Create pre-revert safety checkpoint using a private GIT_INDEX_FILE
	//     (real .git/index is never read or written).
	//  4. Emit __PAPAYA_SAFETY_OID__ and __PAPAYA_MUTATING__ BEFORE touching
	//     the worktree.
	//  5. Restore worktree only (`git restore --source <targetOID> --worktree`,
	//     never `--staged` and never `git reset`) and remove files present in
	//     the pre-revert worktree that do not exist in targetOID.
	//  6. Emit __PAPAYA_REVERT_OK__.
	script := fmt.Sprintf(
		`umask 077
cd %s || exit %d
git rev-parse --is-inside-work-tree >/dev/null 2>&1 || exit %d
top=$(git rev-parse --show-toplevel) || exit %d
actual_root=$(cd "$top" && pwd -P) || exit %d
git_dir_raw=$(git rev-parse --git-dir) || exit %d
actual_git_dir=$(cd "$git_dir_raw" && pwd -P) || exit %d
if [ "$actual_root" != %s ] || [ "$actual_git_dir" != %s ]; then
  exit %d
fi
git rev-parse --verify --quiet %s^{commit} >/dev/null 2>&1 || exit %d
rel=$(git rev-parse --show-prefix) || exit %d
if [ -z "$rel" ]; then rel="."; fi
tmp_dir=$(mktemp -d) || exit %d
trap 'rm -rf "$tmp_dir"' EXIT

export GIT_AUTHOR_NAME="${GIT_AUTHOR_NAME:-papaya}"
export GIT_AUTHOR_EMAIL="${GIT_AUTHOR_EMAIL:-papaya@local}"
export GIT_COMMITTER_NAME="${GIT_COMMITTER_NAME:-papaya}"
export GIT_COMMITTER_EMAIL="${GIT_COMMITTER_EMAIL:-papaya@local}"

safety_oid=$(
  export GIT_INDEX_FILE="$tmp_dir/index"
  if git rev-parse --verify HEAD >/dev/null 2>&1; then
    git read-tree --reset HEAD || exit 1
    git add -A || exit 1
    tree=$(git write-tree) || exit 1
    git commit-tree "$tree" -p HEAD -m %s || exit 1
  else
    git add -A || exit 1
    tree=$(git write-tree) || exit 1
    git commit-tree "$tree" -m %s || exit 1
  fi
) || exit %d
git update-ref %s "$safety_oid" || exit %d
%s
printf '__PAPAYA_SAFETY_OID__:%%s\n' "$safety_oid"
printf '__PAPAYA_MUTATING__\n'
%s
if git ls-tree --name-only %s -- . | grep -q .; then
  git restore --source %s --worktree -- . || exit 1
fi
del_list="$tmp_dir/del.z"
(cd "$actual_root" && git diff --no-renames --name-only --diff-filter=D -z "$safety_oid" %s -- "$rel" > "$del_list") || exit 1
if [ -s "$del_list" ]; then
  (cd "$actual_root" && xargs -0 rm -f -- < "$del_list") || exit 1
fi
find . -mindepth 1 -path './.git' -prune -o -type d -exec rmdir {} + 2>/dev/null || true

printf '__PAPAYA_REVERT_OK__\n'`,
		shellQuote(cwd), exitNotGitRepo,
		exitNotGitRepo,
		exitNotGitRepo, exitNotGitRepo,
		exitNotGitRepo, exitNotGitRepo,
		shellQuote(approval.CanonicalRoot), shellQuote(approval.GitDir), exitWorkspaceMismatch,
		shellQuote(approval.TargetOID), exitBadRef,
		exitCheckpointFailed,
		exitCheckpointFailed,
		shellQuote(msg), shellQuote(msg), exitCheckpointFailed,
		shellQuote(safetyRef), exitCheckpointFailed,
		c.beforeMarkersHook,
		c.afterMutatingHook,
		shellQuote(approval.TargetOID), shellQuote(approval.TargetOID), shellQuote(approval.TargetOID),
	)

	res := c.execScriptDetail(ctx, t, c.cfg.OpTimeout, script, 64<<10)

	var mutating, revertedOK bool
	for _, line := range strings.Split(string(res.stdout), "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "__PAPAYA_SAFETY_OID__:"); ok {
			safetyOID = strings.TrimSpace(v)
		} else if line == "__PAPAYA_MUTATING__" {
			mutating = true
		} else if line == "__PAPAYA_REVERT_OK__" {
			revertedOK = true
		}
	}

	if !res.handedOff {
		return "", "", fmt.Errorf("gitx: revert handoff failed: %w", res.err)
	}
	if res.err == nil && revertedOK {
		return safetyOID, safetyRef, nil
	}

	// Only a clean remote exit status with an explicit pre-mutation exit code
	// (and no mutation marker) proves the worktree was not touched.
	if res.hasExitStatus && !mutating {
		switch res.exitCode {
		case exitNotGitRepo:
			return "", "", ErrNotGitRepo
		case exitBadRef:
			return "", "", fmt.Errorf("%w: %s", ErrRefNotFound, approval.TargetOID)
		case exitWorkspaceMismatch:
			return "", "", fmt.Errorf("%w: expected %s (%s)", ErrWorkspaceChanged, approval.CanonicalRoot, approval.GitDir)
		case exitCheckpointFailed:
			return "", "", fmt.Errorf("gitx: pre-revert safety checkpoint failed before mutation: %s", strings.TrimSpace(string(res.stderr)))
		}
	}

	// Transport loss, timeout, cancellation, or any failure without positive
	// pre-mutation proof after handoff MUST be classified as unknown, preserving
	// safetyRef (and safetyOID if received) for reconciliation.
	return safetyOID, safetyRef, fmt.Errorf("%w: %v (%s)", ErrRevertOutcomeUnknown, res.err, strings.TrimSpace(string(res.stderr)))
}

// DeleteThreadCheckpoints removes all hidden checkpoint refs for threadID
// (07-git.md §7.1 cleanup).
func (c *Client) DeleteThreadCheckpoints(ctx context.Context, t Target, cwd, threadID string) error {
	if cwd == "" {
		return fmt.Errorf("%w: cwd is empty", ErrInvalidArg)
	}
	if err := validateThreadID(threadID); err != nil {
		return err
	}

	prefix := fmt.Sprintf("refs/papaya/checkpoints/%s/", threadID)
	script := fmt.Sprintf(
		`cd %s || exit 1
git rev-parse --is-inside-work-tree >/dev/null 2>&1 || exit %d
git for-each-ref --format='delete %%(refname)' %s | git update-ref --stdin`,
		shellQuote(cwd), exitNotGitRepo, shellQuote(prefix),
	)

	_, stderr, code, err := c.execScript(ctx, t, c.cfg.OpTimeout, script, 64<<10)
	if code == exitNotGitRepo {
		return ErrNotGitRepo
	}
	if err != nil {
		return fmt.Errorf("gitx: delete checkpoints for %s: %w (%s)", threadID, err, strings.TrimSpace(string(stderr)))
	}
	return nil
}
