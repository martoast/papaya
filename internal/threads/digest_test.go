package threads

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
)

// A long chat hands over cheaply (P4): the new agent gets Papaya's digest
// of the older runs and only the recent runs in full.
func TestHandoffCarriesTheDigestOfOlderRuns(t *testing.T) {
	h := switchHarness(t)
	th := h.create(openingAgent(nil))
	for i := 1; i <= 14; i++ {
		h.send(th.ID, fmt.Sprintf("question number %d", i))
		h.waitIdle(th.ID, i)
	}
	if ack := chooseAgent(h, th.ID, kindOther, ""); !ack.OK {
		t.Fatal(ack)
	}
	closeOld(t, h, th.ID, 1)
	h.send(th.ID, "and now?")
	h.waitIdle(th.ID, 15)
	got := h.thread(th.ID)
	if got.DigestTo != 15-1-DigestKeepRecent || !strings.Contains(got.Digest, "question number 3") {
		t.Fatalf("the digest: to %d, %q", got.DigestTo, got.Digest)
	}
	_, ho := handoffOf(t, h, h.runs(th.ID)[14].HandoffItemID)
	if ho.Strategy != agent.HandoffFull || !strings.Contains(ho.Text, "Papaya's digest") || ho.FromRun != got.DigestTo+1 {
		t.Fatalf("the handoff: from %d, %q", ho.FromRun, ho.Text[:min(300, len(ho.Text))])
	}
	turn := userLines(h, th.ID)[14]
	if !strings.Contains(turn, `question number 2`) || !strings.Contains(turn, "question number 13") {
		t.Fatalf("digest and recent runs both reach the agent:\n%s", turn)
	}
}

// compactingAgent is openingAgent that, on a message saying COMPACT,
// reports that it compacted its context.
func compactingAgent() scriptFunc {
	inner := openingAgent(nil)
	return func(line json.RawMessage) []json.RawMessage {
		out := inner(line)
		if strings.Contains(string(line), "COMPACT") && strings.Contains(string(line), `"type":"user"`) {
			// Inside the turn: before its last line (the result).
			c := jsonLine(map[string]any{"type": "system", "subtype": "compact_boundary", "uuid": "c-1",
				"compact_metadata": map[string]any{"pre_tokens": 150000, "trigger": "auto"}})
			if n := len(out); n > 0 {
				out = append(out[:n-1:n-1], c, out[n-1])
			}
		}
		return out
	}
}

// An engine that compacted its own context does not cost the other its
// session: what that one missed comes from Papaya's transcript, which is
// never compacted.
func TestSwitchBackAfterACompactionResumes(t *testing.T) {
	h := switchHarness(t)
	th := h.create(compactingAgent())
	h.send(th.ID, "the code word is papaya-17")
	h.waitIdle(th.ID, 1)
	if ack := chooseAgent(h, th.ID, kindOther, ""); !ack.OK {
		t.Fatal(ack)
	}
	closeOld(t, h, th.ID, 1)
	h.send(th.ID, "COMPACT please, long work")
	h.waitIdle(th.ID, 2)
	compacted := false
	for _, it := range h.items(th.ID) {
		if it.Type == agent.ItemCompaction {
			compacted = true
		}
	}
	if !compacted {
		t.Fatal("the fake agent did not compact")
	}
	if ack := chooseAgent(h, th.ID, agent.KindClaude, ""); !ack.OK {
		t.Fatal(ack)
	}
	closeOld(t, h, th.ID, 2)
	h.send(th.ID, "back")
	h.waitIdle(th.ID, 3)
	h.r.mu.Lock()
	specs := slices.Clone(h.r.specs)
	h.r.mu.Unlock()
	if !slices.Contains(specs[len(specs)-1].Argv, "--resume") {
		t.Fatalf("its session must be resumed: %v", specs[len(specs)-1].Argv)
	}
	_, ho := handoffOf(t, h, h.runs(th.ID)[2].HandoffItemID)
	if ho.Strategy != agent.HandoffDelta || !strings.Contains(ho.Text, "COMPACT please") {
		t.Fatalf("with what it missed: %+v", ho)
	}
}
