package threads

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
)

// The evidence a deletion needs (reviews/release-0.4b-5a7aa16.md, blocking):
// only an answer of papaya-runner itself counts, and absence of a thread's
// state counts only for a thread that never ran a process or whose drain is
// already recorded.

// hasState says whether the fake runner still holds state for the thread.
func hasState(h *harness, threadID string) bool {
	h.r.mu.Lock()
	defer h.r.mu.Unlock()
	t, ok := h.r.threads[threadID]
	return ok && len(t.log) > 0
}

// pendingWith checks that the deletion of threadID waits for m1, telling
// the person says, with the claim kept, nothing removed and no drain
// recorded.
func pendingWith(t *testing.T, h *harness, d *deletions, out DeleteOutcome, threadID, says string) {
	t.Helper()
	want := "Deleting: waiting for m1"
	if says != "" {
		want += ": " + says
	}
	if out.Done || out.Machine != "m1" || out.Status != want {
		t.Fatalf("outcome %+v, want pending with %q", out, want)
	}
	got := h.thread(threadID)
	if got.DeletingAt == 0 || got.Attention != (agent.Attention{Kind: agent.AttentionDeleting, Text: want}) {
		t.Fatalf("thread %+v, want marked deleting with %q", got, want)
	}
	if deleted, releases := d.counts(); len(deleted) != 0 || releases != 0 {
		t.Fatalf("deleted %q, %d claim releases while pending", deleted, releases)
	}
	if slices.Contains(deleteAudit(t, h, threadID), "thread.delete.step/exit_confirmed/alice") {
		t.Fatalf("a drain was recorded without the runner's answer: %q", deleteAudit(t, h, threadID))
	}
}

// The runner executable missing proves nothing: the deletion waits, saying
// the runner is not installed there any more, with the agent running, its
// state on the machine and the claim kept; the hub tries to install it
// again, and once that works the deletion stops the agent, gets the drain
// confirmed and has the runner remove the state.
func TestDeleteWithTheRunnerExecutableMissing(t *testing.T) {
	h := newHarness(t)
	d := &deletions{}
	withDeletions(h, d)
	th := idleThread(t, h)
	setRunner(h, func(r *fakeRunner) { r.binMissing, r.reinstallFails = true, true })
	ensured := func() int { h.r.mu.Lock(); defer h.r.mu.Unlock(); return h.r.ensured }
	before := ensured()

	out, err := deleteNow(h, alice, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	pendingWith(t, h, d, out, th.ID, saysNotInstalled)
	if ensured() != before+1 {
		t.Fatalf("%d installs tried, want one", ensured()-before)
	}
	if !hasState(h, th.ID) || h.r.running(th.ID) == "" {
		t.Fatal("the agent or its state is gone while the runner is missing")
	}
	if n := len(h.r.stopsOf()) + len(h.r.cliStopsOf()) + len(h.r.removedOf()); n != 0 {
		t.Fatalf("something was stopped or removed without the runner: %q %q %q", h.r.stopsOf(), h.r.cliStopsOf(), h.r.removedOf())
	}

	// The install works again: the repeated DELETE reinstalls, then drains.
	setRunner(h, func(r *fakeRunner) { r.reinstallFails = false })
	out, err = deleteNow(h, alice, th.ID)
	if err != nil || !out.Done {
		t.Fatalf("after the reinstall: %+v, %v", out, err)
	}
	if got := h.r.cliStopsOf(); !slices.Equal(got, []string{th.ID}) {
		t.Fatalf("runner stops %q, want the drain confirmed once", got)
	}
	if got := h.r.removedOf(); !slices.Equal(got, []string{th.ID}) {
		t.Fatalf("removed %q", got)
	}
	storeIsEmptyOf(t, h, th.ID)
	want := []string{"thread.delete/started/alice", "thread.delete.runner/unresolved/alice", "thread.delete.step/stop_requested/alice",
		"thread.delete.step/exit_confirmed/alice", "thread.delete.step/state_removed/alice", "thread.delete.step/claim_released/alice",
		"thread.delete/ok/alice"}
	if got := deleteAudit(t, h, th.ID); !slices.Equal(got, want) {
		t.Fatalf("audit %q, want %q", got, want)
	}
}

// A thread that was launched (a writer generation stored) but never ran a
// process, whose state the runner finds positively absent: confirmed
// absence, the deletion completes.
func TestDeleteANeverRunThreadWithNoState(t *testing.T) {
	h := newHarness(t)
	d := &deletions{}
	withDeletions(h, d)
	th := h.create(echoAgent())
	gen := int64(1)
	if _, err := h.st.CommitBatch(context.Background(), th.ID, store.Batch{ThreadPatch: &store.ThreadPatch{AttachGen: &gen}}); err != nil {
		t.Fatal(err)
	}
	if ranAProcess(h.thread(th.ID)) {
		t.Fatal("the case needs a thread that never ran a process")
	}
	mustDelete(h, alice, th.ID)
	storeIsEmptyOf(t, h, th.ID)
	// Deleted is called as the deletion's job ends, after its answer.
	waitFor(t, "the removal reported", func() bool { deleted, _ := d.counts(); return len(deleted) == 1 })
	if deleted, releases := d.counts(); !slices.Equal(deleted, []string{th.ID}) || releases != 1 {
		t.Fatalf("deleted %q, %d releases", deleted, releases)
	}
}

// A thread that ran a process and whose state is found absent before any
// drain was recorded (someone removed it under a possibly live agent):
// unknown, so the deletion waits and says so, retry after retry.
func TestDeleteALaunchedThreadWhoseStateVanished(t *testing.T) {
	h := newHarness(t)
	d := &deletions{}
	withDeletions(h, d)
	th := idleThread(t, h)
	if !ranAProcess(h.thread(th.ID)) {
		t.Fatal("the case needs a thread that ran a process")
	}
	setRunner(h, func(r *fakeRunner) { delete(r.threads, th.ID) })

	out, err := deleteNow(h, alice, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	pendingWith(t, h, d, out, th.ID, saysStateUnknown)
	out, err = deleteNow(h, alice, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	pendingWith(t, h, d, out, th.ID, saysStateUnknown)
}

// Absence after a recorded drain is accepted: the drain was confirmed (the
// removal refused), then the state disappeared; the next attempt completes
// without stopping again.
func TestDeleteAcceptsAbsenceAfterARecordedDrain(t *testing.T) {
	h := newHarness(t)
	d := &deletions{}
	withDeletions(h, d)
	th := idleThread(t, h)
	setRunner(h, func(r *fakeRunner) { r.keepState = true })
	if out, err := deleteNow(h, alice, th.ID); err != nil || out.Done {
		t.Fatalf("%+v, %v; want pending", out, err)
	}
	if !slices.Contains(deleteAudit(t, h, th.ID), "thread.delete.step/exit_confirmed/alice") {
		t.Fatal("the drain was not recorded")
	}
	cli := len(h.r.cliStopsOf())
	setRunner(h, func(r *fakeRunner) { r.keepState = false; delete(r.threads, th.ID) })
	mustDelete(h, alice, th.ID)
	if len(h.r.cliStopsOf()) != cli {
		t.Fatal("a recorded drain was asked for again")
	}
	storeIsEmptyOf(t, h, th.ID)
}

// State the runner cannot inspect proves nothing: pending, the agent and its
// state kept, until the runner can look again.
func TestDeleteWithUninspectableState(t *testing.T) {
	h := newHarness(t)
	d := &deletions{}
	withDeletions(h, d)
	th := idleThread(t, h)
	setRunner(h, func(r *fakeRunner) { r.uninspectable = true })
	out, err := deleteNow(h, alice, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	pendingWith(t, h, d, out, th.ID, saysUninspectable)
	if !hasState(h, th.ID) || h.r.running(th.ID) == "" || len(h.r.removedOf()) != 0 {
		t.Fatal("the agent or its state was touched")
	}
	setRunner(h, func(r *fakeRunner) { r.uninspectable = false })
	mustDelete(h, alice, th.ID)
	storeIsEmptyOf(t, h, th.ID)
}

// The removal from the store and the record of the deletion's end are one
// transaction: when it fails, the thread is still stored (being deleted)
// and no "ok" is recorded; the next attempt commits both.
func TestDeleteCommitsItsEndWithTheRecords(t *testing.T) {
	h := newHarness(t)
	d := &deletions{}
	withDeletions(h, d)
	th := idleThread(t, h)
	h.mem.SetDeleteAuditedErr(errors.New("disk full"))
	out, err := deleteNow(h, alice, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	if out.Done || out.Status != textDeletingRetry {
		t.Fatalf("outcome %+v, want the hub retrying", out)
	}
	if got := h.thread(th.ID); got.DeletingAt == 0 {
		t.Fatal("the thread is no longer being deleted")
	}
	for _, e := range deleteAudit(t, h, th.ID) {
		if strings.HasPrefix(e, "thread.delete/ok/") {
			t.Fatalf("the end was recorded without the removal: %q", deleteAudit(t, h, th.ID))
		}
	}
	h.mem.SetDeleteAuditedErr(nil)
	mustDelete(h, alice, th.ID)
	storeIsEmptyOf(t, h, th.ID)
	n := 0
	for _, e := range deleteAudit(t, h, th.ID) {
		if e == "thread.delete/ok/alice" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d ok entries: %q", n, deleteAudit(t, h, th.ID))
	}
}

// A papaya-runner older than its remove subcommand: the hub installs its
// own version through the normal path and removes with it.
func TestDeleteWithARunnerOlderThanRemove(t *testing.T) {
	h := newHarness(t)
	d := &deletions{}
	withDeletions(h, d)
	th := idleThread(t, h)
	old := &oldRunner{fakeRunner: h.r}
	h.m.Close()
	cfg := Config{
		Store: h.st, Adapters: map[string]agent.Adapter{agent.KindClaude: h.adapter}, Runners: old,
		Now: func() int64 { return testNow + h.clock.Load() }, NewID: h.newID,
		NewTimer: h.timers.newTimer, CommitGate: h.commitGate, DispatchGate: h.dispatchGate, Machine: h.machine,
	}
	d.wire(&cfg)
	h.m = New(cfg)
	t.Cleanup(h.m.Close)
	mustDelete(h, alice, th.ID)
	if !old.upgraded {
		t.Fatal("the runner was not installed again")
	}
	storeIsEmptyOf(t, h, th.ID)
}

// oldRunner answers remove as a runner without the subcommand does until
// EnsureBinary installs the current one.
type oldRunner struct {
	*fakeRunner
	upgraded bool
}

func (r *oldRunner) EnsureBinary(ctx context.Context, tg runner.Target) (string, error) {
	r.upgraded = true
	return r.fakeRunner.EnsureBinary(ctx, tg)
}

func (r *oldRunner) RemoveState(ctx context.Context, tg runner.Target, threadID string) error {
	if !r.upgraded {
		return errors.New(`runner: remove state ` + threadID + `: Process exited with status 1 (papaya-runner: unknown subcommand "remove")`)
	}
	return r.fakeRunner.RemoveState(ctx, tg, threadID)
}
