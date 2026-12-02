# 7. Git: checkpoints, diffs, revert, worktrees

Seeing exactly what an agent changed, and being able to undo it, is what makes
a chat interface trustworthy for code. All of this runs as git commands on the
machine over SSH. Each operation is one shell script per call, so it costs one
round trip.

Everything here applies only when the thread's folder is inside a git
repository. Otherwise the thread simply has no diff pane.

## 7.1 Checkpoints

A checkpoint is a snapshot of the working tree stored as a commit that no
branch points to. The user's branch, staging area and history are never
touched.

Taken twice per run: just before the turn starts, and after it ends.

```sh
# one script, run in the thread's cwd
export GIT_INDEX_FILE="$(mktemp)"            # a temporary index: the real staging area is untouched
git read-tree --reset HEAD
git add -A                                    # respects .gitignore
tree=$(git write-tree)
oid=$(git commit-tree "$tree" -p HEAD -m "papaya checkpoint thread=<id> run=<n> at=<before|after>")
git update-ref "refs/papaya/checkpoints/<thread>/<n>-<before|after>" "$oid"
rm -f "$GIT_INDEX_FILE"
echo "$oid"
```

- `HEAD` is the parent, so commits the agent made during the turn count as the
  agent's work.
- Refs live under `refs/papaya/`, outside `refs/heads`, so they are not pushed
  and do not show up as branches.
- The before-turn checkpoint has a 5 second budget. If the repository is too
  large to snapshot in time, the turn starts anyway and that run has no diff.
- The after-turn checkpoint runs after the run is marked complete, so a slow
  snapshot never makes the agent look busy.

Cleanup: when a thread is deleted, its refs are removed with
`git update-ref -d`. Checkpoints older than 30 days on settled threads are
removed the same way.

## 7.2 The diff of a turn

`git diff <before> <after>` between a run's two checkpoints, as `--numstat`
for the summary and as a patch for the pane.

- The end of each run shows a `checkpoint` item: "4 files changed, +120 -31",
  with the file list.
- Clicking opens the diff pane on the right: file list, unified or split view,
  syntax highlighting.
- Selecting lines in the diff and choosing "comment" puts a reference chip in
  the composer (`path:line-line` plus the selected text) so the next message
  can say "this part is wrong".
- "Whole thread" shows the diff from the first checkpoint to now.

File edits also carry their own small diff in the timeline (`file_change`
items), from the tool call itself. The checkpoint diff is the trustworthy one:
it includes changes made by shell commands.

## 7.3 Revert

"Undo this turn's file changes":

```sh
git restore --source <before-ref> --worktree --staged -- .
git clean -fd -- .
git reset -q
```

Rules:

- Offered only when no other live thread uses the same folder. Two agents in
  one checkout make "this turn's changes" meaningless.
- Asks for confirmation and names the files that will change.
- Takes a checkpoint first, so the revert itself can be undone.
- Does not rewind the conversation in v1. The agent is told in the next
  message that the files were reverted. Rewinding the conversation as well
  ("edit from here", using `--resume-session-at`) is a later phase.

## 7.4 Worktrees

Optional, per thread, off by default. The standing instruction for this box is
already "work in a worktree, never in `~/projects/<name>`", because deploys run
`git reset --hard` there. This makes that the easy path.

New thread, "Workspace: new worktree from `<branch>`":

```sh
git worktree add -b papaya/<slug> "<worktrees-dir>/<repo>/<slug>" "<base>"
```

- `<worktrees-dir>` defaults to `~/.local/share/papaya/worktrees`.
- A project can declare a setup command (for example `npm ci`, or copying
  `.env`) in `.papaya.json` at the repository root. It runs once after the
  worktree is created, shown as a "Setting up workspace" phase with its output.
- The thread's `cwd` is the worktree; its header shows the branch.

Cleanup is deliberate, because disks here are small:

- A settled or deleted thread's worktree is removed after 7 days, never when it
  has uncommitted changes or unpushed commits, and never while a session uses
  it. The branch is kept.
- The machine screen lists worktrees with their size and a remove button.

Not in v1: multi-repository projects, sparse checkouts, copy-on-write clones.

## 7.5 Commit, push and pull requests

No buttons in v1. The agent already does these when asked. On this setup a
push to a default branch is a deploy, so a one-click push is a hazard. If
added later, it is offered only on `papaya/*` worktree branches.

Later, cheap to add: a pull request badge on the thread (from
`gh pr view --json` for the thread's branch) and a "watch this PR" option that
wakes the agent when checks fail.
