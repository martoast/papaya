//go:build realcli

package main

// Real agent CLIs list the Papaya tools (agent-messaging part B). Not part of
// the normal suite: it needs claude, codex and agy installed and signed in on
// the machine it runs on, and it starts them (no model call is made).
//
//	go test -c -tags realcli -o /var/tmp/realcli.test ./cmd/papaya-runner
//	/var/tmp/realcli.test -test.run TestRealCLI -test.v
//
// Each CLI is started the way the hub starts it (the adapter's LaunchSpec with
// PapayaTools, Initialize and OpenSession) by a real runner daemon. A fake hub
// attached to the runner answers the Papaya MCP server: initialize, and
// tools/list with two tools. The CLI must ask for the tools through
// `papaya-runner mcp` (this test binary, see TestMain); Claude and Codex are
// also asked for their MCP status, which must name the tools.

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/agent/claude"
	"github.com/martoast/papaya/internal/agent/codex"
	"github.com/martoast/papaya/internal/agent/gemini"
	"github.com/martoast/papaya/internal/runner"
	"github.com/stretchr/testify/require"
)

// TestMain lets this binary be `papaya-runner mcp`: the daemon offers its own
// executable to the agent (runnerExecutable).
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "mcp" {
		if err := runCLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, "papaya-runner:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

var fakeTools = json.RawMessage(`[
 {"name":"list_agents","description":"List the agents you can reach.","inputSchema":{"type":"object","properties":{}},"_meta":{"anthropic/alwaysLoad":true}},
 {"name":"wait_for_agent","description":"Wait for an agent's run to end.","inputSchema":{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]},"_meta":{"anthropic/alwaysLoad":true}}
]`)

type fakeHub struct {
	t      *testing.T
	conn   interface{ Write([]byte) (int, error) }
	proc   string
	mu     sync.Mutex
	n      int
	calls  chan string // methods the Papaya server was asked
	agentL chan json.RawMessage
}

func (h *fakeHub) Write(id string, line json.RawMessage, redact []string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.n++
	if id == "" {
		id = fmt.Sprintf("w%d", h.n)
	}
	return writeFrame(h.conn, runner.HubFrame{Kind: "write", Proc: h.proc, ID: id, Line: line, Redact: redact})
}

func (h *fakeHub) answer(f runner.RunnerFrame) {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"params"`
	}
	_ = json.Unmarshal(f.Payload, &req)
	h.calls <- req.Method
	var result any
	switch req.Method {
	case "initialize":
		v := req.Params.ProtocolVersion
		if v == "" {
			v = "2025-06-18"
		}
		result = map[string]any{"protocolVersion": v, "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]any{"name": "papaya", "version": "test"}}
	case "tools/list":
		result = map[string]any{"tools": fakeTools}
	case "ping":
		result = map[string]any{}
	default:
		if len(req.ID) == 0 {
			_ = writeFrame(h.conn, runner.HubFrame{Kind: "mcp_result", ID: f.ID}) // a notification: nothing
			return
		}
		// An unknown method (Claude and Codex both try server/discover
		// first): method not found, as a real MCP server answers.
		resp, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID,
			"error": map[string]any{"code": -32601, "message": "method not found: " + req.Method}})
		h.mu.Lock()
		defer h.mu.Unlock()
		_ = writeFrame(h.conn, runner.HubFrame{Kind: "mcp_result", ID: f.ID, Payload: resp})
		return
	}
	resp, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	h.mu.Lock()
	defer h.mu.Unlock()
	_ = writeFrame(h.conn, runner.HubFrame{Kind: "mcp_result", ID: f.ID, Payload: resp})
}

func uuid() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// runCLI starts one agent with the Papaya tools and returns the fake hub,
// the session and a stop function.
func startCLI(t *testing.T, a agent.Adapter, th agent.Thread, edit ...func(*runner.Spec)) (*fakeHub, agent.Session, func()) {
	opt := agent.LaunchOptions{PapayaTools: true}
	spec, err := a.LaunchSpec(th, opt)
	require.NoError(t, err)
	for _, e := range edit {
		e(&spec)
	}
	parent, dir := makePrivateThreadDir(t)
	ready := make(chan Meta, 1)
	done := make(chan error, 1)
	go func() {
		done <- runDaemon(daemonConfig{threadDir: dir, ancestorStopDir: parent, spec: spec,
			intWait: time.Second, termWait: time.Second, readyNotify: func(m Meta) { ready <- m }})
	}()
	m := <-ready
	c := dialRunnerSock(t, dir)
	r := bufio.NewReader(c)
	require.NoError(t, writeFrame(c, sockHello{Kind: "attach", Gen: 1}))
	h := &fakeHub{t: t, conn: c, proc: m.Proc, calls: make(chan string, 64), agentL: make(chan json.RawMessage, 256)}
	s := a.NewSession(th, h)
	go func() {
		for {
			raw, oversize, err := readLineLimited(r, runner.MaxLineBytes)
			if err != nil || oversize {
				return
			}
			var f runner.RunnerFrame
			if json.Unmarshal(raw, &f) != nil {
				continue
			}
			switch f.Kind {
			case "mcp_call":
				go h.answer(f)
			case "line":
				l := runner.Line{Seq: f.Seq, Time: f.Time, Src: f.Src, Line: f.Line, ID: f.ID, Proc: f.Proc}
				_, _ = s.Apply(l)
				if l.Src == runner.SrcAgent {
					select {
					case h.agentL <- append(json.RawMessage(nil), l.Line...):
					default:
					}
				}
			}
		}
	}()
	stop := func() {
		_ = writeFrame(c, runner.HubFrame{Kind: "stop", Force: true})
		select {
		case <-done:
		case <-time.After(15 * time.Second):
		}
		c.Close()
	}
	return h, s, stop
}

func waitCall(t *testing.T, h *fakeHub, method string, within time.Duration) {
	t.Helper()
	deadline := time.After(within)
	for {
		select {
		case m := <-h.calls:
			t.Logf("papaya server asked: %s", m)
			if m == method {
				return
			}
		case <-deadline:
			t.Fatalf("the CLI never asked the Papaya server for %s", method)
		}
	}
}

// waitAgentLine returns the first agent line containing all of want.
func waitAgentLine(t *testing.T, h *fakeHub, within time.Duration, want ...string) string {
	t.Helper()
	deadline := time.After(within)
	for {
		select {
		case l := <-h.agentL:
			s := string(l)
			ok := true
			for _, w := range want {
				ok = ok && strings.Contains(s, w)
			}
			if ok {
				return s
			}
		case <-deadline:
			t.Fatalf("no agent line with %v", want)
		}
	}
}

func cwd(t *testing.T) string {
	d, err := os.MkdirTemp("/var/tmp", "papaya-realcli-")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func TestRealCLIClaude(t *testing.T) {
	th := agent.Thread{ID: "t_realcli_claude", Name: "realcli", Cwd: cwd(t), NativeSessionID: uuid(), PermMode: agent.ModeAuto, Agent: agent.KindClaude}
	h, s, stop := startCLI(t, claude.Adapter{}, th)
	defer stop()
	claudeToolsConnected(t, h, s)
}

// With a hub account Claude runs as CLAUDE_CODE_ENTRYPOINT=local-agent,
// which starts MCP servers with a minimal environment: the bridge's
// credentials reach `papaya-runner mcp` only because --mcp-config names
// them (${VAR}). The machine's own login is used here; only the entrypoint
// is the hub account's.
func TestRealCLIClaudeLocalAgent(t *testing.T) {
	th := agent.Thread{ID: "t_realcli_claude_la", Name: "realcli-la", Cwd: cwd(t), NativeSessionID: uuid(), PermMode: agent.ModeAuto, Agent: agent.KindClaude}
	h, s, stop := startCLI(t, claude.Adapter{}, th, func(sp *runner.Spec) { sp.Env["CLAUDE_CODE_ENTRYPOINT"] = "local-agent" })
	defer stop()
	claudeToolsConnected(t, h, s)
}

func claudeToolsConnected(t *testing.T, h *fakeHub, s agent.Session) {
	t.Helper()
	require.NoError(t, s.Initialize("init1", agent.LaunchOptions{PapayaTools: true}))
	waitCall(t, h, "tools/list", 60*time.Second)
	// mcp_status lists every server, the person's own included: only the
	// papaya entry is ever looked at or printed (others carry credentials).
	var papaya map[string]any
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("st%d", i)
		require.NoError(t, h.Write(id, json.RawMessage(`{"type":"control_request","request_id":"`+id+`","request":{"subtype":"mcp_status"}}`), nil))
		papaya = papayaEntry(t, waitAgentLine(t, h, 30*time.Second, `"`+id+`"`), "mcpServers")
		if papaya["status"] != "pending" {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Logf("claude papaya server: status=%v tools=%v", papaya["status"], toolNames(papaya["tools"]))
	require.Equal(t, "connected", papaya["status"])
}

// papayaEntry finds the server named papaya in a status answer, wherever the
// list of servers sits, and returns only that entry.
func papayaEntry(t *testing.T, line, listKey string) map[string]any {
	t.Helper()
	var found map[string]any
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if x["name"] == "papaya" {
				found = x
				return
			}
			for _, c := range x {
				walk(c)
			}
		case []any:
			for _, c := range x {
				walk(c)
			}
		}
	}
	var v any
	require.NoError(t, json.Unmarshal([]byte(line), &v))
	walk(v)
	require.NotNil(t, found, "no papaya server in the %s answer", listKey)
	delete(found, "config")
	return found
}

func toolNames(v any) []string {
	var out []string
	switch x := v.(type) {
	case []any:
		for _, t := range x {
			if m, ok := t.(map[string]any); ok {
				out = append(out, fmt.Sprint(m["name"]))
			}
		}
	case map[string]any:
		for k := range x {
			out = append(out, k)
		}
	}
	return out
}

func TestRealCLICodex(t *testing.T) {
	th := agent.Thread{ID: "t_realcli_codex", Name: "realcli", Cwd: cwd(t), PermMode: agent.ModeAuto, Agent: agent.KindCodex}
	h, s, stop := startCLI(t, codex.Adapter{}, th)
	defer stop()
	require.NoError(t, s.Initialize("init1", agent.LaunchOptions{PapayaTools: true}))
	time.Sleep(2 * time.Second)
	require.NoError(t, s.(agent.SessionStager).OpenSession("open1", agent.LaunchOptions{PapayaTools: true}))
	waitCall(t, h, "tools/list", 60*time.Second)
	require.NoError(t, h.Write("st1", json.RawMessage(`{"id":"st1","method":"mcpServerStatus/list","params":{}}`), nil))
	papaya := papayaEntry(t, waitAgentLine(t, h, 30*time.Second, `"st1"`), "mcpServerStatus/list")
	names := toolNames(papaya["tools"])
	t.Logf("codex papaya server: tools=%v", names)
	require.Contains(t, names, "list_agents")
	require.Contains(t, names, "wait_for_agent")
}

func TestRealCLIGemini(t *testing.T) {
	th := agent.Thread{ID: "t_realcli_gemini", Name: "realcli", Cwd: cwd(t), PermMode: agent.ModeAuto, Agent: agent.KindGemini}
	h, s, stop := startCLI(t, gemini.Adapter{}, th)
	defer stop()
	require.NoError(t, s.Initialize("init1", agent.LaunchOptions{PapayaTools: true}))
	var err error
	for i := 0; i < 100; i++ { // OpenSession refuses until the handshake is answered
		if err = s.(agent.SessionStager).OpenSession("open1", agent.LaunchOptions{PapayaTools: true}); err == nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	require.NoError(t, err)
	waitCall(t, h, "tools/list", 60*time.Second)
	line := waitAgentLine(t, h, 30*time.Second, `"open1"`)
	var resp struct {
		Error  any `json:"error"`
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal([]byte(line), &resp))
	t.Logf("agy session/new: session=%v error=%v", resp.Result.SessionID != "", resp.Error)
	require.Nil(t, resp.Error)
}
