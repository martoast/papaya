//go:build linux

package chatflow

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/store"
)

// Case 1c. Chat runs only on machines selected for it
// (reviews/switch-tonight.md, blocking 3), through the real hub, real SSH
// and the real runner. The hub has one configured machine and no selection:
// the pilot's default allows it, and a thread is created there. The admin
// then takes it off the selection (the real PUT /api/chat/machines): a
// message on the existing thread starts no agent (the runner has no state
// for the thread), its turn ends undeliverable with the reason and the
// person is told; a new thread there is refused with machine_not_allowed;
// the shell lists the machine as not allowed.
func TestHubDelistedMachineRunsNoChat(t *testing.T) {
	h := newHubEnv(t)
	h.adapter.setExtra("--synthetic")
	cookie := h.bootstrap()
	s := h.dial(phone, cookie)
	s.waitApproval(agent.ApprovalHere)
	th := h.createThread(cookie, nil)
	s.subscribe(th.ID)

	code, body, _ := h.call(phone, "PUT", "/api/chat/machines", map[string]any{"machines": []string{}}, cookie)
	require.Equalf(t, http.StatusOK, code, "de-list: %s", body)

	a := s.sendOK(th.ID, "Say hello.")
	turn := strings.TrimPrefix(a.ItemID, th.ID+"/user:")
	var row store.OutboxEntry
	h.eventually("the turn refused", func() (bool, string) {
		rows, err := h.chat.Store.ListOutbox(h.ctx, th.ID)
		if err != nil {
			return false, err.Error()
		}
		for _, r := range rows {
			if r.ID == turn {
				row = r
			}
		}
		return row.State == store.OutboxUndeliverable, string(row.State)
	})
	require.Equal(t, httpapi.ReasonMachineNotAllowed, row.Reason)
	_, err := os.Stat(filepath.Join(h.runnerDir, "threads", th.ID))
	require.Truef(t, os.IsNotExist(err), "an agent was started on a de-listed machine: %v", err)
	items, _, err := h.chat.Store.ListItems(h.ctx, th.ID, 0, "")
	require.NoError(t, err)
	told := false
	for _, it := range items {
		told = told || (it.Type == agent.ItemNotice && strings.Contains(string(it.Payload), httpapi.ReasonMachineNotAllowed))
	}
	require.True(t, told, "the person is told")

	code, body, _ = h.call(phone, "POST", "/api/threads", map[string]string{"machine": machine, "cwd": h.project, "agent": agent.KindClaude}, cookie)
	require.Equalf(t, http.StatusForbidden, code, "a thread on a de-listed machine: %s", body)
	var refusal struct{ Error, Code string }
	require.NoError(t, json.Unmarshal(body, &refusal))
	require.Equal(t, "machine_not_allowed", refusal.Code)

	code, body, _ = h.call(phone, "GET", "/api/chat/machines", nil, cookie)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	var v httpapi.ChatMachinesView
	require.NoError(t, json.Unmarshal(body, &v))
	require.Equal(t, []httpapi.ChatMachineState{{Name: machine, Chat: agent.MachineChatNotAllowed}}, v.Configured)
}
