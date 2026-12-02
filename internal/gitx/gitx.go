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
	// ErrInvalidArg is returned when a thread id, phase, ref, or path is invalid.
	ErrInvalidArg = errors.New("gitx: invalid argument")
	// ErrRevertUnsafe is returned when revert is refused (e.g., another live
	// thread shares the same checkout).
	ErrRevertUnsafe = errors.New("gitx: revert refused")
	// ErrRefNotFound is returned when a target ref/commit does not exist in the repo.
	ErrRefNotFound = errors.New("gitx: ref not found")

	safeThreadIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	safeRefRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9/_.-]{0,255}$`)
)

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
	CheckpointTimeout time.Duration // default 5 s (07-git.md §7.1)
	OpTimeout         time.Duration // default 30 s
}

// Client runs git checkpoint, diff, and revert scripts over sshx.OpenExec.
type Client struct {
	cfg      Config
	acquirer TransportAcquirer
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
	if cfg.CheckpointTimeout <= 0 {
		cfg.CheckpointTimeout = defaultCheckpointTimeout
	}
	if cfg.OpTimeout <= 0 {
		cfg.OpTimeout = defaultOpTimeout
	}
	return &Client{cfg: cfg, acquirer: acquirer}, nil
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

// PreviewRevert returns the files that would change if the working tree in cwd
// were reverted to targetRef, without modifying the working tree or real index
// (07-git.md §7.3 confirmation rule).
func (c *Client) PreviewRevert(ctx context.Context, t Target, cwd, targetRef string) ([]agent.CheckpointFile, error) {
	if cwd == "" {
		return nil, fmt.Errorf("%w: cwd is empty", ErrInvalidArg)
	}
	if err := validateRef(targetRef); err != nil {
		return nil, err
	}

	script := fmt.Sprintf(
		`umask 077
cd %s || exit 1
git rev-parse --is-inside-work-tree >/dev/null 2>&1 || exit %d
git rev-parse --verify --quiet %s^{commit} >/dev/null 2>&1 || exit %d
tmp_dir=$(mktemp -d) || exit 1
trap 'rm -rf "$tmp_dir"' EXIT
export GIT_INDEX_FILE="$tmp_dir/index"
if git rev-parse --verify HEAD >/dev/null 2>&1; then
  git read-tree --reset HEAD || exit 1
fi
git add -A || exit 1
cur_tree=$(git write-tree) || exit 1
git diff --no-renames --numstat "$cur_tree" %s -- || exit 1
printf '__PAPAYA_STATUS__\n'
git diff --no-renames --name-status "$cur_tree" %s -- || exit 1`,
		shellQuote(cwd), exitNotGitRepo, shellQuote(targetRef), exitBadRef,
		shellQuote(targetRef), shellQuote(targetRef),
	)

	stdout, stderr, code, err := c.execScript(ctx, t, c.cfg.OpTimeout, script, 2<<20)
	if code == exitNotGitRepo {
		return nil, ErrNotGitRepo
	}
	if code == exitBadRef {
		return nil, fmt.Errorf("%w: %s", ErrRefNotFound, targetRef)
	}
	if err != nil {
		return nil, fmt.Errorf("gitx: preview revert: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	return parseDiffSummary(string(stdout)), nil
}

// Revert restores the working tree in cwd to targetRef (07-git.md §7.3):
//   - Refuses with ErrRevertUnsafe when liveThreadsInCwd > 1.
//   - Verifies targetRef exists before mutating anything.
//   - Takes a pre-revert safety checkpoint first so the revert itself can be undone.
//   - Runs `git restore --source <targetRef> --worktree --staged -- .`,
//     `git clean -fd -- .`, and `git reset -q`.
func (c *Client) Revert(ctx context.Context, t Target, cwd, threadID string, runOrdinal int, targetRef string, liveThreadsInCwd int) (safetyOID, safetyRef string, err error) {
	if liveThreadsInCwd > 1 {
		return "", "", fmt.Errorf("%w: %d live threads share folder %s", ErrRevertUnsafe, liveThreadsInCwd, cwd)
	}
	if cwd == "" {
		return "", "", fmt.Errorf("%w: cwd is empty", ErrInvalidArg)
	}
	if err := validateThreadID(threadID); err != nil {
		return "", "", err
	}
	if runOrdinal <= 0 {
		return "", "", fmt.Errorf("%w: runOrdinal must be positive", ErrInvalidArg)
	}
	if err := validateRef(targetRef); err != nil {
		return "", "", err
	}

	// Verify repo and targetRef exist before taking the safety checkpoint.
	checkScript := fmt.Sprintf(
		`cd %s || exit 1
git rev-parse --is-inside-work-tree >/dev/null 2>&1 || exit %d
git rev-parse --verify --quiet %s^{commit} >/dev/null 2>&1 || exit %d`,
		shellQuote(cwd), exitNotGitRepo, shellQuote(targetRef), exitBadRef,
	)
	if _, stderr, code, err := c.execScript(ctx, t, c.cfg.OpTimeout, checkScript, 4096); err != nil {
		if code == exitNotGitRepo {
			return "", "", ErrNotGitRepo
		}
		if code == exitBadRef {
			return "", "", fmt.Errorf("%w: %s", ErrRefNotFound, targetRef)
		}
		return "", "", fmt.Errorf("gitx: verify revert target %s: %w (%s)", targetRef, err, strings.TrimSpace(string(stderr)))
	}

	// Rule 3 (§7.3): take a checkpoint first so the revert itself can be undone.
	safetyOID, safetyRef, err = c.Checkpoint(ctx, t, cwd, threadID, runOrdinal, PhasePreRevert)
	if err != nil {
		return "", "", fmt.Errorf("gitx: pre-revert safety checkpoint: %w", err)
	}

	script := fmt.Sprintf(
		`cd %s || exit 1
git rev-parse --is-inside-work-tree >/dev/null 2>&1 || exit %d
git restore --source %s --worktree --staged -- . || exit 1
git clean -fd -- . || exit 1
if git rev-parse --verify HEAD >/dev/null 2>&1; then
  git reset -q || exit 1
else
  git rm -r --cached -q . >/dev/null 2>&1 || true
fi`,
		shellQuote(cwd), exitNotGitRepo, shellQuote(targetRef),
	)

	_, stderr, code, err := c.execScript(ctx, t, c.cfg.OpTimeout, script, 64<<10)
	if code == exitNotGitRepo {
		return safetyOID, safetyRef, ErrNotGitRepo
	}
	if err != nil {
		return safetyOID, safetyRef, fmt.Errorf("gitx: revert to %s: %w (%s)", targetRef, err, strings.TrimSpace(string(stderr)))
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
