package peers

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
)

type fakeConductor struct {
	fakeBackend
	since   int64
	ledger  string
	watched string
}

func (f *fakeConductor) Overview(_ context.Context, _ agent.Thread, since int64) (string, int64, error) {
	f.since = since
	return "the board", 3, nil
}
func (f *fakeConductor) LedgerGet(context.Context, agent.Thread) (string, error) {
	return f.ledger, nil
}
func (f *fakeConductor) LedgerSet(_ context.Context, _ agent.Thread, raw json.RawMessage) (string, error) {
	f.ledger = string(raw)
	return f.ledger, nil
}
func (f *fakeConductor) Watch(_ context.Context, _ agent.Thread, name, runID string) (string, error) {
	f.watched = name + "|" + runID
	return "watching", nil
}

func (f *fakeConductor) MemoryRecall(_ context.Context, _ agent.Thread, q string, _ bool) (string, error) {
	return "recall " + q, nil
}

func (f *fakeConductor) MemoryResolve(_ context.Context, _ agent.Thread, n string) (string, error) {
	return "resolve " + n, nil
}

func (f *fakeConductor) MemoryTimeline(_ context.Context, _ agent.Thread, n string) (string, error) {
	return "timeline " + n, nil
}

func (f *fakeConductor) MemoryRelated(_ context.Context, _ agent.Thread, n, rel string, _ bool) (string, error) {
	return "related " + n, nil
}

func (f *fakeConductor) MemoryRemember(_ context.Context, _ agent.Thread, r RememberRequest) (string, error) {
	return "remembered " + r.Name, nil
}

func (f *fakeConductor) LogCorrection(_ context.Context, _ agent.Thread, what, rule string) (string, error) {
	return "logged " + what, nil
}

func (f *fakeConductor) Scorecard(context.Context, agent.Thread) (string, error) {
	return "scorecard", nil
}

func (f *fakeConductor) AskAlex(_ context.Context, _ agent.Thread, title, _ string, _ []string, _ string) (string, error) {
	return "asked: " + title, nil
}

func (f *fakeConductor) ListDecisions(context.Context, agent.Thread) (string, error) {
	return "none", nil
}

func (f *fakeConductor) ResolveDecision(_ context.Context, _ agent.Thread, id int64) (string, error) {
	return "resolved", nil
}

func (f *fakeConductor) RelayApproval(_ context.Context, _ agent.Thread, to, text string, _ int64) (Delivery, error) {
	return Delivery{To: to, Kind: "chat", Delivery: "started"}, nil
}

func (f *fakeConductor) ViewShared(_ context.Context, _ agent.Thread, name string, count int) ([]ContentBlock, error) {
	return []ContentBlock{TextBlock("shared by " + name), ImageBlock("aGk=", "image/png")}, nil
}

func (f *fakeConductor) RemindMe(_ context.Context, _ agent.Thread, in int, at, text string) (string, error) {
	return "reminder set: " + text, nil
}

func (f *fakeConductor) ListReminders(context.Context, agent.Thread) (string, error) {
	return "no reminders set", nil
}

func (f *fakeConductor) CancelReminder(_ context.Context, _ agent.Thread, id int64) (string, error) {
	return "cancelled", nil
}

func (f *fakeConductor) AnswerQuestion(_ context.Context, _ agent.Thread, name string, answers map[string]string) (string, error) {
	return "answered " + name, nil
}

func (f *fakeConductor) SetGoal(_ context.Context, _ agent.Thread, name string, e agent.GoalEdit) (string, error) {
	if e.Text != nil {
		return "goal " + name + ": " + *e.Text, nil
	}
	return "goal " + name, nil
}

func (f *fakeConductor) NoteAgent(_ context.Context, _ agent.Thread, name, note string) (string, error) {
	return "note " + name + ": " + note, nil
}

func (f *fakeConductor) NotifyPerson(_ context.Context, _ agent.Thread, text, chat string) (string, error) {
	return "sent " + text + " about " + chat, nil
}

func callAs(t *testing.T, s *Server, me agent.Thread, msg string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(s.Handle(context.Background(), me, json.RawMessage(msg)), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func toolNames(t *testing.T, m map[string]any) map[string]bool {
	names := map[string]bool{}
	for _, x := range m["result"].(map[string]any)["tools"].([]any) {
		names[x.(map[string]any)["name"].(string)] = true
	}
	return names
}

// The Conductor's tools and instructions are offered in a Conductor chat
// only; anywhere else they are unknown tools.
func TestConductorToolsOnlyInAConductor(t *testing.T) {
	fc := &fakeConductor{}
	s := &Server{B: fc}
	plain := agent.Thread{ID: "t1", Name: "me", Agent: "claude"}
	cond := agent.Thread{ID: "c1", Name: "Conductor", Agent: "claude", Conductor: true}
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	for _, n := range []string{"overview", "ledger_get", "ledger_set", "watch_agent"} {
		if toolNames(t, callAs(t, s, plain, list))[n] {
			t.Fatalf("%s offered to a plain chat", n)
		}
		if !toolNames(t, callAs(t, s, cond, list))[n] {
			t.Fatalf("%s missing in a Conductor", n)
		}
		if toolNames(t, callAs(t, s, cond, list))["send_message"] == false {
			t.Fatal("the Conductor lost the peers tools")
		}
	}
	init := `{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`
	pi := callAs(t, s, plain, init)["result"].(map[string]any)["instructions"].(string)
	ci := callAs(t, s, cond, init)["result"].(map[string]any)["instructions"].(string)
	if strings.Contains(pi, "overview") || !strings.Contains(ci, "overview") {
		t.Fatalf("instructions: plain %q / conductor %q", pi, ci)
	}
	if m := callAs(t, s, plain, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"overview","arguments":{}}}`); m["error"] == nil {
		t.Fatalf("overview in a plain chat: %v", m)
	}

	c := func(msg string) (string, bool) { return toolText(t, callAs(t, s, cond, msg)) }
	if txt, isErr := c(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"overview","arguments":{"since":2}}}`); isErr || txt != "the board" || fc.since != 2 {
		t.Fatalf("overview: %q %v since=%d", txt, isErr, fc.since)
	}
	if _, isErr := c(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"overview","arguments":{"bogus":1}}}`); !isErr {
		t.Fatal("unknown argument accepted")
	}
	if txt, isErr := c(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"ledger_set","arguments":{"intents":["x"]}}}`); isErr || !strings.Contains(txt, `"x"`) {
		t.Fatalf("ledger_set: %q", txt)
	}
	if txt, _ := c(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"ledger_get","arguments":{}}}`); !strings.Contains(txt, `"x"`) {
		t.Fatalf("ledger_get: %q", txt)
	}
	if _, isErr := c(`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"watch_agent","arguments":{"name":" "}}}`); !isErr {
		t.Fatal("blank watch name accepted")
	}
	if _, isErr := c(`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"watch_agent","arguments":{"name":"Neon","runId":"r9"}}}`); isErr || fc.watched != "Neon|r9" {
		t.Fatalf("watch: %v %q", isErr, fc.watched)
	}
}
