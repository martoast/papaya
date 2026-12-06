package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/runner"
	"github.com/stretchr/testify/require"
)

func TestSessionScanImportAndLiveGuard(t *testing.T) {
	live := true
	stopped := false

	f := newChatFix(t, fixOpts{
		extra: func(o *httpapi.ChatOptions) {
			o.ScanSessions = func(_ context.Context, _ runner.Target, _ string, _ int) ([]runner.NativeSession, error) {
				return []runner.NativeSession{
					{ID: "sess-claude-1", Agent: "claude", Cwd: "/home/alex/app", Title: "Fix auth", Live: live, LivePID: 9001, TmuxSession: "Neon", TmuxPane: "%2", UpdatedAt: 1764655200000},
					{ID: "sess-codex-1", Agent: "codex", Cwd: "/home/alex/box", Title: "Build check", Live: false, UpdatedAt: 1764655100000},
				}, nil
			}
			o.ReadSession = func(_ context.Context, _ runner.Target, agentKind, sessionID string, _ int) (*runner.NativeTranscript, error) {
				return &runner.NativeTranscript{
					Session: runner.NativeSession{
						ID: sessionID, Agent: agentKind, Cwd: "/home/alex/app", Title: "Fix auth",
						Live: live && sessionID == "sess-claude-1", LivePID: 9001, TmuxSession: "Neon", TmuxPane: "%2",
					},
					Items: []runner.ImportedItem{
						{Kind: "user", Text: "Please check auth.go", Timestamp: 1764655200000},
						{Kind: "tool", ToolName: "Read", Timestamp: 1764655201000},
						{Kind: "assistant", Text: "Found the issue.", Timestamp: 1764655202000},
					},
					TotalItems: 3,
				}, nil
			}
			o.StopSessionProcess = func(_ context.Context, _ runner.Target, pid int, pane string) error {
				if pid == 9001 && pane == "%2" {
					stopped = true
					live = false
				}
				return nil
			}
		},
	})
	phone := f.bootstrap()

	// 1. Scan lists native sessions.
	code, out, _ := f.call(rootPhone, "GET", "/api/chat/sessions/scan?machine=box", nil, phone)
	require.Equal(t, http.StatusOK, code, string(out))
	var scanResp struct {
		Machine  string `json:"machine"`
		Sessions []struct {
			ID              string `json:"id"`
			Agent           string `json:"agent"`
			Live            bool   `json:"live"`
			AlreadyImported bool   `json:"alreadyImported"`
		} `json:"sessions"`
	}
	require.NoError(t, json.Unmarshal(out, &scanResp))
	require.Len(t, scanResp.Sessions, 2)
	require.Equal(t, "sess-claude-1", scanResp.Sessions[0].ID)
	require.True(t, scanResp.Sessions[0].Live)

	// 2. Live-session guard refuses import while process is still running.
	code, out, _ = f.call(rootPhone, "POST", "/api/chat/sessions/import", map[string]any{
		"machine": "box", "agent": "claude", "sessionId": "sess-claude-1", "name": "Neon",
	}, phone)
	require.Equal(t, http.StatusConflict, code, string(out))
	require.Contains(t, string(out), "session_live")

	// 3. With stopTab:true, cleanly stops live process, imports with NativeSessionID + NativeOpened + AccountMachine + backfilled items.
	code, out, _ = f.call(rootPhone, "POST", "/api/chat/sessions/import", map[string]any{
		"machine": "box", "agent": "claude", "sessionId": "sess-claude-1", "name": "Neon", "stopTab": true, "tabId": "tab_neon",
	}, phone)
	require.Equal(t, http.StatusOK, code, string(out))
	require.True(t, stopped)

	var impResp struct {
		Thread         agent.Thread `json:"thread"`
		ImportedItems  int          `json:"importedItems"`
		AlreadyExisted bool         `json:"alreadyExisted"`
		SourceTabID    string       `json:"sourceTabId"`
	}
	require.NoError(t, json.Unmarshal(out, &impResp))
	require.Equal(t, "sess-claude-1", impResp.Thread.NativeSessionID)
	require.True(t, impResp.Thread.NativeOpened)
	require.Equal(t, agent.AccountMachine, impResp.Thread.Account)
	require.Equal(t, "Neon", impResp.Thread.Name)
	require.Equal(t, 3, impResp.ImportedItems)
	require.False(t, impResp.AlreadyExisted)
	require.Equal(t, "tab_neon", impResp.SourceTabID)

	// Verify backfilled timeline items in store (1 notice + 3 transcript items).
	snap, err := f.mem.Snapshot(t.Context(), impResp.Thread.ID, 50)
	require.NoError(t, err)
	require.Len(t, snap.Items, 4)
	require.Equal(t, agent.ItemNotice, snap.Items[0].Type)
	require.Equal(t, agent.ItemUserMessage, snap.Items[1].Type)
	require.Equal(t, agent.ItemTool, snap.Items[2].Type)
	require.Equal(t, agent.ItemAssistantMessage, snap.Items[3].Type)

	// 4. Importing the same session a second time is idempotent.
	code, out, _ = f.call(rootPhone, "POST", "/api/chat/sessions/import", map[string]any{
		"machine": "box", "agent": "claude", "sessionId": "sess-claude-1", "name": "Neon",
	}, phone)
	require.Equal(t, http.StatusOK, code, string(out))
	var impResp2 struct {
		Thread         agent.Thread `json:"thread"`
		AlreadyExisted bool         `json:"alreadyExisted"`
	}
	require.NoError(t, json.Unmarshal(out, &impResp2))
	require.True(t, impResp2.AlreadyExisted)
	require.Equal(t, impResp.Thread.ID, impResp2.Thread.ID)

	// 5. Scan now marks sess-claude-1 as alreadyImported.
	code, out, _ = f.call(rootPhone, "GET", "/api/chat/sessions/scan?machine=box", nil, phone)
	require.Equal(t, http.StatusOK, code, string(out))
	require.NoError(t, json.Unmarshal(out, &scanResp))
	require.True(t, scanResp.Sessions[0].AlreadyImported)
}
