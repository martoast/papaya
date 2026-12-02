package gitx_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/gitx"
	"github.com/martoast/papaya/internal/sshx"
	"github.com/martoast/papaya/test/harness"
)

func newTestClientWithServer(t *testing.T) (*gitx.Client, gitx.Target, *harness.SSHServer) {
	t.Helper()
	srv := harness.NewSSHServer(t, harness.AuthNone)
	srv.EnableRealExec()
	d := harness.NewCountingDialer(map[string]string{"devbox-1": srv.Addr})
	p := sshx.NewPool(d, sshx.Config{
		UseTailscaleSSH: true,
		KnownHostsPath:  srv.KnownHostsFile(t, "devbox-1"),
	})
	t.Cleanup(p.CloseAll)

	c, err := gitx.NewClient(gitx.Config{Pool: p})
	require.NoError(t, err)
	return c, gitx.Target{Host: "devbox-1", User: "tester"}, srv
}

func newTestClient(t *testing.T) (*gitx.Client, gitx.Target) {
	t.Helper()
	c, target, _ := newTestClientWithServer(t)
	return c, target
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Dev",
		"GIT_AUTHOR_EMAIL=dev@example.com",
		"GIT_COMMITTER_NAME=Dev",
		"GIT_COMMITTER_EMAIL=dev@example.com",
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v failed: %s", args, string(out))
	return strings.TrimSpace(string(out))
}

func initTempRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("*.log\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("line1\nline2\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "gone.txt"), []byte("will be deleted\n"), 0o644))
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "initial")
	return dir
}

func TestCheckpointHiddenRefPreservesStagingAndBranch(t *testing.T) {
	c, target := newTestClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Non-git directory returns ErrNotGitRepo.
	nonRepo := t.TempDir()
	_, _, err := c.Checkpoint(ctx, target, nonRepo, "t1", 1, gitx.PhaseBefore)
	require.ErrorIs(t, err, gitx.ErrNotGitRepo)

	repo := initTempRepo(t)
	headBefore := runGit(t, repo, "rev-parse", "HEAD")

	// Stage a file in the user's real index, modify another unstaged, add an
	// untracked file and an ignored file.
	require.NoError(t, os.WriteFile(filepath.Join(repo, "staged.txt"), []byte("staged\n"), 0o644))
	runGit(t, repo, "add", "staged.txt")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("line1\nchanged\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "untracked.txt"), []byte("hello\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "debug.log"), []byte("ignored\n"), 0o644))

	oid, ref, err := c.Checkpoint(ctx, target, repo, "t1", 1, gitx.PhaseBefore)
	require.NoError(t, err)
	require.Equal(t, "refs/papaya/checkpoints/t1/1-before", ref)
	require.Len(t, oid, 40)

	// Hidden ref exists under refs/papaya/ and does NOT appear in git branch.
	require.Equal(t, oid, runGit(t, repo, "rev-parse", ref))
	require.Equal(t, "main", runGit(t, repo, "branch", "--format=%(refname:short)"))
	require.Equal(t, headBefore, runGit(t, repo, "rev-parse", "HEAD"))

	// Real staging area is 100% untouched (only staged.txt is staged).
	require.Equal(t, "staged.txt", runGit(t, repo, "diff", "--cached", "--name-only"))

	// Checkpoint tree includes untracked.txt and excludes .gitignore'd debug.log.
	treeFiles := runGit(t, repo, "ls-tree", "-r", "--name-only", oid)
	require.Contains(t, treeFiles, "untracked.txt")
	require.NotContains(t, treeFiles, "debug.log")
}

func TestTurnDiffSummaryAndPatch(t *testing.T) {
	c, target := newTestClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	repo := initTempRepo(t)
	_, beforeRef, err := c.Checkpoint(ctx, target, repo, "t2", 1, gitx.PhaseBefore)
	require.NoError(t, err)

	// Simulate an agent turn: edit a.txt, add added.txt, delete gone.txt.
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("line1\nline2-mod\nline3\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "added.txt"), []byte("one\ntwo\n"), 0o644))
	require.NoError(t, os.Remove(filepath.Join(repo, "gone.txt")))

	_, afterRef, err := c.Checkpoint(ctx, target, repo, "t2", 1, gitx.PhaseAfter)
	require.NoError(t, err)

	files, err := c.DiffSummary(ctx, target, repo, beforeRef, afterRef)
	require.NoError(t, err)
	require.Len(t, files, 3)

	byPath := make(map[string]struct {
		kind string
		add  int
		del  int
	})
	for _, f := range files {
		byPath[f.Path] = struct {
			kind string
			add  int
			del  int
		}{f.Kind, f.Additions, f.Deletions}
	}
	require.Equal(t, "modify", byPath["a.txt"].kind)
	require.Equal(t, 2, byPath["a.txt"].add)
	require.Equal(t, 1, byPath["a.txt"].del)
	require.Equal(t, "add", byPath["added.txt"].kind)
	require.Equal(t, 2, byPath["added.txt"].add)
	require.Equal(t, "delete", byPath["gone.txt"].kind)
	require.Equal(t, 1, byPath["gone.txt"].del)

	patch, err := c.DiffPatch(ctx, target, repo, beforeRef, afterRef, "a.txt")
	require.NoError(t, err)
	require.Contains(t, patch, "+line2-mod")
	require.Contains(t, patch, "+line3")
	require.NotContains(t, patch, "added.txt")
}

func TestPreviewRevertSafeRevertUndoRevertAndCleanup(t *testing.T) {
	c, target := newTestClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	repo := initTempRepo(t)
	beforeOID, beforeRef, err := c.Checkpoint(ctx, target, repo, "t3", 1, gitx.PhaseBefore)
	require.NoError(t, err)

	// Agent edits a.txt, adds newfile.txt, deletes gone.txt.
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("agent-edit\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "newfile.txt"), []byte("brand new\n"), 0o644))
	require.NoError(t, os.Remove(filepath.Join(repo, "gone.txt")))

	// Rule 2 (§7.3): PreviewRevert resolves the immutable target commit and lists
	// files that will change without modifying the worktree.
	preview, err := c.PreviewRevert(ctx, target, repo, beforeRef)
	require.NoError(t, err)
	require.Equal(t, beforeOID, preview.TargetOID)
	require.NotEmpty(t, preview.CanonicalRoot)
	require.Len(t, preview.Files, 3)

	// Rule 1 (§7.3): refused when another live thread holds the canonical workspace.
	relOther, err := c.Guard().AcquireThread(target.Host, preview.CanonicalRoot, "t-other")
	require.NoError(t, err)
	_, _, err = c.Revert(ctx, target, repo, preview.Approval, "t3", 1)
	require.ErrorIs(t, err, gitx.ErrRevertUnsafe)
	relOther()
	rawA, err := os.ReadFile(filepath.Join(repo, "a.txt"))
	require.NoError(t, err)
	require.Equal(t, "agent-edit\n", string(rawA), "refused revert must not touch files")
	require.Empty(t, runGit(t, repo, "for-each-ref", "refs/papaya/checkpoints/t3/1-pre-revert"))

	// Mutable refs are rejected by Revert (must pass immutable 40-char commit OID).
	badRefApproval := preview.Approval
	badRefApproval.TargetOID = beforeRef
	_, _, err = c.Revert(ctx, target, repo, badRefApproval, "t3", 98)
	require.ErrorIs(t, err, gitx.ErrInvalidArg)

	// Missing target ref/commit fails with ErrRefNotFound without creating an orphan checkpoint.
	_, err = c.PreviewRevert(ctx, target, repo, "refs/papaya/checkpoints/t3/99-before")
	require.ErrorIs(t, err, gitx.ErrRefNotFound)
	missingApproval := preview.Approval
	missingApproval.TargetOID = strings.Repeat("0", 40)
	_, _, err = c.Revert(ctx, target, repo, missingApproval, "t3", 99)
	require.ErrorIs(t, err, gitx.ErrRefNotFound)
	require.Empty(t, runGit(t, repo, "for-each-ref", "refs/papaya/checkpoints/t3/99-pre-revert"))

	// Rule 3 (§7.3): Revert takes pre-revert safety checkpoint first and restores worktree.
	safetyOID, safetyRef, err := c.Revert(ctx, target, repo, preview.Approval, "t3", 1)
	require.NoError(t, err)
	require.Equal(t, "refs/papaya/checkpoints/t3/1-pre-revert", safetyRef)
	require.Len(t, safetyOID, 40)

	rawA, err = os.ReadFile(filepath.Join(repo, "a.txt"))
	require.NoError(t, err)
	require.Equal(t, "line1\nline2\n", string(rawA))
	_, err = os.Stat(filepath.Join(repo, "gone.txt"))
	require.NoError(t, err, "deleted file must be restored")
	_, err = os.Stat(filepath.Join(repo, "newfile.txt"))
	require.True(t, os.IsNotExist(err), "untracked file added during turn must be cleaned")

	// Safety checkpoint allows undoing the revert itself using its immutable approval.
	undoPreview, err := c.PreviewRevert(ctx, target, repo, safetyRef)
	require.NoError(t, err)
	require.Equal(t, safetyOID, undoPreview.TargetOID)
	_, _, err = c.Revert(ctx, target, repo, undoPreview.Approval, "t3", 2)
	require.NoError(t, err)
	rawA, err = os.ReadFile(filepath.Join(repo, "a.txt"))
	require.NoError(t, err)
	require.Equal(t, "agent-edit\n", string(rawA))

	// Cleanup removes all hidden checkpoint refs for thread t3.
	require.NoError(t, c.DeleteThreadCheckpoints(ctx, target, repo, "t3"))
	refs := runGit(t, repo, "for-each-ref", "refs/papaya/checkpoints/t3/")
	require.Empty(t, refs)
}

func TestRevertPreservesRealIndexOnSuccessAndInjectedFailure(t *testing.T) {
	c, target := newTestClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	repo := initTempRepo(t)
	_, beforeRef, err := c.Checkpoint(ctx, target, repo, "t-idx", 1, gitx.PhaseBefore)
	require.NoError(t, err)

	// Create distinct HEAD, staged, and worktree versions of a.txt, plus a
	// separately staged file staged_only.txt.
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("v2-staged\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "staged_only.txt"), []byte("staged-only\n"), 0o644))
	runGit(t, repo, "add", "a.txt", "staged_only.txt")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("v3-worktree\n"), 0o644))

	preview, err := c.PreviewRevert(ctx, target, repo, beforeRef)
	require.NoError(t, err)

	// Sanity check: HEAD != staged != worktree.
	require.Equal(t, "line1\nline2", runGit(t, repo, "show", "HEAD:a.txt"))
	require.Equal(t, "v2-staged", runGit(t, repo, "show", ":a.txt"))

	// 1. Injected failure during restore: real index must remain untouched and
	// safety checkpoint must be preserved with worktree contents.
	c.SetRevertTestHooks(nil, "", "exit 99")
	failSafetyOID, failSafetyRef, err := c.Revert(ctx, target, repo, preview.Approval, "t-idx", 1)
	require.ErrorIs(t, err, gitx.ErrRevertOutcomeUnknown)
	require.Len(t, failSafetyOID, 40)
	require.Equal(t, "refs/papaya/checkpoints/t-idx/1-pre-revert", failSafetyRef)
	require.Equal(t, failSafetyOID, runGit(t, repo, "rev-parse", "--verify", failSafetyRef))
	require.Equal(t, "v3-worktree", runGit(t, repo, "show", failSafetyOID+":a.txt"))
	require.Equal(t, "v2-staged", runGit(t, repo, "show", ":a.txt"), "real index must survive injected failure")
	require.Equal(t, "staged-only", runGit(t, repo, "show", ":staged_only.txt"), "staged new file must survive injected failure")

	// 2. Successful revert: worktree reverts to targetOID, real index stays intact.
	c.SetRevertTestHooks(nil, "", "")
	safetyOID, safetyRef, err := c.Revert(ctx, target, repo, preview.Approval, "t-idx", 2)
	require.NoError(t, err)
	rawA, err := os.ReadFile(filepath.Join(repo, "a.txt"))
	require.NoError(t, err)
	require.Equal(t, "line1\nline2\n", string(rawA))
	require.Equal(t, "v2-staged", runGit(t, repo, "show", ":a.txt"), "real index must be preserved on success")
	require.Equal(t, "staged-only", runGit(t, repo, "show", ":staged_only.txt"), "staged new file must be preserved on success")
	require.Equal(t, "line1\nline2", runGit(t, repo, "show", "HEAD:a.txt"))

	// 3. Undoing the revert via safetyOID restores v3-worktree while keeping the real index intact.
	undoPreview, err := c.PreviewRevert(ctx, target, repo, safetyRef)
	require.NoError(t, err)
	require.Equal(t, safetyOID, undoPreview.TargetOID)
	_, _, err = c.Revert(ctx, target, repo, undoPreview.Approval, "t-idx", 3)
	require.NoError(t, err)
	rawA, err = os.ReadFile(filepath.Join(repo, "a.txt"))
	require.NoError(t, err)
	require.Equal(t, "v3-worktree\n", string(rawA))
	require.Equal(t, "v2-staged", runGit(t, repo, "show", ":a.txt"))
	require.Equal(t, "staged-only", runGit(t, repo, "show", ":staged_only.txt"))
}

func TestRevertUsesImmutablePreviewCommitAfterRefMove(t *testing.T) {
	c, target := newTestClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	repo := initTempRepo(t)
	commitA := runGit(t, repo, "rev-parse", "HEAD")

	// Preview against mutable ref refs/heads/main while it points to commitA.
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("dirty\n"), 0o644))
	preview, err := c.PreviewRevert(ctx, target, repo, "refs/heads/main")
	require.NoError(t, err)
	require.Equal(t, commitA, preview.TargetOID)

	// Move refs/heads/main to a new commitB with different contents AFTER preview.
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("commit-B\n"), 0o644))
	runGit(t, repo, "add", "a.txt")
	runGit(t, repo, "commit", "-m", "move main to B")
	commitB := runGit(t, repo, "rev-parse", "HEAD")
	require.NotEqual(t, commitA, commitB)

	// Revert using the approved preview.Approval must restore commitA, not commitB.
	_, _, err = c.Revert(ctx, target, repo, preview.Approval, "t-move", 1)
	require.NoError(t, err)
	rawA, err := os.ReadFile(filepath.Join(repo, "a.txt"))
	require.NoError(t, err)
	require.Equal(t, "line1\nline2\n", string(rawA), "revert must restore immutable preview commit, not moved ref")
}

func TestRevertRefusesRetargetedWorkspaceEvenWithSameApprovedCommit(t *testing.T) {
	c, target := newTestClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Create repoA and clone it into repoB so BOTH repositories contain the
	// exact same approved commit OID.
	repoA := initTempRepo(t)
	repoB := filepath.Join(t.TempDir(), "repo-b")
	runGit(t, filepath.Dir(repoB), "clone", repoA, repoB)

	require.NoError(t, os.WriteFile(filepath.Join(repoA, "a.txt"), []byte("dirty-A\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repoB, "a.txt"), []byte("dirty-B\n"), 0o644))

	linkPath := filepath.Join(t.TempDir(), "workspace-link")
	require.NoError(t, os.Symlink(repoA, linkPath))

	preview, err := c.PreviewRevert(ctx, target, linkPath, "refs/heads/main")
	require.NoError(t, err)
	require.Equal(t, runGit(t, repoB, "rev-parse", "HEAD"), preview.TargetOID, "both repos share the approved commit")

	// Retarget the symlink from repoA to repoB after preview.
	require.NoError(t, os.Remove(linkPath))
	require.NoError(t, os.Symlink(repoB, linkPath))

	_, _, err = c.Revert(ctx, target, linkPath, preview.Approval, "t-retarget", 1)
	require.ErrorIs(t, err, gitx.ErrWorkspaceChanged)

	// Neither repoA nor repoB may have any worktree or ref mutation.
	rawA, err := os.ReadFile(filepath.Join(repoA, "a.txt"))
	require.NoError(t, err)
	require.Equal(t, "dirty-A\n", string(rawA))
	rawB, err := os.ReadFile(filepath.Join(repoB, "a.txt"))
	require.NoError(t, err)
	require.Equal(t, "dirty-B\n", string(rawB))
	require.Empty(t, runGit(t, repoA, "for-each-ref", "refs/papaya/"))
	require.Empty(t, runGit(t, repoB, "for-each-ref", "refs/papaya/"))
}

func TestRevertHoldsCanonicalWorkspaceExclusionAgainstConcurrentThreadStart(t *testing.T) {
	c, target := newTestClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	repo := initTempRepo(t)
	subDir := filepath.Join(repo, "sub")
	require.NoError(t, os.MkdirAll(subDir, 0o755))
	aliasLink := filepath.Join(t.TempDir(), "repo-alias")
	require.NoError(t, os.Symlink(repo, aliasLink))

	canonRepo, err := c.CanonicalRoot(ctx, target, repo)
	require.NoError(t, err)
	canonSub, err := c.CanonicalRoot(ctx, target, subDir)
	require.NoError(t, err)
	canonAlias, err := c.CanonicalRoot(ctx, target, aliasLink)
	require.NoError(t, err)
	require.Equal(t, canonRepo, canonSub)
	require.Equal(t, canonRepo, canonAlias)

	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("edited\n"), 0o644))
	preview, err := c.PreviewRevert(ctx, target, aliasLink, "HEAD")
	require.NoError(t, err)

	entered := make(chan struct{})
	release := make(chan struct{})
	c.SetRevertTestHooks(func() {
		close(entered)
		<-release
	}, "", "")

	revertErrCh := make(chan error, 1)
	go func() {
		_, _, rerr := c.Revert(ctx, target, aliasLink, preview.Approval, "t-rev", 1)
		revertErrCh <- rerr
	}()

	<-entered
	// While Revert holds the canonical workspace exclusion, a concurrent thread
	// start on the same checkout (resolved via repo or subdir) must be refused.
	_, err = c.Guard().AcquireThread(target.Host, canonSub, "t-concurrent")
	require.ErrorIs(t, err, gitx.ErrRevertInProgress)

	close(release)
	require.NoError(t, <-revertErrCh)

	// After Revert finishes, thread start succeeds again.
	relThread, err := c.Guard().AcquireThread(target.Host, canonRepo, "t-concurrent")
	require.NoError(t, err)
	relThread()
}

func TestRevertConnectionLossAfterMutationPreservesCheckpointAndReportsUnknown(t *testing.T) {
	c, target, srv := newTestClientWithServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	repo := initTempRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("pre-drop-work\n"), 0o644))
	preview, err := c.PreviewRevert(ctx, target, repo, "HEAD")
	require.NoError(t, err)

	// Signal file created right after __PAPAYA_MUTATING__ is flushed; test drops
	// the SSH connection before restore completes.
	signalFile := filepath.Join(t.TempDir(), "mutating.flag")
	c.SetRevertTestHooks(nil, "", "touch '"+signalFile+"'; sleep 10")

	go func() {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(signalFile); err == nil {
				time.Sleep(100 * time.Millisecond)
				srv.DropAllConns()
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()

	safetyOID, safetyRef, err := c.Revert(ctx, target, repo, preview.Approval, "t-drop", 1)
	require.ErrorIs(t, err, gitx.ErrRevertOutcomeUnknown)
	require.Len(t, safetyOID, 40)
	require.Equal(t, "refs/papaya/checkpoints/t-drop/1-pre-revert", safetyRef)

	// Pre-revert safety checkpoint must be preserved in git with the pre-drop worktree.
	require.Equal(t, safetyOID, runGit(t, repo, "rev-parse", "--verify", safetyRef))
	require.Equal(t, "pre-drop-work", runGit(t, repo, "show", safetyOID+":a.txt"))
}

func TestRevertConnectionLossWithMarkersWithheldReportsUnknownAndPreservesRef(t *testing.T) {
	c, target, srv := newTestClientWithServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	repo := initTempRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("silent-drop-work\n"), 0o644))
	preview, err := c.PreviewRevert(ctx, target, repo, "HEAD")
	require.NoError(t, err)

	// Discard stdout before any marker is emitted, touch the signal file, and
	// pause so the test drops the SSH connection while ZERO marker bytes ever
	// reach the hub.
	signalFile := filepath.Join(t.TempDir(), "silent.flag")
	c.SetRevertTestHooks(nil, "exec >/dev/null; touch '"+signalFile+"'; sleep 10", "")

	go func() {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(signalFile); err == nil {
				srv.DropAllConns()
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()

	safetyOID, safetyRef, err := c.Revert(ctx, target, repo, preview.Approval, "t-silent-drop", 1)
	require.ErrorIs(t, err, gitx.ErrRevertOutcomeUnknown, "post-handoff disconnect without markers must still classify as unknown")
	require.Empty(t, safetyOID, "markers were withheld so hub did not observe safetyOID on stdout")
	require.Equal(t, "refs/papaya/checkpoints/t-silent-drop/1-pre-revert", safetyRef)

	// The known safetyRef is preserved in git for reconciliation.
	preservedOID := runGit(t, repo, "rev-parse", "--verify", safetyRef)
	require.Len(t, preservedOID, 40)
	require.Equal(t, "silent-drop-work", runGit(t, repo, "show", preservedOID+":a.txt"))
}
