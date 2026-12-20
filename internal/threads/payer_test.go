package threads

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
)

// A teammate the chat is shared with writes a message on their own account
// (P1): the run is theirs to pay (Run.Payer, Thread.Payer while loaded), its
// process gets the credential of their account in a home of its own, closes
// once the run ends, and the next message is the owner's again.
func TestTeammateOwnAccountPaysTheirTurn(t *testing.T) {
	creds := &fakeCreds{next: []fakeAnswer{{token: "TOK"}}}
	h := hubHarness(t, creds, true)
	h.idleClose = idleAfter
	h.driverCheck = func(_ context.Context, c agent.Caller, th agent.Thread, d agent.Driver) (string, string) {
		if c.Linked != nil && c.Linked.Person && d.Account == "hub:acct_vel" {
			return c.Linked.Owner, ""
		}
		if d.Account == "hub:acct_vel" {
			return "", "that account is someone else's"
		}
		return th.Owner, ""
	}
	// The hub's rule lets a shared chat's collaborator in (chat_shares.go).
	h.visible = func(c agent.Caller, _ agent.Thread) bool {
		return c.Linked == nil || (c.Linked.Person && c.Linked.Link == "local")
	}
	h.m.Close()
	h.m = h.newManager()
	th, err := h.m.CreateThread(context.Background(), alice, ThreadSpec{Machine: "box", SSHUser: "dev", Cwd: "/work", Agent: agent.KindClaude, Account: "hub:acct_owner", PermMode: agent.ModeAuto})
	if err != nil {
		t.Fatal(err)
	}
	h.r.setScript(th.ID, openingAgent(nil))
	h.send(th.ID, "owner's turn")
	h.waitIdle(th.ID, 1)

	// The owner cannot spend Vel's account; an agent cannot name a driver.
	d := agent.Driver{Account: "hub:acct_vel"}
	if ack := h.do(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "x", Driver: &d}); ack.OK || ack.Code != CodeForbidden {
		t.Fatalf("the owner spent a teammate's account: %+v", ack)
	}
	bot := agent.Caller{Login: alice.Login, AgentOf: "t_bot", AgentName: "bot", Policy: 1}
	if ack := h.do(bot, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "x", Driver: &d}); ack.OK || ack.Code != CodeForbidden {
		t.Fatalf("an agent named a payer: %+v", ack)
	}

	vel := agent.Caller{Login: "linked:local", AgentOf: "fed:local:share:vel", AgentName: "vel", Policy: 1,
		Linked: &agent.LinkedSender{Link: "local", Owner: "vel", Person: true}}
	if ack := h.do(vel, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "vel's turn", Mode: agent.SendQueue, Driver: &d}); !ack.OK {
		t.Fatal(ack)
	}
	closeHeld(t, h, th.ID, 1)
	h.waitIdle(th.ID, 2)
	if r := h.runs(th.ID)[1]; r.Payer != "vel" || r.Account != "hub:acct_vel" {
		t.Fatalf("vel's run: %+v", r)
	}
	creds.mu.Lock()
	payers := slices.Clone(creds.payers)
	creds.mu.Unlock()
	if !slices.Contains(payers, "vel|hub:acct_vel") {
		t.Fatalf("vel's credential was not asked for her: %q", payers)
	}
	h.r.mu.Lock()
	spec := h.r.specs[len(h.r.specs)-1]
	h.r.mu.Unlock()
	if spec.AgentHomeKey == "" {
		t.Fatalf("vel's process must have a home of its own: %+v", spec)
	}
	// Her process closes once her run ends (a hint at once).
	waitHints(t, h, th.ID, 2)
	if got := h.thread(th.ID); got.Payer != "vel" || got.HomeAgent != agent.KindClaude {
		t.Fatalf("thread while vel's engine is loaded: %+v", got)
	}

	h.send(th.ID, "the owner again")
	if !h.r.idleClose(th.ID) {
		t.Fatal("vel's process was not closable")
	}
	h.waitIdle(th.ID, 3)
	if r := h.runs(th.ID)[2]; r.Payer != alice.Login || r.Account != "hub:acct_owner" {
		t.Fatalf("back to the owner: %+v", r)
	}
	if got := h.thread(th.ID); got.Payer != "" || got.HomeAgent != "" {
		t.Fatalf("owner's engine again: %+v", got)
	}
}

// payerHarness: a hub chat on the owner's account, a teammate "vel" who may
// answer on her own account while allow says so.
func payerHarness(t *testing.T, allow *atomic.Bool) (*harness, agent.Thread, agent.Caller) {
	creds := &fakeCreds{next: []fakeAnswer{{token: "TOK"}}}
	h := hubHarness(t, creds, true)
	h.idleClose = idleAfter
	h.visible = func(c agent.Caller, _ agent.Thread) bool {
		return c.Linked == nil || (c.Linked.Person && c.Linked.Link == "local")
	}
	h.driverCheck = func(_ context.Context, c agent.Caller, th agent.Thread, d agent.Driver) (string, string) {
		if d.Account == "hub:acct_vel" {
			if c.Linked == nil || c.Linked.Owner != "vel" {
				return "", "that account is someone else's"
			}
			if !allow.Load() {
				return "", "the chat's owner has not allowed your own account on their machine for this share"
			}
			return "vel", ""
		}
		return th.Owner, ""
	}
	h.m.Close()
	h.m = h.newManager()
	th, err := h.m.CreateThread(context.Background(), alice, ThreadSpec{Machine: "box", SSHUser: "dev", Cwd: "/work", Agent: agent.KindClaude, Account: "hub:acct_owner", PermMode: agent.ModeAuto})
	if err != nil {
		t.Fatal(err)
	}
	vel := agent.Caller{Login: "linked:local:vel", AgentOf: "fed:local:share:vel", AgentName: "vel", Policy: 1,
		Linked: &agent.LinkedSender{Link: "local", Owner: "vel", Person: true}}
	return h, th, vel
}

// Nothing joins a turn a teammate pays for: a steer, the owner's or an
// agent's, queues behind it instead of spending her quota.
func TestNoSteerIntoATeammatePaidTurn(t *testing.T) {
	allow := &atomic.Bool{}
	allow.Store(true)
	h, th, vel := payerHarness(t, allow)
	mute := &atomic.Bool{}
	h.r.setScript(th.ID, openingAgent(mute))
	h.send(th.ID, "owner's turn")
	h.waitIdle(th.ID, 1)
	mute.Store(true) // her turn stays open
	d := agent.Driver{Account: "hub:acct_vel"}
	if ack := h.do(vel, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "vel's turn", Mode: agent.SendQueue, Driver: &d}); !ack.OK {
		t.Fatal(ack)
	}
	closeHeld(t, h, th.ID, 1)
	waitFor(t, "her run running", func() bool {
		r := h.runs(th.ID)
		return len(r) == 2 && r[1].Status.Active() && r[1].Status != agent.RunQueued && r[1].Payer == "vel"
	})
	ack := h.do(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "join her turn", Mode: agent.SendSteer})
	if !ack.OK {
		t.Fatal(ack)
	}
	runs := h.runs(th.ID)
	if len(runs) != 3 || runs[2].Status != agent.RunQueued {
		t.Fatalf("a steer into her paid turn must queue: %+v", runs)
	}
}

// Her consent or the share withdrawn while her next message waits behind
// her turn, in the same open process: at its start it is judged again and
// cancelled with a notice, never answered on anyone else's quota.
func TestTeammateQueuedTurnRecheckedAtStart(t *testing.T) {
	allow := &atomic.Bool{}
	allow.Store(true)
	h, th, vel := payerHarness(t, allow)
	inner := h.driverCheck
	var loaded atomic.Int32
	h.driverCheck = func(ctx context.Context, c agent.Caller, tt agent.Thread, d agent.Driver) (string, string) {
		// Her own process loaded: her first start is allowed; by her
		// second, in that same process, it was taken back.
		if tt.Payer == "vel" && loaded.Add(1) > 1 {
			allow.Store(false)
		}
		return inner(ctx, c, tt, d)
	}
	h.m.Close()
	h.m = h.newManager()
	h.r.setScript(th.ID, openingAgent(nil))
	h.send(th.ID, "owner's turn")
	h.waitIdle(th.ID, 1)
	d := agent.Driver{Account: "hub:acct_vel"}
	for _, text := range []string{"vel one", "vel two"} {
		if ack := h.do(vel, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: text, Mode: agent.SendQueue, Driver: &d}); !ack.OK {
			t.Fatal(ack)
		}
	}
	closeHeld(t, h, th.ID, 2) // a hint for each message held
	deadline := time.Now().Add(5 * time.Second)
	for {
		r := h.runs(th.ID)
		if len(r) == 3 && r[1].Status == agent.RunCompleted && r[2].Status == agent.RunCancelled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("her first answered, her second cancelled: %+v", r)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if r := h.runs(th.ID)[1]; r.Payer != "vel" {
		t.Fatalf("her first run: %+v", r)
	}
	assertNotice(t, h, th.ID, "not sent")
}

// Her message's own account refused when the switch to it is made: the
// message is cancelled with a notice, not answered on the owner's quota.
func TestTeammateDriverRefusedAtSwitchIsCancelled(t *testing.T) {
	allow := &atomic.Bool{}
	allow.Store(true)
	h, th, vel := payerHarness(t, allow)
	h.r.setScript(th.ID, openingAgent(nil))
	h.send(th.ID, "owner's turn")
	h.waitIdle(th.ID, 1)
	d := agent.Driver{Account: "hub:acct_vel"}
	if ack := h.do(vel, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "vel", Mode: agent.SendQueue, Driver: &d}); !ack.OK {
		t.Fatal(ack)
	}
	allow.Store(false)
	closeHeld(t, h, th.ID, 1)
	waitFor(t, "her message cancelled", func() bool {
		r := h.runs(th.ID)
		return len(r) == 2 && r[1].Status == agent.RunCancelled
	})
	assertNotice(t, h, th.ID, "not sent")
	h.send(th.ID, "the owner goes on")
	h.waitIdle(th.ID, 3)
	if r := h.runs(th.ID)[2]; r.Payer != alice.Login {
		t.Fatalf("the owner's next turn: %+v", r)
	}
}

func assertNotice(t *testing.T, h *harness, threadID, words string) {
	t.Helper()
	for _, it := range h.items(threadID) {
		if it.Type == agent.ItemNotice && strings.Contains(string(it.Payload), words) {
			return
		}
	}
	t.Fatalf("no notice saying %q", words)
}
