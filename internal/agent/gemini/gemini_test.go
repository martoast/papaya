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
	// Auto mode runs sandboxed with auto-approve so benign commands like ls don't prompt.
	hasSandbox, hasSkip := false, false
	for _, a := range spec.Argv {
		if a == "--sandbox" {
			hasSandbox = true
		}
		if a == "--dangerously-skip-permissions" {
			hasSkip = true
		}
	}
	if !hasSandbox || !hasSkip {
		t.Fatalf("expected --sandbox and --dangerously-skip-permissions in auto mode, got %v", spec.Argv)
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

func TestInitializeAndOpenSessionVerifiedFromRealLog(t *testing.T) {
	w := &fakeWriter{}
	th := agent.Thread{ID: "t_real", Agent: agent.KindGemini, Cwd: "/var/tmp/gemini-hub-test", PermMode: agent.ModeAuto}
	s := newSession(th, w)

	lines := []string{
		`{"seq":1,"t":1796515871237,"src":"runner","line":{"event":"start","proc":"b054add32ab6ed52.1","exe":"/home/hp/.local/bin/agy"},"proc":"b054add32ab6ed52.1"}`,
		`{"seq":2,"t":1796515871342,"src":"hub","line":{"id":"o_28ed9749-c94c-4e4e-9acb-01d160fd53d0","jsonrpc":"2.0","method":"initialize","params":{"clientCapabilities":{"fs":{"readTextFile":false,"writeTextFile":false}},"protocolVersion":1}},"id":"o_28ed9749-c94c-4e4e-9acb-01d160fd53d0","proc":"b054add32ab6ed52.1"}`,
		`{"seq":3,"t":1796515871343,"src":"runner","line":{"event":"written","proc":"b054add32ab6ed52.1","id":"o_28ed9749-c94c-4e4e-9acb-01d160fd53d0"},"proc":"b054add32ab6ed52.1"}`,
		`{"seq":4,"t":1796515871530,"src":"agent","line":{"jsonrpc":"2.0","result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"load_session":true,"promptCapabilities":{"image":true,"audio":false,"embeddedContext":true},"sessionCapabilities":{"resume":{},"close":{},"load":{},"list":{},"additionalDirectories":{},"fork":{}},"session_capabilities":{"resume":{},"close":{},"load":{},"list":{},"additionalDirectories":{},"fork":{}},"auth":{"logout":{}},"_meta":{"antigravity":{"tier":true,"systemPrompt":{"append":true},"autoReview":true}}},"agentInfo":{"name":"Antigravity ACP Server","version":"1.5.25"},"authMethods":[{"id":"oauth-personal","name":"Log in with Google","description":"Log in with your Google account"}]},"id":"o_28ed9749-c94c-4e4e-9acb-01d160fd53d0"},"proc":"b054add32ab6ed52.1"}`,
	}
	var lastUps []agent.Update
	for _, raw := range lines {
		var l runner.Line
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			t.Fatalf("unmarshal line: %v", err)
		}
		ups, err := s.Apply(l)
		if err != nil {
			t.Fatalf("Apply seq %d: %v", l.Seq, err)
		}
		lastUps = ups
	}
	var initOC *agent.ControlOutcome
	for _, u := range lastUps {
		if u.Control != nil && u.Control.Subtype == "initialize" {
			initOC = u.Control
		}
	}
	if initOC == nil || !initOC.OK || !initOC.Verified {
		t.Fatalf("expected verified initialize ControlOutcome, got %+v", initOC)
	}

	// Stage 2: OpenSession must succeed and emit Verified=true + Models + CurrentModelID + CurrentModeID.
	if err := s.OpenSession("o_open", agent.LaunchOptions{}); err != nil {
		t.Fatalf("OpenSession: %v", err)
	}
	if len(w.lines) != 1 {
		t.Fatalf("expected 1 write from OpenSession, got %d", len(w.lines))
	}
	_, _ = s.Apply(runner.Line{Seq: 5, Time: 1796515871600, Src: runner.SrcHub, ID: "o_open", Proc: "b054add32ab6ed52.1", Line: w.lines[0].line})
	writtenEv, _ := json.Marshal(runner.Event{Event: runner.EventWritten, ID: "o_open", Proc: "b054add32ab6ed52.1"})
	_, _ = s.Apply(runner.Line{Seq: 6, Time: 1796515871601, Src: runner.SrcRunner, Proc: "b054add32ab6ed52.1", Line: writtenEv})
	openResp := json.RawMessage(`{"jsonrpc":"2.0","id":"o_open","result":{"sessionId":"37f2f543-8ee3-4cb3-9235-692f535c5a43","modes":{"currentModeId":"default"},"models":{"currentModelId":"gemini-4-neon-medium","availableModels":[{"modelId":"gemini-4-neon-medium","name":"Gemini 4 Neon (Medium)"}]}}}`)
	openUps, err := s.Apply(runner.Line{Seq: 7, Time: 1796515871700, Src: runner.SrcAgent, Proc: "b054add32ab6ed52.1", Line: openResp})
	if err != nil {
		t.Fatalf("Apply open_session: %v", err)
	}
	var openOC *agent.ControlOutcome
	var openTD *agent.ThreadDelta
	for _, u := range openUps {
		if u.Control != nil && u.Control.Subtype == "open_session" {
			openOC = u.Control
		}
		if u.Thread != nil {
			openTD = u.Thread
		}
	}
	if openOC == nil || !openOC.OK || !openOC.Verified {
		t.Fatalf("expected verified open_session ControlOutcome, got %+v", openOC)
	}
	if openTD == nil || openTD.Model == nil || *openTD.Model != "gemini-4-neon-medium" || len(openTD.Models) != 1 {
		t.Fatalf("unexpected open_session ThreadDelta: %+v", openTD)
	}
}

func TestSessionFoldsEffortModelsAndResolvesOnTurn(t *testing.T) {
	w := &fakeWriter{}
	s := (Adapter{}).NewSession(agent.Thread{ID: "t2", Cwd: "/tmp", PermMode: agent.ModeAuto}, w)
	_, _ = s.Apply(runner.Line{Seq: 1, Src: runner.SrcRunner, Proc: "p1", Line: json.RawMessage(`{"event":"start","proc":"p1"}`)})
	_ = s.Initialize("init1", agent.LaunchOptions{})
	_, _ = s.Apply(runner.Line{Seq: 2, Src: runner.SrcHub, Proc: "p1", ID: "init1", Line: w.lines[0].line})
	_, _ = s.Apply(runner.Line{Seq: 3, Src: runner.SrcRunner, Proc: "p1", Line: json.RawMessage(`{"event":"written","id":"init1"}`)})
	_, _ = s.Apply(runner.Line{Seq: 4, Src: runner.SrcAgent, Proc: "p1", Line: json.RawMessage(`{"jsonrpc":"2.0","id":"init1","result":{"protocolVersion":1}}`)})

	_ = s.(agent.SessionStager).OpenSession("open1", agent.LaunchOptions{})
	_, _ = s.Apply(runner.Line{Seq: 5, Src: runner.SrcHub, Proc: "p1", ID: "open1", Line: w.lines[1].line})
	_, _ = s.Apply(runner.Line{Seq: 6, Src: runner.SrcRunner, Proc: "p1", Line: json.RawMessage(`{"event":"written","id":"open1"}`)})
	ups, err := s.Apply(runner.Line{
		Seq: 7, Src: runner.SrcAgent, Proc: "p1",
		Line: json.RawMessage(`{"jsonrpc":"2.0","id":"open1","result":{"sessionId":"s_abc","models":{"currentModelId":"gemini-4-neon-medium","availableModels":[{"modelId":"gemini-4-neon-low","name":"Gemini 4 Neon (Low)"},{"modelId":"gemini-4-neon-medium","name":"Gemini 4 Neon (Medium)"},{"modelId":"gemini-4-neon-high","name":"Gemini 4 Neon (High)"}]}}}`),
	})
	if err != nil {
		t.Fatalf("Apply open_session: %v", err)
	}
	var td *agent.ThreadDelta
	for _, u := range ups {
		if u.Thread != nil {
			td = u.Thread
		}
	}
	if td == nil || td.Model == nil || *td.Model != "gemini-4-neon" || len(td.Models) != 1 || td.Models[0].ID != "gemini-4-neon" {
		t.Fatalf("expected folded gemini-4-neon, got %+v", td)
	}

	before := len(w.lines)
	if err := s.StartTurn(agent.TurnInput{MessageID: "m1", Text: "hi", Model: "gemini-4-neon", Effort: "high"}); err != nil {
		t.Fatalf("StartTurn: %v", err)
	}
	if len(w.lines) != before+2 {
		t.Fatalf("expected session/set_model + session/prompt, got %d writes", len(w.lines)-before)
	}
	if !strings.Contains(string(w.lines[before].line), `"method":"session/set_model"`) ||
		!strings.Contains(string(w.lines[before].line), `"modelId":"gemini-4-neon-high"`) {
		t.Fatalf("unexpected set_model write: %s", string(w.lines[before].line))
	}
	if !strings.Contains(string(w.lines[before+1].line), `"method":"session/prompt"`) {
		t.Fatalf("unexpected prompt write: %s", string(w.lines[before+1].line))
	}
}
