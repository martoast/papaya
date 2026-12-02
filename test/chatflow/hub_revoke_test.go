//go:build linux

package chatflow

import (
	"bytes"
	"net/http"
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
