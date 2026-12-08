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
	since     int64
	ledger    string
	watched   string
	focused   string
	renamed   string
	settled   string
	configReq ConfigRequest
	cancelled string
	usage     string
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
func (f *fakeConductor) Watch(_ context.Context, _ agent.Thread, name, runID, thenNote string) (string, error) {
	f.watched = name + "|" + runID + "|" + thenNote
	return "watching", nil
}
func (f *fakeConductor) Focus(_ context.Context, _ agent.Thread, name string) (string, error) {
	f.focused = name
	return "focused " + name, nil
}
func (f *fakeConductor) Rename(_ context.Context, _ agent.Thread, name, newName string) (string, error) {
	f.renamed = name + "->" + newName
	return "renamed", nil
}
func (f *fakeConductor) Settle(_ context.Context, _ agent.Thread, name string, settled bool) (string, error) {
	if settled {
		f.settled = name + ":settled"
	} else {
		f.settled = name + ":unsettled"
	}
	return f.settled, nil
}
func (f *fakeConductor) SetConfig(_ context.Context, _ agent.Thread, req ConfigRequest) (string, error) {
	f.configReq = req
	return "updated", nil
}
func (f *fakeConductor) CancelQueued(_ context.Context, _ agent.Thread, name, runID string) (string, error) {
	f.cancelled = name + "|" + runID
	return "cancelled", nil
}
func (f *fakeConductor) AccountUsage(context.Context, agent.Thread) (string, error) {
	return f.usage, nil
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
	fc := &fakeConductor{usage: "machines: hp (online)"}
	s := &Server{B: fc}
	plain := agent.Thread{ID: "t1", Name: "me", Agent: "claude"}
	cond := agent.Thread{ID: "c1", Name: "Conductor", Agent: "claude", Conductor: true}
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	allCond := []string{
		"overview", "ledger_get", "ledger_set", "watch_agent",
		"focus_chat", "rename_chat", "settle_chat", "set_chat_config", "cancel_queued", "account_usage",
	}
	for _, n := range allCond {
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
	if m := callAs(t, s, plain, `{"jsonrpc":"2.0","id":31,"method":"tools/call","params":{"name":"focus_chat","arguments":{"name":"Neon"}}}`); m["error"] == nil {
		t.Fatalf("focus_chat in a plain chat: %v", m)
	}

	c := func(msg string) (string, bool) { return toolText(t, callAs(t, s, cond, msg)) }
	if txt, isErr := c(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"overview","arguments":{"since":2}}}`); isErr || txt != "the board" || fc.since != 2 {
		t.Fatalf("overview: %q %v since=%d", txt, isErr, fc.since)
	}
	if _, isErr := c(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"overview","arguments":{"bogus":1}}}`); !isErr {
		t.Fatal("unknown argument accepted")
	}
	if txt, isErr := c(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"ledger_set","arguments":{"intents":["x"],"projects":{"papaya":"Papaya"}}}}`); isErr || !strings.Contains(txt, `"x"`) {
		t.Fatalf("ledger_set: %q", txt)
	}
	if txt, _ := c(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"ledger_get","arguments":{}}}`); !strings.Contains(txt, `"x"`) {
		t.Fatalf("ledger_get: %q", txt)
	}
	if _, isErr := c(`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"watch_agent","arguments":{"name":" "}}}`); !isErr {
		t.Fatal("blank watch name accepted")
	}
	if _, isErr := c(`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"watch_agent","arguments":{"name":"Neon","runId":"r9","then":"tell Henry to deploy"}}}`); isErr || fc.watched != "Neon|r9|tell Henry to deploy" {
		t.Fatalf("watch: %v %q", isErr, fc.watched)
	}
	if txt, isErr := c(`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"focus_chat","arguments":{"name":"Neon"}}}`); isErr || fc.focused != "Neon" || !strings.Contains(txt, "Neon") {
		t.Fatalf("focus_chat: %v %q %q", isErr, txt, fc.focused)
	}
	if _, isErr := c(`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"rename_chat","arguments":{"name":"Old","newName":"New"}}}`); isErr || fc.renamed != "Old->New" {
		t.Fatalf("rename_chat: %v %q", isErr, fc.renamed)
	}
	if _, isErr := c(`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"settle_chat","arguments":{"name":"Old"}}}`); isErr || fc.settled != "Old:settled" {
		t.Fatalf("settle_chat default: %v %q", isErr, fc.settled)
	}
	if _, isErr := c(`{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"settle_chat","arguments":{"name":"Old","settled":false}}}`); isErr || fc.settled != "Old:unsettled" {
		t.Fatalf("settle_chat false: %v %q", isErr, fc.settled)
	}
	if _, isErr := c(`{"jsonrpc":"2.0","id":14,"method":"tools/call","params":{"name":"set_chat_config","arguments":{"name":"Neon"}}}`); !isErr {
		t.Fatal("empty set_chat_config accepted")
	}
	if _, isErr := c(`{"jsonrpc":"2.0","id":15,"method":"tools/call","params":{"name":"set_chat_config","arguments":{"name":"Neon","permMode":"full"}}}`); !isErr {
		t.Fatal("permMode accepted by set_chat_config")
	}
	if _, isErr := c(`{"jsonrpc":"2.0","id":16,"method":"tools/call","params":{"name":"set_chat_config","arguments":{"name":"Neon","model":"opus","effort":"high"}}}`); isErr || fc.configReq.Name != "Neon" || fc.configReq.Model == nil || *fc.configReq.Model != "opus" {
		t.Fatalf("set_chat_config: %v %+v", isErr, fc.configReq)
	}
	if _, isErr := c(`{"jsonrpc":"2.0","id":17,"method":"tools/call","params":{"name":"cancel_queued","arguments":{"name":"Builder","runId":"r4"}}}`); isErr || fc.cancelled != "Builder|r4" {
		t.Fatalf("cancel_queued: %v %q", isErr, fc.cancelled)
	}
	if txt, isErr := c(`{"jsonrpc":"2.0","id":18,"method":"tools/call","params":{"name":"account_usage","arguments":{}}}`); isErr || !strings.Contains(txt, "hp (online)") {
		t.Fatalf("account_usage: %v %q", isErr, txt)
	}
}
