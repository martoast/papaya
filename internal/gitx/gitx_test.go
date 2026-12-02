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

func newTestClient(t *testing.T) (*gitx.Client, gitx.Target) {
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
	return c, gitx.Target{Host: "devbox-1", User: "tester"}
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
	_, beforeRef, err := c.Checkpoint(ctx, target, repo, "t3", 1, gitx.PhaseBefore)
	require.NoError(t, err)

	// Agent edits a.txt, adds newfile.txt, deletes gone.txt.
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.txt"), []byte("agent-edit\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "newfile.txt"), []byte("brand new\n"), 0o644))
	require.NoError(t, os.Remove(filepath.Join(repo, "gone.txt")))

	// Rule 1 (§7.3): refused when another live thread shares the same folder.
	_, _, err = c.Revert(ctx, target, repo, "t3", 1, beforeRef, 2)
	require.ErrorIs(t, err, gitx.ErrRevertUnsafe)
	rawA, err := os.ReadFile(filepath.Join(repo, "a.txt"))
	require.NoError(t, err)
	require.Equal(t, "agent-edit\n", string(rawA), "refused revert must not touch files")

	// Rule 2 (§7.3): PreviewRevert lists files that will change without modifying worktree.
	preview, err := c.PreviewRevert(ctx, target, repo, beforeRef)
	require.NoError(t, err)
	require.Len(t, preview, 3)

	// Missing target ref fails with ErrRefNotFound without creating an orphan pre-revert checkpoint.
	_, err = c.PreviewRevert(ctx, target, repo, "refs/papaya/checkpoints/t3/99-before")
	require.ErrorIs(t, err, gitx.ErrRefNotFound)
	_, _, err = c.Revert(ctx, target, repo, "t3", 99, "refs/papaya/checkpoints/t3/99-before", 1)
	require.ErrorIs(t, err, gitx.ErrRefNotFound)
	require.Empty(t, runGit(t, repo, "for-each-ref", "refs/papaya/checkpoints/t3/99-pre-revert"))

	// Rule 3 (§7.3): Revert takes pre-revert safety checkpoint first and restores worktree.
	safetyOID, safetyRef, err := c.Revert(ctx, target, repo, "t3", 1, beforeRef, 1)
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

	// Safety checkpoint allows undoing the revert itself!
	_, _, err = c.Revert(ctx, target, repo, "t3", 2, safetyRef, 1)
	require.NoError(t, err)
	rawA, err = os.ReadFile(filepath.Join(repo, "a.txt"))
	require.NoError(t, err)
	require.Equal(t, "agent-edit\n", string(rawA))

	// Cleanup removes all hidden checkpoint refs for thread t3.
	require.NoError(t, c.DeleteThreadCheckpoints(ctx, target, repo, "t3"))
	refs := runGit(t, repo, "for-each-ref", "refs/papaya/checkpoints/t3/")
	require.Empty(t, refs)
}
