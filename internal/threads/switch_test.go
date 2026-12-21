package threads

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/agent/claude"
	"github.com/martoast/papaya/internal/agent/codex"
)

// otherKind is Claude's adapter under another agent kind: the fake runner's
// Claude scripts answer it, so these tests exercise the actor's switch of
// adapter and session, not a second protocol.
type otherKind struct {
	agent.Adapter
	kind string
}

func (o otherKind) Kind() string { return o.kind }

const kindOther = "codex"

// switchHarness closes idle agents (a switch waits for that) and has two
// agent kinds.
func switchHarness(t *testing.T) *harness {
	h := newHarness(t)
	h.idleClose = idleAfter
	h.adapters = map[string]agent.Adapter{
		agent.KindClaude: claude.Adapter{},
		kindOther:        otherKind{claude.Adapter{}, kindOther},
	}
	h.m.Close()
	h.m = h.newManager()
	return h
}

// openingAgent is echoAgent that opens a native session of its own in every
// process, named native-<n>, before its first answer; mute makes it take
// turns without ever answering.
func openingAgent(mute *atomic.Bool) scriptFunc {
	echo := echoAgent()
	n, fresh := 0, false // the fake runner calls scripts with its lock held
	return func(line json.RawMessage) []json.RawMessage {
		var m struct {
			Type    string `json:"type"`
			Request struct {
				Subtype string `json:"subtype"`
			} `json:"request"`
		}
		_ = json.Unmarshal(line, &m)
		if m.Type == "control_request" && m.Request.Subtype == "initialize" {
			fresh = true
		}
		if m.Type == "user" && mute != nil && mute.Load() {
			return nil
		}
		out := echo(line)
		if m.Type == "user" && fresh {
			fresh = false
			n++
			init := jsonLine(map[string]any{"type": "system", "subtype": "init", "session_id": fmt.Sprintf("native-%d", n)})
			out = append([]json.RawMessage{init}, out...)
		}
		return out
	}
}

func chooseAgent(h *harness, threadID, kind, model string) agent.Ack {
	h.t.Helper()
	cmd := agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: threadID, Agent: &kind}
	if model != "" {
		cmd.Model = &model
	}
	return h.do(alice, cmd)
}

// closeOld waits for the idle hint a pending switch sends at once, and has
// the runner close the process.
func closeOld(t *testing.T, h *harness, threadID string, hints int) {
	t.Helper()
	waitHints(t, h, threadID, hints)
	if !h.r.idleClose(threadID) {
		t.Fatal("the runner did not close the old process")
	}
	waitFor(t, "the old process gone", func() bool { return h.thread(threadID).RunnerProc == "" })
}

// userLines returns the text of every user turn the runner logged.
func userLines(h *harness, threadID string) []string {
	var out []string
	for _, l := range h.r.logOf(threadID) {
		var m struct {
			Type    string `json:"type"`
			Message struct {
				Content any `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(l.Line, &m) != nil || m.Type != "user" {
			continue
		}
		raw, _ := json.Marshal(m.Message.Content)
		var text string
		if s, ok := m.Message.Content.(string); ok {
			text = s
		} else {
			var parts []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			_ = json.Unmarshal(raw, &parts)
			for _, p := range parts {
				text += p.Text
			}
		}
		out = append(out, text)
	}
	return out
}

func handoffOf(t *testing.T, h *harness, itemID string) (agent.Item, agent.Handoff) {
	t.Helper()
	it := h.item(itemID)
	var ho agent.Handoff
	if err := json.Unmarshal(it.Payload, &ho); err != nil {
		t.Fatal(err)
	}
	return it, ho
}

// The person picks another agent mid-chat: nothing happens to the running
// process but its idle close, at once. The next message starts the new agent
// in a new session, its turn beginning with the conversation so far; the old
// session is kept for a switch back.
func TestSwitchHandsTheConversationToTheNewAgent(t *testing.T) {
	h := switchHarness(t)
	th := h.create(openingAgent(nil))
	h.send(th.ID, "the code word is papaya-17")
	h.waitIdle(th.ID, 1)

	ack := chooseAgent(h, th.ID, kindOther, "gpt-x")
	if !ack.OK {
		t.Fatalf("choose: %+v", ack)
	}
	got := h.thread(th.ID)
	if got.Agent != agent.KindClaude || got.SwitchAgent != kindOther || got.SwitchModel != "gpt-x" || got.Model != "" {
		t.Fatalf("after the choice: agent %q switch %q/%q model %q", got.Agent, got.SwitchAgent, got.SwitchModel, got.Model)
	}
	closeOld(t, h, th.ID, 1)

	h.send(th.ID, "what is the code word?")
	h.waitIdle(th.ID, 2)

	got = h.thread(th.ID)
	if got.Agent != kindOther || got.Model != "gpt-x" || got.SwitchAgent != "" || got.SwitchModel != "" {
		t.Fatalf("after the switch: %+v", got)
	}
	old, ok := got.Natives.Find(agent.KindClaude, "")
	if !ok || old.ID != "native-1" || !old.Opened || old.LastRun != 1 {
		t.Fatalf("the old session kept as %+v (%v) in %q", old, ok, got.Natives)
	}
	if got.NativeSessionID != "native-2" || !got.NativeOpened {
		t.Fatalf("the new session: %q opened %v", got.NativeSessionID, got.NativeOpened)
	}
	runs := h.runs(th.ID)
	if runs[0].Agent != agent.KindClaude || runs[1].Agent != kindOther || runs[1].Model != "gpt-x" || runs[1].HandoffItemID == "" {
		t.Fatalf("runs: %+v / %+v", runs[0], runs[1])
	}
	it, ho := handoffOf(t, h, runs[1].HandoffItemID)
	if it.Status != agent.ItemCompleted || ho.Strategy != agent.HandoffFull || ho.Included < 2 ||
		len(ho.From) != 1 || ho.From[0].Agent != agent.KindClaude || ho.To.Agent != kindOther || ho.To.Model != "gpt-x" {
		t.Fatalf("handoff %s: %+v", it.Status, ho)
	}
	turns := userLines(h, th.ID)
	if len(turns) != 2 || turns[0] != "the code word is papaya-17" {
		t.Fatalf("turns: %q", turns)
	}
	if !strings.HasPrefix(turns[1], "Papaya context handoff.") || !strings.Contains(turns[1], "papaya-17") ||
		!strings.HasSuffix(turns[1], "\nUser message:\nwhat is the code word?") {
		t.Fatalf("the new agent's first turn:\n%s", turns[1])
	}
	h.r.mu.Lock()
	specs := slices.Clone(h.r.specs)
	h.r.mu.Unlock()
	if len(specs) != 2 || slices.Contains(specs[1].Argv, "--resume") {
		t.Fatalf("the new agent must start a new session: %+v", specs)
	}
	// The divider reads before the message it went with.
	var handoffPos, msgPos int64
	for _, it := range h.items(th.ID) {
		switch it.ID {
		case runs[1].HandoffItemID:
			handoffPos = it.Pos
		case runs[1].UserItemID:
			msgPos = it.Pos
		}
	}
	if handoffPos == 0 || msgPos <= handoffPos {
		t.Fatalf("handoff at %d, its message at %d", handoffPos, msgPos)
	}

	// The next message is the new agent's own: no handoff.
	h.send(th.ID, "thanks")
	h.waitIdle(th.ID, 3)
	if r := h.runs(th.ID)[2]; r.HandoffItemID != "" || r.Agent != kindOther {
		t.Fatalf("third run: %+v", r)
	}
	if turns := userLines(h, th.ID); turns[2] != "thanks" {
		t.Fatalf("third turn %q", turns[2])
	}
}

// Switching back resumes the agent's own session and hands it only the runs
// it missed.
func TestSwitchBackResumesWithOnlyWhatWasMissed(t *testing.T) {
	h := switchHarness(t)
	th := h.create(openingAgent(nil))
	h.send(th.ID, "the code word is papaya-17")
	h.waitIdle(th.ID, 1)
	if ack := chooseAgent(h, th.ID, kindOther, ""); !ack.OK {
		t.Fatal(ack)
	}
	closeOld(t, h, th.ID, 1)
	h.send(th.ID, "rename main.go to app.go")
	h.waitIdle(th.ID, 2)

	if ack := chooseAgent(h, th.ID, agent.KindClaude, ""); !ack.OK {
		t.Fatal(ack)
	}
	closeOld(t, h, th.ID, 2)
	h.send(th.ID, "what did the other agent do?")
	h.waitIdle(th.ID, 3)

	got := h.thread(th.ID)
	// (The fake agent names a new session in every process; the real one
	// reports the resumed id. What was resumed is in the launch: below.)
	if got.Agent != agent.KindClaude {
		t.Fatalf("back on %q", got.Agent)
	}
	if other, ok := got.Natives.Find(kindOther, ""); !ok || other.ID != "native-2" || other.LastRun != 2 {
		t.Fatalf("the other agent's session: %+v in %q", other, got.Natives)
	}
	if _, ok := got.Natives.Find(agent.KindClaude, ""); ok {
		t.Fatalf("the current session must not stay in Natives: %q", got.Natives)
	}
	h.r.mu.Lock()
	specs := slices.Clone(h.r.specs)
	h.r.mu.Unlock()
	if len(specs) != 3 || !slices.Contains(specs[2].Argv, "--resume") || !slices.Contains(specs[2].Argv, "native-1") {
		t.Fatalf("switching back must resume native-1: %+v", specs[2].Argv)
	}
	run := h.runs(th.ID)[2]
	_, ho := handoffOf(t, h, run.HandoffItemID)
	if ho.Strategy != agent.HandoffDelta || ho.FromRun != 2 || ho.ToRun != 2 {
		t.Fatalf("handoff back: %+v", ho)
	}
	turn := userLines(h, th.ID)[2]
	if !strings.Contains(turn, "rename main.go to app.go") || strings.Contains(turn, "papaya-17") {
		t.Fatalf("the delta must carry only run 2:\n%s", turn)
	}
}

// A message sent while the old process still runs waits for it to close:
// nothing for the next agent is ever written to the old process.
func TestSwitchHoldsTheRunUntilTheOldProcessCloses(t *testing.T) {
	h := switchHarness(t)
	th := h.create(openingAgent(nil))
	h.send(th.ID, "hello")
	h.waitIdle(th.ID, 1)
	if ack := chooseAgent(h, th.ID, kindOther, ""); !ack.OK {
		t.Fatal(ack)
	}
	waitHints(t, h, th.ID, 1)

	ack := h.send(th.ID, "held")
	runs := h.runs(th.ID)
	if runs[1].ID != ack.RunID || runs[1].Status != agent.RunQueued || runs[1].QueuePos != 1 {
		t.Fatalf("the held run: %+v", runs[1])
	}
	if got := h.thread(th.ID); got.Agent != agent.KindClaude || got.QueuedCount != 1 {
		t.Fatalf("thread while held: agent %q queued %d", got.Agent, got.QueuedCount)
	}
	if len(userLines(h, th.ID)) != 1 {
		t.Fatalf("a turn reached the old process: %q", userLines(h, th.ID))
	}
	// The held message does not keep the old process open: the hint stands
	// (or is sent again for the log as it now ends).
	if !h.r.idleClose(th.ID) {
		hs := h.r.hintsOf(th.ID)
		t.Fatalf("the old process was not closable: hints %+v", hs)
	}
	h.waitIdle(th.ID, 2)
	if r := h.runs(th.ID)[1]; r.Agent != kindOther || r.Status != agent.RunCompleted || r.HandoffItemID == "" {
		t.Fatalf("the run after the close: %+v", r)
	}
}

// Picking the thread's own agent again withdraws the choice; an agent the
// hub does not have, or one the switch check refuses, is refused.
func TestSwitchChoiceWithdrawnAndRefused(t *testing.T) {
	h := switchHarness(t)
	h.switchCheck = func(_ context.Context, _ agent.Caller, _ agent.Thread, kind, account string) string {
		if account == "hub:nope" {
			return "that account is not granted to this machine"
		}
		return ""
	}
	h.m.Close()
	h.m = h.newManager()
	th := h.create(openingAgent(nil))

	if ack := chooseAgent(h, th.ID, kindOther, ""); !ack.OK {
		t.Fatal(ack)
	}
	if ack := chooseAgent(h, th.ID, agent.KindClaude, ""); !ack.OK {
		t.Fatal(ack)
	}
	if got := h.thread(th.ID); got.SwitchAgent != "" || got.Agent != agent.KindClaude {
		t.Fatalf("the choice was not withdrawn: %+v", got)
	}
	if ack := chooseAgent(h, th.ID, "nosuch", ""); ack.OK || ack.Code != CodeInvalid {
		t.Fatalf("unknown agent: %+v", ack)
	}
	kind, acct := kindOther, "hub:nope"
	ack := h.do(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Agent: &kind, Account: &acct})
	if ack.OK || ack.Code != CodeForbidden || !strings.Contains(ack.Error, "not granted") {
		t.Fatalf("refused account: %+v", ack)
	}
	if got := h.thread(th.ID); got.SwitchAgent != "" {
		t.Fatalf("a refused choice was stored: %+v", got)
	}
	// With nothing pending, a message goes to the thread's own agent.
	h.send(th.ID, "hi")
	h.waitIdle(th.ID, 1)
	if r := h.runs(th.ID)[0]; r.Agent != agent.KindClaude || r.HandoffItemID != "" {
		t.Fatalf("run: %+v", r)
	}
}

// The new agent's first turn fails before it took the run: the handoff is
// marked failed, and the next message carries it again.
func TestSwitchFailedFirstTurnHandsOverAgain(t *testing.T) {
	h := switchHarness(t)
	var mute atomic.Bool
	th := h.create(openingAgent(&mute))
	h.send(th.ID, "the code word is papaya-17")
	h.waitIdle(th.ID, 1)
	if ack := chooseAgent(h, th.ID, kindOther, ""); !ack.OK {
		t.Fatal(ack)
	}
	closeOld(t, h, th.ID, 1)

	mute.Store(true)
	h.send(th.ID, "first try")
	waitFor(t, "the turn written to the new process", func() bool { return len(userLines(h, th.ID)) == 2 })
	h.r.exit(th.ID, "crash", 1)
	waitFor(t, "the first try failed", func() bool {
		rs := h.runs(th.ID)
		return len(rs) == 2 && !rs[1].Status.Active()
	})
	run := h.runs(th.ID)[1]
	if run.Status != agent.RunFailed {
		t.Fatalf("run: %+v", run)
	}
	it, ho := handoffOf(t, h, run.HandoffItemID)
	if it.Status != agent.ItemFailed || !strings.Contains(ho.Error, "handed over again") {
		t.Fatalf("handoff after the failure: %s %+v", it.Status, ho)
	}

	mute.Store(false)
	h.send(th.ID, "second try")
	h.waitIdle(th.ID, 3)
	run = h.runs(th.ID)[2]
	if run.Status != agent.RunCompleted || run.HandoffItemID == "" {
		t.Fatalf("the retry: %+v", run)
	}
	it, ho = handoffOf(t, h, run.HandoffItemID)
	if it.Status != agent.ItemCompleted || ho.Strategy != agent.HandoffFull {
		t.Fatalf("second handoff: %s %+v", it.Status, ho)
	}
	if turn := userLines(h, th.ID)[2]; !strings.Contains(turn, "papaya-17") || !strings.HasSuffix(turn, "second try") {
		t.Fatalf("the retry's turn:\n%s", turn)
	}
}

// A hub restart between the choice and the next message keeps the choice,
// and one after the switch keeps the new agent: the actor is made with the
// adapter of the stored agent.
func TestSwitchSurvivesARestart(t *testing.T) {
	h := switchHarness(t)
	th := h.create(openingAgent(nil))
	h.send(th.ID, "the code word is papaya-17")
	h.waitIdle(th.ID, 1)
	if ack := chooseAgent(h, th.ID, kindOther, ""); !ack.OK {
		t.Fatal(ack)
	}
	closeOld(t, h, th.ID, 1)

	h.m.Close()
	h.m = h.newManager()
	if got := h.thread(th.ID); got.SwitchAgent != kindOther {
		t.Fatalf("the choice was lost: %+v", got)
	}
	h.send(th.ID, "after restart")
	h.waitIdle(th.ID, 2)
	if r := h.runs(th.ID)[1]; r.Agent != kindOther || r.HandoffItemID == "" || r.Status != agent.RunCompleted {
		t.Fatalf("run after restart: %+v", r)
	}

	h.m.Close()
	h.m = h.newManager()
	h.send(th.ID, "and again")
	h.waitIdle(th.ID, 3)
	if r := h.runs(th.ID)[2]; r.Agent != kindOther || r.HandoffItemID != "" || r.Status != agent.RunCompleted {
		t.Fatalf("run after the second restart: %+v", r)
	}
}

// Switching between two hub Claude accounts (or between a hub Claude account
// and the machine login) shares ~/.claude/projects/, so the actor resumes the
// exact same native session id with the new account and emits no handoff item.
func TestSwitchClaudeAccountResumesSameSessionNoHandoff(t *testing.T) {
	creds := &fakeCreds{next: []fakeAnswer{{token: "TOK-C1"}, {token: "TOK-C2"}}}
	h := hubHarness(t, creds, true)
	h.idleClose = idleAfter
	h.m.Close()
	h.m = h.newManager()

	th, err := h.m.CreateThread(context.Background(), agent.Caller{Login: "alice"}, ThreadSpec{
		Machine: "box", SSHUser: "dev", Cwd: "/work",
		Agent: agent.KindClaude, Account: "hub:acct_c1", PermMode: agent.ModeAuto,
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	h.r.setScript(th.ID, openingAgent(nil))
	h.send(th.ID, "first turn on claude 1")
	h.waitIdle(th.ID, 1)
	firstSession := h.thread(th.ID).NativeSessionID
	if firstSession == "" || !h.thread(th.ID).NativeOpened {
		t.Fatalf("expected opened native session, got %+v", h.thread(th.ID))
	}

	kind, acct2 := agent.KindClaude, "hub:acct_c2"
	if ack := h.do(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Agent: &kind, Account: &acct2}); !ack.OK {
		t.Fatalf("switch claude account: %+v", ack)
	}
	closeOld(t, h, th.ID, 1)

	h.send(th.ID, "second turn on claude 2")
	h.waitIdle(th.ID, 2)

	got := h.thread(th.ID)
	if got.Agent != agent.KindClaude || got.Account != "hub:acct_c2" {
		t.Fatalf("expected claude hub:acct_c2, got %s %s", got.Agent, got.Account)
	}
	if len(h.r.specs) < 2 {
		t.Fatalf("expected 2 starts, got %d", len(h.r.specs))
	}
	spec2 := h.r.specs[1]
	resumeIdx := slices.Index(spec2.Argv, "--resume")
	if resumeIdx < 0 || resumeIdx+1 >= len(spec2.Argv) || spec2.Argv[resumeIdx+1] != firstSession {
		t.Fatalf("expected second start to --resume %q, got argv=%v", firstSession, spec2.Argv)
	}
	if spec2.CredPipeEnv != "CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR" || !spec2.CredSocket {
		t.Fatalf("expected pipe fd cred delivery on second start, got %+v", spec2)
	}
	if got.Natives != "" {
		t.Fatalf("expected no saved alternate native session, got %q", got.Natives)
	}
	r2 := h.runs(th.ID)[1]
	if r2.Agent != agent.KindClaude || r2.Account != "hub:acct_c2" || r2.HandoffItemID != "" {
		t.Fatalf("expected run 2 on hub:acct_c2 with no handoff, got %+v", r2)
	}
}

// A chat in plan mode cannot switch to an agent without plan mode (Codex): its
// launch would refuse the mode; the switch is refused at once, the thread
// unchanged (Sol on f05ee6d). In another mode it switches.
func TestSwitchRefusesAModeTheDestinationCannotRun(t *testing.T) {
	h := newHarness(t)
	h.adapters = map[string]agent.Adapter{agent.KindClaude: claude.Adapter{}, agent.KindCodex: codex.Adapter{}}
	h.m.Close()
	h.m = h.newManager()
	th, err := h.m.CreateThread(context.Background(), alice, ThreadSpec{Machine: "m1", SSHUser: "dev", Cwd: "/home/dev/p", Agent: agent.KindClaude, Name: "Conductor", Conductor: true, PermMode: agent.ModePlan})
	if err != nil {
		t.Fatal(err)
	}
	if ack := chooseAgent(h, th.ID, agent.KindCodex, ""); ack.OK || ack.Code != CodeInvalid || !strings.Contains(ack.Error, "plan mode") {
		t.Fatalf("a plan-mode chat switched to Codex: %+v", ack)
	}
	if got := h.thread(th.ID); got.SwitchAgent != "" || got.Agent != agent.KindClaude {
		t.Fatalf("the thread changed: %+v", got)
	}
	auto := agent.ModeAuto
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &auto})
	if ack := chooseAgent(h, th.ID, agent.KindCodex, ""); !ack.OK {
		t.Fatalf("an auto Conductor could not switch to Codex: %+v", ack)
	}
}

// A switch chosen in auto, then the thread put in plan mode before the
// switch takes effect: at the next message the switch is dropped with a
// notice, and the message runs on the thread's own agent. One thread.set
// choosing Codex and plan mode together is refused (Sol on 8ff6f8f).
func TestDeferredSwitchRecheckedAtTheNextMessage(t *testing.T) {
	h := newHarness(t)
	h.adapters = map[string]agent.Adapter{agent.KindClaude: claude.Adapter{}, agent.KindCodex: codex.Adapter{}}
	h.m.Close()
	h.m = h.newManager()
	th := h.create(echoAgent())
	auto, plan := agent.ModeAuto, agent.ModePlan
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &auto})
	codexKind := agent.KindCodex
	if ack := h.do(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Agent: &codexKind, PermMode: &plan}); ack.OK {
		t.Fatalf("Codex and plan mode together: %+v", ack)
	}
	if ack := chooseAgent(h, th.ID, agent.KindCodex, ""); !ack.OK {
		t.Fatalf("the switch in auto: %+v", ack)
	}
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &plan})
	a := h.send(th.ID, "hello")
	waitFor(t, "the message ran", func() bool {
		r, err := h.st.GetRun(bg, a.RunID)
		return err == nil && r.Status == agent.RunCompleted
	})
	got := h.thread(th.ID)
	if got.Agent != agent.KindClaude || got.SwitchAgent != "" {
		t.Fatalf("the unlaunchable switch was applied: agent %q, pending %q", got.Agent, got.SwitchAgent)
	}
	if r, _ := h.st.GetRun(bg, a.RunID); r.Agent != agent.KindClaude {
		t.Fatalf("the message ran on %q", r.Agent)
	}
	if !hasNotice(h, th.ID, "was not made") {
		t.Fatal("no notice says the switch was not made")
	}
}

// The Conductor runs on any agent the person picks (Alex, 2026-12-08): it
// can be created on another agent and switched to one. (Only on Claude is it
// started with no tools of its own; claude.conductorArgs.)
func TestConductorRunsOnAnyAgent(t *testing.T) {
	h := switchHarness(t)
	if _, err := h.m.CreateThread(context.Background(), alice, ThreadSpec{Machine: "m1", SSHUser: "dev", Cwd: "/home/dev/p", Agent: kindOther, Name: "Conductor", Conductor: true}); err != nil {
		t.Fatalf("a Conductor on another agent was refused: %v", err)
	}
}

// A chat in full access switches to an agent that cannot run it: it goes on
// in auto, and says so. Full access never comes back by itself.
func TestSwitchFromFullAccessGoesOnInAuto(t *testing.T) {
	h := switchHarness(t)
	h.adapters[kindOther] = noLiveMode{otherKind{claude.Adapter{}, kindOther}}
	h.m.Close()
	h.m = h.newManager()
	th, err := h.m.CreateThread(context.Background(), alice, ThreadSpec{Machine: "m1", SSHUser: "dev", Cwd: "/home/dev/p", Agent: agent.KindClaude, PermMode: agent.ModeFull})
	if err != nil {
		t.Fatal(err)
	}
	h.r.setScript(th.ID, openingAgent(nil))
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	if ack := chooseAgent(h, th.ID, kindOther, ""); !ack.OK {
		t.Fatalf("refused: %+v", ack)
	}
	if got := h.thread(th.ID); got.PermMode != agent.ModeFull {
		t.Fatalf("the choice alone changed the mode: %q", got.PermMode)
	}
	closeOld(t, h, th.ID, 1)
	h.send(th.ID, "two")
	h.waitIdle(th.ID, 2)
	if got := h.thread(th.ID); got.Agent != kindOther || got.PermMode != agent.ModeAuto || !hasNotice(h, th.ID, "in Auto now") {
		t.Fatalf("agent %q mode %q", got.Agent, got.PermMode)
	}
	h.r.mu.Lock()
	argv := strings.Join(h.r.specs[1].Argv, " ")
	h.r.mu.Unlock()
	if !strings.Contains(argv, "--permission-mode auto") {
		t.Fatalf("launched as %s", argv)
	}
	chooseAgent(h, th.ID, agent.KindClaude, "")
	closeOld(t, h, th.ID, 2)
	h.send(th.ID, "three")
	h.waitIdle(th.ID, 3)
	if got := h.thread(th.ID); got.Agent != agent.KindClaude || got.PermMode != agent.ModeAuto {
		t.Fatalf("back: agent %q mode %q", got.Agent, got.PermMode)
	}
}

// noLiveMode is an adapter whose mode is fixed at launch, as Codex and Gemini.
type noLiveMode struct{ agent.Adapter }

func (n noLiveMode) Capabilities() agent.Caps {
	c := n.Adapter.Capabilities()
	c.LiveModeSwitch = false
	return c
}
