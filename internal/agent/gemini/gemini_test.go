package gemini

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

type fakeWriter struct {
	lines []struct {
		id   string
		line json.RawMessage
	}
}

func (w *fakeWriter) Write(id string, line json.RawMessage, _ []string) error {
	w.lines = append(w.lines, struct {
		id   string
		line json.RawMessage
	}{id: id, line: append(json.RawMessage(nil), line...)})
	return nil
}

func TestLaunchSpecHubAccount(t *testing.T) {
	ad := Adapter{}
	spec, err := ad.LaunchSpec(agent.Thread{
		ID:       "t1",
		Agent:    agent.KindGemini,
		Cwd:      "/tmp/work",
		PermMode: agent.ModeAuto,
		Account:  "hub:acct_1",
	}, agent.LaunchOptions{})
	if err != nil {
		t.Fatalf("LaunchSpec: %v", err)
	}
	if !spec.CredSocket {
		t.Fatalf("expected CredSocket=true for hub account")
	}
	if spec.Env["HOME"] != runner.AgentHomePlaceholder {
		t.Fatalf("HOME = %q, want %q", spec.Env["HOME"], runner.AgentHomePlaceholder)
	}
	if len(spec.Argv) < 2 || spec.Argv[0] != "agy" || spec.Argv[1] != "acp" {
		t.Fatalf("unexpected argv: %v", spec.Argv)
	}

	// Full access without AllowFullAccess must fail.
	if _, err := ad.LaunchSpec(agent.Thread{ID: "t2", Cwd: "/tmp", PermMode: agent.ModeFull}, agent.LaunchOptions{}); err == nil {
		t.Fatalf("expected full access without AllowFullAccess to fail")
	}
}

func TestSessionLifecycleAndPermission(t *testing.T) {
	w := &fakeWriter{}
	th := agent.Thread{ID: "t1", Agent: agent.KindGemini, Cwd: "/tmp/work", PermMode: agent.ModeSupervised}
	s := newSession(th, w)

	var seq int64
	feed := func(src runner.LineSource, id, proc string, raw any) []agent.Update {
		seq++
		b, _ := json.Marshal(raw)
		ups, err := s.Apply(runner.Line{Seq: seq, Time: 1000 + seq, Src: src, ID: id, Proc: proc, Line: b})
		if err != nil {
			t.Fatalf("Apply: %v", err)
		}
		return ups
	}
	flushWrites := func(proc string) []agent.Update {
		var all []agent.Update
		for _, wr := range w.lines {
			all = append(all, feed(runner.SrcHub, wr.id, proc, json.RawMessage(wr.line))...)
			all = append(all, feed(runner.SrcRunner, "", proc, runner.Event{Event: runner.EventWritten, ID: wr.id, Proc: proc})...)
		}
		w.lines = nil
		return all
	}

	feed(runner.SrcRunner, "", "p1", runner.Event{Event: runner.EventStart, Proc: "p1"})
	if err := s.Initialize("init1", agent.LaunchOptions{}); err != nil {
		t.Fatal(err)
	}
	flushWrites("p1")
	ups := feed(runner.SrcAgent, "", "p1", map[string]any{
		"jsonrpc": "2.0", "id": "init1",
		"result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"version": "1.5.25"}},
	})
	if len(ups) < 1 || !s.initOK {
		t.Fatalf("expected initOK, got %+v", ups)
	}

	if err := s.OpenSession("open1", agent.LaunchOptions{}); err != nil {
		t.Fatal(err)
	}
	flushWrites("p1")
	openUps := feed(runner.SrcAgent, "", "p1", map[string]any{
		"jsonrpc": "2.0", "id": "open1",
		"result": map[string]any{
			"sessionId": "sess-123",
			"models": map[string]any{
				"availableModels": []map[string]any{
					{"modelId": "gemini-4-neon-high", "name": "Gemini 4 Neon (High)"},
					{"modelId": "gemini-4-carbon-medium", "name": "Gemini 4 Carbon (Medium)"},
				},
			},
		},
	})
	if s.NativeSession() != "sess-123" {
		t.Fatalf("NativeSession = %q, want sess-123", s.NativeSession())
	}
	if len(openUps) < 1 || openUps[0].Thread == nil || len(openUps[0].Thread.Models) != 2 || openUps[0].Thread.Models[0].Provider != "gemini" {
		t.Fatalf("expected availableModels in ThreadDelta, got %+v", openUps)
	}

	// Switch model live via session/set_model.
	if err := s.SetModel("sm1", "gemini-4-neon-high"); err != nil {
		t.Fatalf("SetModel: %v", err)
	}
	flushWrites("p1")
	smUps := feed(runner.SrcAgent, "", "p1", map[string]any{
		"jsonrpc": "2.0", "id": "sm1", "result": map[string]any{},
	})
	if len(smUps) != 2 || smUps[0].Thread == nil || *smUps[0].Thread.Model != "gemini-4-neon-high" || !smUps[1].Control.OK {
		t.Fatalf("unexpected set_model updates: %+v", smUps)
	}

	// Start turn, stream chunk, handle permission request, complete turn.
	if err := s.StartTurn(agent.TurnInput{MessageID: "m1", Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	flushWrites("p1")
	ups = feed(runner.SrcAgent, "", "p1", map[string]any{
		"jsonrpc": "2.0", "method": "session/update",
		"params": map[string]any{"update": map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]any{"type": "text", "text": "Hello!"},
		}},
	})
	if len(ups) != 1 || ups[0].Stream == nil || ups[0].Stream.Text != "Hello!" {
		t.Fatalf("unexpected stream update: %+v", ups)
	}

	// Permission request
	ups = feed(runner.SrcAgent, "", "p1", map[string]any{
		"jsonrpc": "2.0", "id": 42, "method": "session/request_permission",
		"params": map[string]any{
			"toolCall": map[string]any{"toolCallId": "tc1", "title": "Run echo"},
			"options":  []map[string]any{{"optionId": "allow", "kind": "allow_once"}, {"optionId": "deny", "kind": "reject_once"}},
		},
	})
	if len(ups) != 1 || ups[0].Request == nil {
		t.Fatalf("expected permission request, got %+v", ups)
	}
	if err := s.Respond(ups[0].Request.ID, "p1", agent.Response{Decision: agent.DecideAllow}); err != nil {
		t.Fatalf("Respond: %v", err)
	}
	if len(w.lines) != 1 || !strings.Contains(string(w.lines[0].line), `"optionId":"allow"`) {
		t.Fatalf("unexpected respond payload: %+v", w.lines)
	}
	flushWrites("p1")

	ups = feed(runner.SrcAgent, "", "p1", map[string]any{
		"jsonrpc": "2.0", "id": "m1",
		"result": map[string]any{"stopReason": "end_turn"},
	})
	if len(ups) != 2 || ups[0].Item == nil || ups[1].TurnEnd == nil || ups[1].TurnEnd.Status != agent.RunCompleted {
		t.Fatalf("unexpected turn end updates: %+v", ups)
	}
}
