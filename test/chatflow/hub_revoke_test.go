//go:build linux

package chatflow

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
)

// Case 6c. The approving person's authority ends while their approval is
// queued on a live attachment, and the machine stays trusted
// (reviews/chat-wire-e151221.md finding 1; 12 T7, the dequeue is the last
// cancellable point, checked against the authorisation stored with the
// row). Each case answers an approval from the phone's session, holds the
// manager's sender just before it asks the dispatch gate, ends that
// authority through the hub's own route (or the clock), and lets the sender
// go on: the answer is durably undeliverable with the reason, the real
// runner's own log has no answer in it, the request is undeliverable and
// not answered-and-delivered, and the machine was never quarantined nor the
// attachment replaced. Then a fresh authorised command on the same thread
// reaches the runner.
func TestHubRevokedApprovalIsNotSentOnALiveAttachment(t *testing.T) {
	for _, tc := range []struct {
		name string
		// revoke ends the authority of the session cookie; fresh returns a
		// new session cookie for the phone afterwards.
		revoke func(h *hubEnv, cookie string)
		fresh  func(h *hubEnv) string
	}{
		{
			name: "session ended",
			revoke: func(h *hubEnv, cookie string) {
				code, body, _ := h.call(phone, "DELETE", "/api/chat/session", nil, cookie)
				require.Equalf(h.t, http.StatusNoContent, code, "end the session: %s", body)
			},
			fresh: func(h *hubEnv) string { return h.mint() },
		},
		{
			name: "approving device removed",
			revoke: func(h *hubEnv, cookie string) {
				code, body, _ := h.call(phone, "DELETE", "/api/chat/devices/"+phone.node, nil, cookie)
				require.Equalf(h.t, http.StatusNoContent, code, "remove the device: %s", body)
			},
			fresh: func(h *hubEnv) string { return h.bootstrap() },
		},
		{
			name: "session expired by the clock",
			revoke: func(h *hubEnv, _ string) {
				// No route, no policy change: only the hub's clock passes the
				// session's end (12 hours, the default lifetime).
				h.skew.Add(int64(12*time.Hour + time.Minute))
			},
			fresh: func(h *hubEnv) string { return h.mint() },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHubEnv(t)
			h.adapter.setExtra("--fixture", recording("02-approve.ndjson"))
			cookie := h.bootstrap()
			s := h.dial(phone, cookie)
			s.waitApproval(agent.ApprovalHere)
			th := h.createThread(cookie, map[string]string{"permMode": agent.ModeSupervised})
			s.subscribe(th.ID)
			a := s.sendOK(th.ID, "Use the Bash tool to run exactly: touch d.txt   Then say done in one word.")
			req := s.waitPendingRequest(th.ID, a.RunID)
			dials := h.dialer.Dials.Load()

			// The next dispatch (the answer) is held just before the gate.
			reached, release := make(chan struct{}), make(chan struct{})
			var reachedOnce, releaseOnce sync.Once
			letGo := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(letGo)
			hold := func(string) {
				reachedOnce.Do(func() {
					close(reached)
					<-release
				})
			}
			h.beforeDispatch.Store(&hold)

			ack := s.do(map[string]any{"type": agent.CmdRequestRespond, "requestId": req.ID, "decision": agent.DecideAllow})
			require.Truef(t, ack.OK, "allow: %s", ack.raw)
			select {
			case <-reached:
			case <-time.After(waitTimeout):
				t.Fatal("the answer never reached the dispatch gate")
			}

			tc.revoke(h, cookie)
			for _, r := range h.settings.MachineIDs() {
				require.Falsef(t, r.Changed, "the machine was quarantined: %+v", r)
			}
			require.Equal(t, dials, h.dialer.Dials.Load(), "the attachment was dropped or replaced")
			letGo()

			var row store.OutboxEntry
			h.eventually("the answer recorded undeliverable", func() (bool, string) {
				rows, err := h.chat.Store.ListOutbox(h.ctx, th.ID)
				if err != nil {
					return false, err.Error()
				}
				for _, r := range rows {
					if r.Kind == "respond" && r.RequestID == req.ID {
						row = r
						return r.State == store.OutboxUndeliverable, r.State
					}
				}
				return false, "no row for the answer"
			})
			require.Equal(t, "the approval was withdrawn before it was sent", row.Reason)
			require.Equal(t, store.AuthorityPerson, row.Authority, "the answer was stored as authority-bearing")
			require.Equal(t, robinLogin, row.Login)
			require.Equal(t, phone.node, row.Node)
			for _, l := range h.runnerLog(th.ID) {
				require.Falsef(t, l.Src == runner.SrcHub && (l.ID == row.ID || bytes.Contains(l.Line, []byte(`"control_response"`))),
					"the answer reached the runner: %s", l.Line)
			}
			stored, err := h.chat.Store.GetRequest(h.ctx, req.ID)
			require.NoError(t, err)
			require.Equal(t, agent.ReqUndeliverable, stored.Status, "the request must not read as delivered")
			h.beforeDispatch.Store(nil)

			// Fresh authorised commands on the same thread, from a new
			// session: a stop (the pilot offers no steering) whose line
			// reaches the runner, then, once the run has ended, a new message
			// that runs to completion.
			cookie2 := tc.fresh(h)
			s2 := h.dial(phone, cookie2)
			s2.waitApproval(agent.ApprovalHere)
			s2.subscribe(th.ID)
			stop := s2.do(map[string]any{"type": agent.CmdRunInterrupt, "threadId": th.ID})
			require.Truef(t, stop.OK, "a fresh stop: %s", stop.raw)
			var sent store.OutboxEntry
			h.eventually("the fresh stop sent", func() (bool, string) {
				rows, err := h.chat.Store.ListOutbox(h.ctx, th.ID)
				if err != nil {
					return false, err.Error()
				}
				for _, r := range rows {
					if r.Kind == "interrupt" {
						sent = r
					}
				}
				return sent.State == store.OutboxSent, sent.ID + ":" + sent.State + ":" + sent.Reason
			})
			require.NotEmpty(t, hubLines(h.runnerLog(th.ID), sent.ID), "the fresh stop is not in the runner's log")
			s2.waitRunEnded(th.ID, a.RunID)
			h.adapter.setExtra("--synthetic")
			a2 := s2.sendOK(th.ID, "Say hello.")
			run := s2.waitRunEnded(th.ID, a2.RunID)
			require.Equal(t, agent.RunCompleted, run.Status, "run failure: %+v", run.Failure)
			again, err := h.chat.Store.ListOutbox(h.ctx, th.ID)
			require.NoError(t, err)
			for _, r := range again {
				if r.ID == row.ID {
					require.Equal(t, store.OutboxUndeliverable, r.State, "the withdrawn answer came back")
				}
			}
		})
	}
}

// twoTurnFixture is the approval recording with a second, plain turn after
// it: the turn's opening lines and its closing answer replayed again (the
// fake agent patches the turn's id), its message id made distinct.
func twoTurnFixture(t *testing.T, dir string) string {
	t.Helper()
	raw, err := os.ReadFile(recording("02-approve.ndjson"))
	require.NoError(t, err)
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	require.Len(t, lines, 47, "the recording changed; adjust the second turn")
	second := append([]string{lines[2], lines[3], lines[4]}, lines[38:47]...)
	text := strings.Join(lines, "\n") + "\n" +
		strings.ReplaceAll(strings.Join(second, "\n"), "msg_01Fake000000000000000003", "msg_second_turn_0000000000") + "\n"
	p := filepath.Join(dir, "two-turns.ndjson")
	require.NoError(t, os.WriteFile(p, []byte(text), 0o600))
	return p
}

// Case 6d. A message queued behind a running turn is decided by the person
// who sent it, not by the manager that starts it later (the follow-up to
// reviews/chat-wire-e151221.md finding 1). Message A runs and waits for an
// approval; message B is queued from the same session; that session is
// ended through the real route while A still runs; a new session queues C
// and approves A. When A finishes, B's turn is refused at the dispatch gate:
// it never reaches the real runner's log, its run is cancelled with a notice
// the person can read, and C, from the live session, runs to completion.
func TestHubQueuedMessageOfAnEndedSessionIsNotSent(t *testing.T) {
	h := newHubEnv(t)
	h.adapter.setExtra("--fixture", twoTurnFixture(t, h.dir))
	cookie := h.bootstrap()
	s := h.dial(phone, cookie)
	s.waitApproval(agent.ApprovalHere)
	th := h.createThread(cookie, map[string]string{"permMode": agent.ModeSupervised})
	s.subscribe(th.ID)
	a := s.sendOK(th.ID, "Use the Bash tool to run exactly: touch d.txt   Then say done in one word.")
	req := s.waitPendingRequest(th.ID, a.RunID)

	b := s.do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "Message B, queued."})
	require.Truef(t, b.OK, "queue B: %s", b.raw)
	bRun, err := h.chat.Store.GetRun(h.ctx, b.RunID)
	require.NoError(t, err)
	require.Equal(t, agent.RunQueued, bRun.Status)

	code, body, _ := h.call(phone, "DELETE", "/api/chat/session", nil, cookie)
	require.Equalf(t, http.StatusNoContent, code, "end the session: %s", body)

	cookie2 := h.mint()
	s2 := h.dial(phone, cookie2)
	s2.waitApproval(agent.ApprovalHere)
	s2.subscribe(th.ID)
	c := s2.do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "Message C, say done."})
	require.Truef(t, c.OK, "queue C: %s", c.raw)
	ack := s2.do(map[string]any{"type": agent.CmdRequestRespond, "requestId": req.ID, "decision": agent.DecideAllow})
	require.Truef(t, ack.OK, "allow A: %s", ack.raw)

	require.Equal(t, agent.RunCompleted, s2.waitRunEnded(th.ID, a.RunID).Status)
	runC := s2.waitRunEnded(th.ID, c.RunID)
	require.Equal(t, agent.RunCompleted, runC.Status, "run failure: %+v", runC.Failure)
	bRun, err = h.chat.Store.GetRun(h.ctx, b.RunID)
	require.NoError(t, err)
	require.Equal(t, agent.RunCancelled, bRun.Status, "B never reached the agent")

	bTurn := strings.TrimPrefix(b.ItemID, th.ID+"/user:")
	cTurn := strings.TrimPrefix(c.ItemID, th.ID+"/user:")
	rows, err := h.chat.Store.ListOutbox(h.ctx, th.ID)
	require.NoError(t, err)
	var bRow store.OutboxEntry
	for _, r := range rows {
		if r.ID == bTurn {
			bRow = r
		}
	}
	require.Equal(t, store.OutboxUndeliverable, bRow.State, "B's turn: %+v", bRow)
	require.Equal(t, "the session that sent it ended or its access changed before it was sent", bRow.Reason)
	require.Equal(t, store.AuthorityPerson, bRow.Authority, "B's turn carries its sender's authorisation, not the manager's")
	require.Equal(t, robinLogin, bRow.Login)
	require.Equal(t, phone.node, bRow.Node)
	lines := h.runnerLog(th.ID)
	require.Empty(t, hubLines(lines, bTurn), "B reached the runner")
	require.NotEmpty(t, hubLines(lines, cTurn), "C is not in the runner's log")
	for _, l := range lines {
		require.Falsef(t, l.Src == runner.SrcHub && bytes.Contains(l.Line, []byte("Message B, queued.")), "B's text reached the runner: %s", l.Line)
	}
	items, _, err := h.chat.Store.ListItems(h.ctx, th.ID, 0, "")
	require.NoError(t, err)
	notice := ""
	for _, it := range items {
		if it.Type == agent.ItemNotice && bytes.Contains(it.Payload, []byte(bRow.Reason)) {
			notice = string(it.Payload)
		}
	}
	require.Contains(t, notice, "Your message was not sent: "+bRow.Reason, "the person is told")
	require.Contains(t, notice, "Send it again")
}
