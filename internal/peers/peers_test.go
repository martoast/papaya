package peers

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
)

type fakeBackend struct {
	shared []string
	sent   []string
	wait   time.Duration
}

func (f *fakeBackend) List(context.Context, agent.Thread) ([]Agent, error) {
	return []Agent{{Name: "Neon", Kind: "tab", Machine: "hp"}, {Name: "builder", Kind: "chat", Machine: "mini", Provider: "codex"}}, nil
}
func (f *fakeBackend) Read(_ context.Context, _ agent.Thread, name string, n int) (string, error) {
	return name + " lines " + string(rune('0'+n%10)), nil
}
func (f *fakeBackend) Send(_ context.Context, _ agent.Thread, to, text, mode string) (Delivery, error) {
	if to == "nobody" {
		return Delivery{}, errors.New("no chat or tab is called nobody")
	}
	f.sent = append(f.sent, to+"|"+text+"|"+mode)
	return Delivery{To: to, Kind: "chat", Delivery: "started", RunID: "r1"}, nil
}
func (f *fakeBackend) Wait(_ context.Context, _ agent.Thread, name, runID string, d time.Duration) (WaitResult, error) {
	f.wait = d
	return WaitResult{Name: name, Status: "completed", Text: "done " + runID}, nil
}
func (f *fakeBackend) Start(_ context.Context, _ agent.Thread, r StartRequest) (Delivery, error) {
	return Delivery{To: r.Name, Kind: "chat", Delivery: "started"}, nil
}
func (f *fakeBackend) Interrupt(context.Context, agent.Thread, string) error { return nil }
func (f *fakeBackend) Share(_ context.Context, _ agent.Thread, path, caption string) (ShareResult, error) {
	f.shared = append(f.shared, path+"|"+caption)
	return ShareResult{Name: "shot.png", Kind: "image", Size: 3}, nil
}

func call(t *testing.T, s *Server, msg string) map[string]any {
	t.Helper()
	out := s.Handle(context.Background(), agent.Thread{ID: "t1", Name: "me", MachineName: "hp", Agent: "claude"}, json.RawMessage(msg))
	if out == nil {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("unreadable answer %s: %v", out, err)
	}
	return m
}

func TestInitializeEchoesProtocolVersion(t *testing.T) {
	s := &Server{B: &fakeBackend{}, Version: "x"}
	m := call(t, s, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`)
	r := m["result"].(map[string]any)
	if r["protocolVersion"] != "2025-03-26" {
		t.Fatalf("protocolVersion = %v", r["protocolVersion"])
	}
	if r["serverInfo"].(map[string]any)["name"] != "papaya" {
		t.Fatal("serverInfo.name")
	}
}

// All three CLIs ask server/discover before initialize; a result there kept
// Codex from initializing (Henry2's real-CLI test). It must be an error.
func TestUnknownMethodIsMethodNotFound(t *testing.T) {
	s := &Server{B: &fakeBackend{}}
	m := call(t, s, `{"jsonrpc":"2.0","id":"a","method":"server/discover"}`)
	e, ok := m["error"].(map[string]any)
	if !ok || e["code"].(float64) != -32601 {
		t.Fatalf("want -32601, got %v", m)
	}
}

func TestNotificationsGetNothing(t *testing.T) {
	s := &Server{B: &fakeBackend{}}
	if m := call(t, s, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); m != nil {
		t.Fatalf("notification answered: %v", m)
	}
	if m := call(t, s, `{"jsonrpc":"2.0","id":null,"method":"notifications/cancelled"}`); m != nil {
		t.Fatalf("null-id notification answered: %v", m)
	}
	if m := call(t, s, `{"jsonrpc":"2.0","id":3,"result":{}}`); m != nil {
		t.Fatalf("response answered: %v", m)
	}
}

func TestToolsListAlwaysLoaded(t *testing.T) {
	s := &Server{B: &fakeBackend{}}
	m := call(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	tools := m["result"].(map[string]any)["tools"].([]any)
	names := map[string]bool{}
	for _, x := range tools {
		tm := x.(map[string]any)
		names[tm["name"].(string)] = true
		if tm["name"] == "send_message" {
			if tm["_meta"].(map[string]any)["anthropic/alwaysLoad"] != true {
				t.Fatal("send_message not always-loaded")
			}
		}
	}
	for _, n := range []string{"list_agents", "send_message", "wait_for_agent", "read_agent", "start_chat", "interrupt_agent", "whoami", "share_file"} {
		if !names[n] {
			t.Fatalf("missing tool %s", n)
		}
	}
}

func toolText(t *testing.T, m map[string]any) (string, bool) {
	t.Helper()
	r := m["result"].(map[string]any)
	c := r["content"].([]any)[0].(map[string]any)
	return c["text"].(string), r["isError"].(bool)
}

func TestSendMessageDefaultsAndValidation(t *testing.T) {
	fb := &fakeBackend{}
	s := &Server{B: fb}
	txt, isErr := toolText(t, call(t, s, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"send_message","arguments":{"to":"builder","text":"hi"}}}`))
	if isErr || !strings.Contains(txt, `"runId": "r1"`) {
		t.Fatalf("send: %v %s", isErr, txt)
	}
	if fb.sent[0] != "builder|hi|auto" {
		t.Fatalf("sent %v", fb.sent)
	}
	_, isErr = toolText(t, call(t, s, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"send_message","arguments":{"to":"builder","text":"hi","mode":"shout"}}}`))
	if !isErr {
		t.Fatal("bad mode accepted")
	}
	_, isErr = toolText(t, call(t, s, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"send_message","arguments":{"to":"builder","text":"hi","extra":1}}}`))
	if !isErr {
		t.Fatal("unknown argument accepted")
	}
	big := strings.Repeat("x", MaxMessageBytes+1)
	_, isErr = toolText(t, call(t, s, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"send_message","arguments":{"to":"builder","text":"`+big+`"}}}`))
	if !isErr {
		t.Fatal("oversized message accepted")
	}
	txt, isErr = toolText(t, call(t, s, `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"send_message","arguments":{"to":"nobody","text":"hi"}}}`))
	if !isErr || !strings.Contains(txt, "nobody") {
		t.Fatalf("backend error not surfaced: %s", txt)
	}
}

func TestWaitIsCapped(t *testing.T) {
	fb := &fakeBackend{}
	s := &Server{B: fb}
	call(t, s, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"wait_for_agent","arguments":{"name":"builder","runId":"r1","timeoutSec":99999}}}`)
	if fb.wait != MaxWait {
		t.Fatalf("wait %v, want %v", fb.wait, MaxWait)
	}
	call(t, s, `{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"wait_for_agent","arguments":{"name":"builder"}}}`)
	if fb.wait != DefaultWait {
		t.Fatalf("default wait %v", fb.wait)
	}
}

func TestUnknownToolIsProtocolError(t *testing.T) {
	s := &Server{B: &fakeBackend{}}
	m := call(t, s, `{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"rm_rf","arguments":{}}}`)
	if _, ok := m["error"]; !ok {
		t.Fatalf("unknown tool: %v", m)
	}
}

func TestWhoami(t *testing.T) {
	s := &Server{B: &fakeBackend{}}
	txt, isErr := toolText(t, call(t, s, `{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"whoami"}}`))
	if isErr || !strings.Contains(txt, `"name": "me"`) {
		t.Fatalf("whoami: %s", txt)
	}
}

func TestShareFileArguments(t *testing.T) {
	fb := &fakeBackend{}
	s := &Server{B: fb}
	txt, isErr := toolText(t, call(t, s, `{"jsonrpc":"2.0","id":20,"method":"tools/call","params":{"name":"share_file","arguments":{"path":"/tmp/rec/shot.png","caption":"  the login page  "}}}`))
	if isErr || !strings.Contains(txt, `"name": "shot.png"`) || fb.shared[0] != "/tmp/rec/shot.png|the login page" {
		t.Fatalf("share: %v %s %v", isErr, txt, fb.shared)
	}
	for _, args := range []string{`{}`, `{"path":"shot.png"}`, `{"path":"/tmp/../etc/passwd"}`, `{"path":"/tmp/x.png","extra":1}`,
		`{"path":"/tmp/x.png","caption":"` + strings.Repeat("x", 501) + `"}`} {
		if _, isErr := toolText(t, call(t, s, `{"jsonrpc":"2.0","id":21,"method":"tools/call","params":{"name":"share_file","arguments":`+args+`}}`)); !isErr {
			t.Errorf("accepted %s", args)
		}
	}
	if len(fb.shared) != 1 {
		t.Errorf("the backend was called for refused arguments: %v", fb.shared)
	}
}

func TestHumanCheckInstructionsForEveryRole(t *testing.T) {
	for _, me := range []agent.Thread{{}, {ProjectLead: true}, {Conductor: true}} {
		for _, phrase := range []string{"CAPTCHA", "keep the exact tab open", "interactive card", "unavailable or unconfirmed", "Only the person solves it"} {
			if !strings.Contains(instructionsFor(me), phrase) {
				t.Errorf("missing %q for lead=%v conductor=%v", phrase, me.ProjectLead, me.Conductor)
			}
		}
	}
}
