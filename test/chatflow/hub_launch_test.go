//go:build linux

package chatflow

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
)

// Case 6e. A full-access message whose sender's authority ends while its
// agent is being launched never launches one (reviews/chat-wire-618c51d.md,
// blocking 1). papaya-runner is not on the machine when the test starts.
// The phone sends on a new full-access thread; the hub installs the runner
// and asks its dispatch gate whether the launch may go ahead, and the test
// holds that question just before Start. The authority ends (the session
// ended through the real route; or the hub stops and starts again, which
// moves the policy version), the question goes on: the real runner never
// made the thread's state directory (no runner, no log, no process record),
// the turn is undeliverable and the run cancelled, the person is told. A
// fresh session's message on the same thread then starts the agent and runs
// to completion.
func TestHubRevokedLaunchStartsNoAgent(t *testing.T) {
	for _, restart := range []bool{false, true} {
		name := "session ended"
		if restart {
			name = "hub restart"
		}
		t.Run(name, func(t *testing.T) {
			h := newHubEnv(t)
			h.adapter.setExtra("--synthetic")
			_, err := os.Stat(h.remoteBin)
			require.Truef(t, os.IsNotExist(err), "papaya-runner is already on the machine: %v", err)
			cookie := h.bootstrap()
			s := h.dial(phone, cookie)
			s.waitApproval(agent.ApprovalHere)
			th := h.createThread(cookie, map[string]string{"permMode": agent.ModeFull})
			require.Equal(t, agent.ModeFull, th.PermMode)
			s.subscribe(th.ID)

			// The launch asks the gate twice: before installing the runner,
			// and just before Start, holding the answer through Start. The
			// second question is held.
			reached, release := make(chan struct{}), make(chan struct{})
			var mu sync.Mutex
			var releaseOnce sync.Once
			letGo := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(letGo)
			n := 0
			hold := func(string) {
				mu.Lock()
				n++
				mine := n == 2
				mu.Unlock()
				if mine {
					close(reached)
					<-release
				}
			}
			h.beforeDispatch.Store(&hold)

			a := s.sendOK(th.ID, "Say hello.")
			select {
			case <-reached:
			case <-time.After(waitTimeout):
				t.Fatal("the launch never reached the dispatch gate")
			}
			_, err = os.Stat(h.remoteBin)
			require.NoError(t, err, "the runner was installed before the launch was asked")

			threadDir := filepath.Join(h.runnerDir, "threads", th.ID)
			if restart {
				// The hub stops while the launch is held: its gate refuses
				// once it is closing, and the new hub's start moves the
				// policy version, so nothing decided before the restart is
				// current any more.
				stopped := make(chan struct{})
				go func() {
					defer close(stopped)
					h.stop()
				}()
				h.eventually("the stopping hub's gate refusing", func() (bool, string) {
					_, ok, why := h.chat.Chat.DispatchGate(context.Background(), threads.DispatchInfo{Machine: machine, Kind: "turn"})
					return !ok && why == threads.ReasonUntrusted, why
				})
				letGo()
				<-stopped
				h.beforeDispatch.Store(nil)
				h.start()
			} else {
				code, body, _ := h.call(phone, "DELETE", "/api/chat/session", nil, cookie)
				require.Equalf(t, http.StatusNoContent, code, "end the session: %s", body)
				letGo()
			}

			var run agent.Run
			h.eventually("the run cancelled", func() (bool, string) {
				run, err = h.chat.Store.GetRun(h.ctx, a.RunID)
				if err != nil {
					return false, err.Error()
				}
				return run.Status == agent.RunCancelled, string(run.Status)
			})
			_, err = os.Stat(threadDir)
			require.Truef(t, os.IsNotExist(err), "the runner has state for the thread (a start was made): %v", err)

			turn := strings.TrimPrefix(a.ItemID, th.ID+"/user:")
			rows, err := h.chat.Store.ListOutbox(h.ctx, th.ID)
			require.NoError(t, err)
			var row store.OutboxEntry
			for _, r := range rows {
				if r.ID == turn {
					row = r
				}
			}
			require.Equal(t, store.OutboxUndeliverable, row.State, "the turn: %+v", row)
			require.Equal(t, store.AuthorityPerson, row.Authority)
			if !restart {
				require.Equal(t, threads.ReasonMessageWithdrawn, row.Reason)
			} else {
				require.Contains(t, []string{threads.ReasonMessageWithdrawn, threads.ReasonUntrusted}, row.Reason)
			}
			items, _, err := h.chat.Store.ListItems(h.ctx, th.ID, 0, "")
			require.NoError(t, err)
			told := false
			for _, it := range items {
				told = told || (it.Type == agent.ItemNotice && strings.Contains(string(it.Payload), "Your message was not sent: "+row.Reason))
			}
			require.True(t, told, "the person is told")

			// A fresh session on the same thread: the agent starts and the
			// message runs to completion.
			cookie2 := h.mint()
			s2 := h.dial(phone, cookie2)
			s2.waitApproval(agent.ApprovalHere)
			s2.subscribe(th.ID)
			a2 := s2.sendOK(th.ID, "Say hello.")
			run2 := s2.waitRunEnded(th.ID, a2.RunID)
			require.Equal(t, agent.RunCompleted, run2.Status, "run failure: %+v", run2.Failure)
			require.NotEmpty(t, hubLines(h.runnerLog(th.ID), strings.TrimPrefix(a2.ItemID, th.ID+"/user:")), "the fresh message is not in the runner's log")
			require.Empty(t, hubLines(h.runnerLog(th.ID), turn), "the withdrawn message reached the runner")
		})
	}
}

// Case 6f. The machine is retargeted between the install and the launch
// (reviews/chat-wire-d039b30.md, blocking 1). The hub installs papaya-runner
// for a new thread's first message; just before the launch's second gate
// question (after the install, before Start), the machine's endpoint starts
// answering as another node and every connection to it is dropped. The
// launch's Start runs on the transport leased before the gate was taken,
// now dead, so it fails without reaching the machine; the next attempt dials
// with no gate held, meets the other endpoint and quarantines the machine.
// Bounded: the quarantine is recorded, no start command ever ran on the
// machine, the thread has no state there, and a policy transition (ending
// the session, which takes the gate's write side) then answers promptly.
func TestHubRetargetBetweenInstallAndLaunch(t *testing.T) {
	h := newHubEnv(t)
	h.adapter.setExtra("--synthetic")
	cookie := h.bootstrap()
	s := h.dial(phone, cookie)
	s.waitApproval(agent.ApprovalHere)
	th := h.createThread(cookie, nil)
	s.subscribe(th.ID)

	var mu sync.Mutex
	n := 0
	retargeted := make(chan struct{})
	hook := func(string) {
		mu.Lock()
		n++
		mine := n == 2
		mu.Unlock()
		if mine {
			h.net.setEndpointNode("nImpostor")
			h.ssh.DropAllConns()
			close(retargeted)
		}
	}
	h.beforeDispatch.Store(&hook)
	s.sendOK(th.ID, "Say hello.")
	select {
	case <-retargeted:
	case <-time.After(waitTimeout):
		t.Fatal("the launch never reached its second gate question")
	}
	_, err := os.Stat(h.remoteBin)
	require.NoError(t, err, "the runner was not installed before the launch")

	h.eventually("the machine to be quarantined", func() (bool, string) {
		for _, r := range h.settings.MachineIDs() {
			if r.Host == machine && r.Changed {
				return true, ""
			}
		}
		return false, fmt.Sprintf("records %+v", h.settings.MachineIDs())
	})
	for _, e := range h.ssh.Execs() {
		require.NotContainsf(t, e, " start --thread", "a start command ran on the machine: %s", e)
	}
	_, err = os.Stat(filepath.Join(h.runnerDir, "threads", th.ID))
	require.Truef(t, os.IsNotExist(err), "the runner has state for the thread (a start was made): %v", err)

	// The gate's write side is free: ending the session answers promptly.
	done := make(chan int, 1)
	go func() {
		code, _, _ := h.call(phone, "DELETE", "/api/chat/session", nil, cookie)
		done <- code
	}()
	select {
	case code := <-done:
		require.Equal(t, http.StatusNoContent, code, "end the session")
	case <-time.After(waitTimeout):
		t.Fatal("ending the session did not answer: the policy gate is stuck")
	}
}
