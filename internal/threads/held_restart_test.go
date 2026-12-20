package threads

import (
	"context"
	"testing"

	"github.com/martoast/papaya/internal/agent"
)

// A hub restart while a run is held for a switch and the old process is
// still alive (deploys restart the hub often): the new hub reattaches the
// thread, closes the old process and starts the held run on the target
// engine. Both a switch the person chose and a message's own driver.
func TestHeldRunStartsAfterARestart(t *testing.T) {
	type hold func(h *harness, id string)
	var cases []struct {
		name    string
		hold    hold
		idleOff bool
	}
	for _, tc := range []struct {
		name string
		hold hold
	}{
		{"chosen", func(h *harness, id string) {
			if ack := chooseAgent(h, id, kindOther, ""); !ack.OK {
				h.t.Fatal(ack)
			}
			h.send(id, "held")
		}},
		{"one message", func(h *harness, id string) {
			d := agent.Driver{Agent: kindOther}
			h.mustDo(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: id, Text: "held", Driver: &d})
		}},
	} {
		cases = append(cases, struct {
			name    string
			hold    hold
			idleOff bool
		}{tc.name, tc.hold, false}, struct {
			name    string
			hold    hold
			idleOff bool
		}{tc.name + ", idle close off", tc.hold, true})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := switchHarness(t)
			th := h.create(openingAgent(nil))
			h.send(th.ID, "hello")
			h.waitIdle(th.ID, 1)
			tc.hold(h, th.ID)
			waitFor(t, "the held run queued", func() bool { return h.thread(th.ID).QueuedCount == 1 })
			if got := h.thread(th.ID); got.RunnerProc == "" {
				t.Fatalf("the old process must still be alive: %+v", got)
			}

			h.m.Close()
			if tc.idleOff {
				// A hub with idle close turned off still finishes a switch.
				h.idleClose = 0
			}
			h.m = h.newManager()
			if err := h.m.Resume(context.Background()); err != nil {
				t.Fatal(err)
			}
			// The new hub asks the old process to close; the runner does.
			waitFor(t, "the old process closed", func() bool { return h.r.idleClose(th.ID) })
			h.waitIdle(th.ID, 2)
			if r := h.runs(th.ID)[1]; r.Agent != kindOther || r.Status != agent.RunCompleted || r.HandoffItemID == "" {
				t.Fatalf("the held run after the restart: %+v", r)
			}
		})
	}
}
