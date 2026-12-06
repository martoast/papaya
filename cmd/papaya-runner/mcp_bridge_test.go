package main

import (
	"bufio"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/runner"
	"github.com/stretchr/testify/require"
)

// The Papaya MCP tools through `papaya-runner mcp` as a real CLI uses them
// (runner.CapMCP): the agent's first initialize may come before the hub
// attaches, notifications are passed on and never answered, an answer is one
// line, a tools/call may outlive the short timeout, and {{papaya:runner}} is
// replaced without a credential socket.
func TestMCPBridgeAsARealCLIUsesIt(t *testing.T) {
	parent, dir := makePrivateThreadDir(t)
	ready := make(chan Meta, 1)
	done := make(chan error, 1)
	go func() {
		done <- runDaemon(daemonConfig{
			threadDir:       dir,
			ancestorStopDir: parent,
			spec: runner.Spec{
				Thread: "t_mcp_bridge",
				Agent:  "fake",
				// The fake agent reports what a CLI launching `papaya-runner mcp` would see.
				Argv: []string{"/bin/sh", "-c",
					`printf '{"mcpToken":"%s","sock":"%s","runner":"%s"}\n' "$PAPAYA_MCP_TOKEN" "$PAPAYA_MCP_SOCK" "$1"; sleep 30`,
					"sh", runner.RunnerPlaceholder},
				Cwd: dir,
			},
			intWait:        200 * time.Millisecond,
			termWait:       200 * time.Millisecond,
			mcpTimeout:     150 * time.Millisecond,
			mcpCallTimeout: 10 * time.Second,
			readyNotify:    func(m Meta) { ready <- m },
		})
	}()
	m := <-ready

	// The token comes from the agent's own output, read from the log by an
	// attach that is NOT the writer yet (gen 0 would be; read-only peek first).
	tokenFromLog := func() (tok, sock, exe string) {
		c := dialRunnerSock(t, dir)
		defer c.Close()
		r := bufio.NewReader(c)
		require.NoError(t, writeFrame(c, sockHello{Kind: "attach", Gen: 1, After: 0}))
		for {
			f := readFrame(t, r)
			if f.Kind == "line" && f.Src == runner.SrcAgent {
				var msg struct{ MCPToken, Sock, Runner string }
				if json.Unmarshal(f.Line, &msg) == nil && msg.MCPToken != "" {
					return msg.MCPToken, msg.Sock, msg.Runner
				}
			}
		}
	}
	token, sock, exe := tokenFromLog()
	require.Equal(t, filepath.Join(dir, "runner.sock"), sock)
	require.True(t, filepath.IsAbs(exe), "runner placeholder replaced without a credential socket: %q", exe)
	require.NotContains(t, exe, "{{")
	// That attach detached: no writer now. Wait until the daemon sees it.
	time.Sleep(200 * time.Millisecond)

	// The CLI connects and sends initialize before the hub attaches.
	mcp := dialRunnerSock(t, dir)
	mcpR := bufio.NewReader(mcp)
	require.NoError(t, writeFrame(mcp, sockHello{Kind: "mcp", Token: token, Proc: m.Proc}))
	require.NoError(t, writeFrame(mcp, json.RawMessage(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`)))
	time.Sleep(300 * time.Millisecond)

	hub := dialRunnerSock(t, dir)
	hubR := bufio.NewReader(hub)
	require.NoError(t, writeFrame(hub, sockHello{Kind: "attach", Gen: 2, After: 1 << 40}))
	hello := readFrame(t, hubR)
	require.Equal(t, "hello", hello.Kind)
	require.True(t, runner.HasCap(hello, runner.CapMCP), "caps %v", hello.Caps)

	nextCall := func() runner.RunnerFrame {
		for {
			f := readFrame(t, hubR)
			if f.Kind == "mcp_call" {
				return f
			}
		}
	}
	answer := func(id string, payload string) {
		require.NoError(t, writeFrame(hub, runner.HubFrame{Kind: "mcp_result", ID: id, Payload: json.RawMessage(payload)}))
	}

	// initialize waited for the hub; the answer, sent indented, is one line.
	f := nextCall()
	require.Contains(t, string(f.Payload), `"initialize"`)
	answer(f.ID, "{\n  \"jsonrpc\": \"2.0\",\n  \"id\": 0,\n  \"result\": {\"serverInfo\": {\"name\": \"papaya\"}}\n}")
	line, _, err := readLineLimited(mcpR, 4096)
	require.NoError(t, err)
	require.Equal(t, `{"jsonrpc":"2.0","id":0,"result":{"serverInfo":{"name":"papaya"}}}`, strings.TrimSpace(string(line)))

	// A notification is passed on and never answered, even if the hub answers it.
	require.NoError(t, writeFrame(mcp, json.RawMessage(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)))
	f = nextCall()
	require.Contains(t, string(f.Payload), `notifications/initialized`)
	answer(f.ID, ``)

	// A tools/call outlives the short timeout (150 ms here) and gets its answer.
	require.NoError(t, writeFrame(mcp, json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wait_for_agent"}}`)))
	f = nextCall()
	time.Sleep(600 * time.Millisecond)
	answer(f.ID, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"done"}]}}`)

	// The very next line the CLI reads is the tools/call answer: nothing was
	// written for the notification.
	line, _, err = readLineLimited(mcpR, 4096)
	require.NoError(t, err)
	require.Contains(t, string(line), `"id":1`)
	require.Contains(t, string(line), `"done"`)

	// Any other request still times out at the short timeout.
	require.NoError(t, writeFrame(mcp, json.RawMessage(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)))
	_ = nextCall()
	line, _, err = readLineLimited(mcpR, 4096)
	require.NoError(t, err)
	require.Contains(t, string(line), "timed out")

	require.NoError(t, writeFrame(hub, runner.HubFrame{Kind: "stop", Force: true}))
	require.NoError(t, <-done)
}

func TestJSONRPCRequestOrNotification(t *testing.T) {
	require.True(t, isJSONRPCRequest(json.RawMessage(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)))
	require.True(t, isJSONRPCRequest(json.RawMessage(`{"jsonrpc":"2.0","id":"a","method":"ping"}`)))
	require.False(t, isJSONRPCRequest(json.RawMessage(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":3}}`)))
	require.False(t, isJSONRPCRequest(json.RawMessage(`{"jsonrpc":"2.0","id":null,"method":"x"}`)))
	require.False(t, isJSONRPCRequest(json.RawMessage(`{"jsonrpc":"2.0","id":4,"result":{}}`)))
	require.True(t, isJSONRPCRequest(json.RawMessage(`not json`)))
	require.Equal(t, "tools/call", jsonRPCMethod(json.RawMessage(`{"method":"tools/call"}`)))
}
