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
)

var (
	// ErrNotGitRepo is returned when cwd is not inside a git work tree.
	ErrNotGitRepo = errors.New("gitx: not a git repository")
	// ErrInvalidArg is returned when a thread id, phase, ref, oid, or path is invalid.
	ErrInvalidArg = errors.New("gitx: invalid argument")
	// ErrRevertUnsafe is returned when revert is refused (e.g., another live
	// thread shares the same canonical checkout).
	ErrRevertUnsafe = errors.New("gitx: revert refused")
	// ErrRevertInProgress is returned when a revert currently holds exclusive
	// access to the canonical workspace.
	ErrRevertInProgress = errors.New("gitx: revert in progress for workspace")
	// ErrRevertOutcomeUnknown is returned when the connection drops or the
	// command fails after worktree mutation has started; the pre-revert safety
	// checkpoint is preserved and returned alongside this error.
	ErrRevertOutcomeUnknown = errors.New("gitx: revert outcome unknown after mutation started")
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

func (c *Client) execScript(ctx context.Context, t Target, timeout time.Duration, script string, maxOut int64) (stdout, stderr []byte, exitCode int, err error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	sshClient, release, err := c.acquirer.Acquire(runCtx, t)
	if err != nil {
		return nil, nil, -1, err
	}
	defer release()

	ex, err := openExecContext(runCtx, sshClient, script)
	if err != nil {
		return nil, nil, -1, err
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
		return outBuf.Bytes(), errBuf.Bytes(), -1, runCtx.Err()
	}
	if waitErr != nil {
		code := extractExitCode(waitErr)
		return outBuf.Bytes(), errBuf.Bytes(), code, waitErr
	}
	return outBuf.Bytes(), errBuf.Bytes(), 0, nil
}

func extractExitCode(err error) int {
	if err == nil {
		return 0
	}
	// golang.org/x/crypto/ssh.ExitError exposes ExitStatus() int.
	type exitStatuser interface {
		ExitStatus() int
	}
	var es exitStatuser
	if errors.As(err, &es) {
		return es.ExitStatus()
	}
	return 1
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

// RevertPreview is the immutable target commit and file-change preview returned
// by PreviewRevert. Callers pass TargetOID (never the mutable ref) to Revert so
// a ref move after preview cannot change what is restored.
type RevertPreview struct {
	TargetOID     string
	CanonicalRoot string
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

// PreviewRevert resolves targetRef to an immutable commit OID and returns the
// files that would change if the working tree in cwd were reverted to that
// commit, without modifying the working tree or real index (07-git.md §7.3).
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
			p.TargetOID = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(line, "__PAPAYA_CANON_ROOT__:"); ok {
			p.CanonicalRoot = strings.TrimSpace(v)
		}
	}
	if err := validateOID(p.TargetOID); err != nil {
		return RevertPreview{}, fmt.Errorf("gitx: preview revert: %w", err)
	}
	p.Files = parseDiffSummary(body)
	return p, nil
}

// Revert restores the working tree in cwd to the immutable approved commit
// targetOID (from PreviewRevert.TargetOID) while preserving the user's real
// staging index untouched (07-git.md §7.3):
//   - Resolves the canonical repository root and acquires exclusive workspace
//     access via c.guard (shared with thread start), holding it through both
//     safety checkpoint creation and worktree restoration.
//   - Runs target verification, pre-revert safety checkpoint (using a private
//     GIT_INDEX_FILE), and worktree-only restoration in a single SSH exec.
//   - Never modifies the real .git/index, so staged changes are preserved on
//     both success and failure and the pre-revert safety checkpoint captures
//     the complete pre-revert worktree state.
//   - If the connection drops or the command fails after worktree mutation has
//     started, the safety checkpoint is preserved and ErrRevertOutcomeUnknown
//     is returned alongside (safetyOID, safetyRef).
func (c *Client) Revert(ctx context.Context, t Target, cwd, threadID string, runOrdinal int, targetOID string) (safetyOID, safetyRef string, err error) {
	if cwd == "" {
		return "", "", fmt.Errorf("%w: cwd is empty", ErrInvalidArg)
	}
	if err := validateThreadID(threadID); err != nil {
		return "", "", err
	}
	if runOrdinal <= 0 {
		return "", "", fmt.Errorf("%w: runOrdinal must be positive", ErrInvalidArg)
	}
	if err := validateOID(targetOID); err != nil {
		return "", "", err
	}

	canonRoot, err := c.CanonicalRoot(ctx, t, cwd)
	if err != nil {
		return "", "", err
	}

	releaseGuard, err := c.guard.AcquireExclusiveRevert(t.Host, canonRoot, threadID)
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
	//  1. Verify work tree and immutable targetOID^{commit}.
	//  2. Create pre-revert safety checkpoint using a private GIT_INDEX_FILE
	//     (real .git/index is never read or written).
	//  3. Emit __PAPAYA_SAFETY_OID__ and __PAPAYA_MUTATING__ BEFORE touching
	//     the worktree.
	//  4. Restore worktree only (`git restore --source <targetOID> --worktree`,
	//     never `--staged` and never `git reset`) and remove files present in
	//     the pre-revert worktree that do not exist in targetOID.
	//  5. Emit __PAPAYA_REVERT_OK__.
	script := fmt.Sprintf(
		`umask 077
cd %s || exit 1
git rev-parse --is-inside-work-tree >/dev/null 2>&1 || exit %d
git rev-parse --verify --quiet %s^{commit} >/dev/null 2>&1 || exit %d
top=$(git rev-parse --show-toplevel) || exit 1
rel=$(git rev-parse --show-prefix) || exit 1
if [ -z "$rel" ]; then rel="."; fi
tmp_dir=$(mktemp -d) || exit 1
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
) || exit 1
git update-ref %s "$safety_oid" || exit 1

printf '__PAPAYA_SAFETY_OID__:%%s\n' "$safety_oid"
printf '__PAPAYA_MUTATING__\n'
%s
if git ls-tree --name-only %s -- . | grep -q .; then
  git restore --source %s --worktree -- . || exit 1
fi
del_list="$tmp_dir/del.z"
(cd "$top" && git diff --no-renames --name-only --diff-filter=D -z "$safety_oid" %s -- "$rel" > "$del_list") || exit 1
if [ -s "$del_list" ]; then
  (cd "$top" && xargs -0 rm -f -- < "$del_list") || exit 1
fi
find . -mindepth 1 -path './.git' -prune -o -type d -exec rmdir {} + 2>/dev/null || true

printf '__PAPAYA_REVERT_OK__\n'`,
		shellQuote(cwd), exitNotGitRepo, shellQuote(targetOID), exitBadRef,
		shellQuote(msg), shellQuote(msg), shellQuote(safetyRef),
		c.afterMutatingHook,
		shellQuote(targetOID), shellQuote(targetOID), shellQuote(targetOID),
	)

	stdout, stderr, code, execErr := c.execScript(ctx, t, c.cfg.OpTimeout, script, 64<<10)

	var mutating, revertedOK bool
	for _, line := range strings.Split(string(stdout), "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "__PAPAYA_SAFETY_OID__:"); ok {
			safetyOID = strings.TrimSpace(v)
		} else if line == "__PAPAYA_MUTATING__" {
			mutating = true
		} else if line == "__PAPAYA_REVERT_OK__" {
			revertedOK = true
		}
	}

	if code == exitNotGitRepo && !mutating {
		return "", "", ErrNotGitRepo
	}
	if code == exitBadRef && !mutating {
		return "", "", fmt.Errorf("%w: %s", ErrRefNotFound, targetOID)
	}
	if execErr != nil || !revertedOK {
		if mutating {
			return safetyOID, safetyRef, fmt.Errorf("%w: %v (%s)", ErrRevertOutcomeUnknown, execErr, strings.TrimSpace(string(stderr)))
		}
		return safetyOID, safetyRef, fmt.Errorf("gitx: revert to %s: %w (%s)", targetOID, execErr, strings.TrimSpace(string(stderr)))
	}
	return safetyOID, safetyRef, nil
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
