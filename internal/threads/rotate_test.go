package threads

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
)

// usageAgent wraps a script: every answer reports a model call that carried
// *tokens of context, in a model with a one-million-token window.
func usageAgent(inner scriptFunc, tokens *atomic.Int64) scriptFunc {
	return func(line json.RawMessage) []json.RawMessage {
		out := inner(line)
		for i, l := range out {
			var m map[string]any
			if json.Unmarshal(l, &m) != nil {
				continue
			}
			switch m["type"] {
			case "assistant":
				msg := m["message"].(map[string]any)
				msg["model"] = "claude-test"
				msg["usage"] = map[string]any{"input_tokens": 1, "cache_read_input_tokens": tokens.Load() - 1}
			case "result":
				m["modelUsage"] = map[string]any{"claude-test": map[string]any{"contextWindow": 1_000_000}}
			default:
				continue
			}
			out[i] = jsonLine(m)
		}
		return out
	}
}

func rotationHarness(t *testing.T) *harness {
	h := switchHarness(t)
	h.rotationSeed = func(_ context.Context, th agent.Thread) string { return "LEDGER-AND-OVERVIEW of " + th.Name }
	h.m.Close()
	h.m = h.newManager()
	return h
}

func (h *harness) createConductor(script agentScript) agent.Thread {
	h.t.Helper()
	th, err := h.m.CreateThread(context.Background(), alice, ThreadSpec{Machine: "m1", SSHUser: "dev", Cwd: "/home/dev/p", Agent: agent.KindClaude, Name: "Conductor", Conductor: true})
	if err != nil {
		h.t.Fatal(err)
	}
	h.r.setScript(th.ID, script)
	return th
}

// A Conductor whose context passed 60% of the window starts its next run
// in a fresh session of the same agent, seeded with its ledger and the
// overview and handed the recent conversation.
func TestConductorRotatesAtSixtyPercent(t *testing.T) {
	h := rotationHarness(t)
	var tokens atomic.Int64
	tokens.Store(650_000)
	th := h.createConductor(usageAgent(openingAgent(nil), &tokens))
	h.send(th.ID, "the code word is papaya-17")
	h.waitIdle(th.ID, 1)
	if got := h.thread(th.ID); got.ContextTokens != 650_000 || got.ContextWindow != 1_000_000 {
		t.Fatalf("context %d of %d", got.ContextTokens, got.ContextWindow)
	}
	closeOld(t, h, th.ID, 1)

	tokens.Store(20_000)
	h.send(th.ID, "what next?")
	h.waitIdle(th.ID, 2)
	got := h.thread(th.ID)
	if got.Agent != agent.KindClaude || got.NativeSessionID != "native-2" || got.ContextTokens != 20_000 {
		t.Fatalf("after the rotation: agent %q session %q context %d", got.Agent, got.NativeSessionID, got.ContextTokens)
	}
	if old, ok := got.Natives.Find(agent.KindClaude, ""); ok && old.ID == got.NativeSessionID {
		t.Fatalf("the full session is still the current one: %+v", old)
	}
	runs := h.runs(th.ID)
	if runs[1].HandoffItemID == "" {
		t.Fatalf("no handoff on the rotated run: %+v", runs[1])
	}
	_, ho := handoffOf(t, h, runs[1].HandoffItemID)
	if !ho.Rotation || !strings.HasPrefix(ho.Text, "[Papaya: this is a fresh session of the same Conductor chat") ||
		!strings.Contains(ho.Text, "LEDGER-AND-OVERVIEW of Conductor") || !strings.Contains(ho.Text, "papaya-17") {
		t.Fatalf("handoff: %+v", ho)
	}
	turns := userLines(h, th.ID)
	if len(turns) != 2 || !strings.Contains(turns[1], "LEDGER-AND-OVERVIEW") || !strings.HasSuffix(turns[1], "what next?") {
		t.Fatalf("turns: %q", turns)
	}
	h.r.mu.Lock()
	specs := slices.Clone(h.r.specs)
	h.r.mu.Unlock()
	if len(specs) != 2 || slices.Contains(specs[1].Argv, "--resume") {
		t.Fatalf("the rotated run must start a new session: %+v", specs)
	}

	// Under the line again: the next message resumes, no handoff.
	h.send(th.ID, "thanks")
	h.waitIdle(th.ID, 3)
	if r := h.runs(th.ID)[2]; r.HandoffItemID != "" {
		t.Fatalf("a handoff again: %+v", r)
	}
}

// A chat that is not a Conductor never rotates, however full.
func TestOnlyAConductorRotates(t *testing.T) {
	h := rotationHarness(t)
	var tokens atomic.Int64
	tokens.Store(990_000)
	th := h.create(usageAgent(openingAgent(nil), &tokens))
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	h.send(th.ID, "two")
	h.waitIdle(th.ID, 2)
	got := h.thread(th.ID)
	if r := h.runs(th.ID)[1]; r.HandoffItemID != "" || got.NativeSessionID != "native-1" {
		t.Fatalf("a plain chat rotated: %+v session %q", r, got.NativeSessionID)
	}
}

// A Conductor over the line with background work running does not rotate
// (rotating closes the process, and the work with it): its next turn
// resumes the same session; once the work has ended, the turn after it
// rotates (Astra on c43f616).
func TestConductorRotationWaitsForBackgroundWork(t *testing.T) {
	h := rotationHarness(t)
	var tokens atomic.Int64
	tokens.Store(650_000)
	inner := usageAgent(openingAgent(nil), &tokens)
	var started atomic.Bool
	script := scriptFunc(func(line json.RawMessage) []json.RawMessage {
		out := inner(line)
		if hubKind(line) == "user/" && started.CompareAndSwap(false, true) {
			bg := jsonLine(map[string]any{"type": "system", "subtype": "task_started", "task_id": "a1", "tool_use_id": "tu1",
				"description": "Fetch the data", "is_backgrounded": true, "task_type": "local_agent"})
			out = append([]json.RawMessage{bg}, out...)
		}
		return out
	})
	th := h.createConductor(script)
	h.send(th.ID, "start the fetch")
	h.waitIdle(th.ID, 1)
	time.Sleep(50 * time.Millisecond)
	if hs := h.r.hintsOf(th.ID); len(hs) != 0 {
		t.Fatalf("closed for rotation while background work runs: %+v", hs)
	}
	h.send(th.ID, "how is it going?")
	h.waitIdle(th.ID, 2)
	if r := h.runs(th.ID)[1]; r.HandoffItemID != "" || h.thread(th.ID).NativeSessionID == "native-2" {
		t.Fatalf("rotated while background work runs: %+v", r)
	}
	h.r.emit(th.ID, jsonLine(map[string]any{"type": "system", "subtype": "task_notification", "task_id": "a1", "status": "completed"}))
	closeOld(t, h, th.ID, 1) // the work ended: closed for the rotation now
	tokens.Store(20_000)
	h.send(th.ID, "and now?")
	h.waitIdle(th.ID, 3)
	if r := h.runs(th.ID)[2]; r.HandoffItemID == "" {
		t.Fatalf("no rotation after the work ended: %+v", r)
	}
}
