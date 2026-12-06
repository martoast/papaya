package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/vault"
)

// Account changes check their caller again at the vault write
// (reviews/account-token-67feeb5.md, claude-accounts-201a17f.md 5): a
// session revoked or expired while the request was on its way changes
// nothing and leaves no success audit.

const fenceSecret = "sk-ant-oat01-SYNTHETIC-FENCE-SECRET-0123456789"

func accountFix(t *testing.T) (*chatFix, *vault.Vault) {
	t.Helper()
	v, err := vault.Open(filepath.Join(t.TempDir(), "vault"), vault.Options{Now: func() int64 { return time.Now().UnixMilli() }})
	require.NoError(t, err)
	t.Cleanup(func() { v.Close() })
	return newChatFix(t, fixOpts{providerAccounts: &httpapi.AccountOptions{Vault: v}}), v
}

func (f *chatFix) successAudits(action string) int {
	f.t.Helper()
	es, err := f.mem.ListAudit(context.Background(), store.AuditFilter{})
	require.NoError(f.t, err)
	n := 0
	for _, e := range es {
		if e.Action == action && e.Outcome == "ok" {
			n++
		}
	}
	return n
}

func TestAccountWritesRecheckTheirCaller(t *testing.T) {
	revocations := map[string]func(f *chatFix, phone string){
		"session ended": func(f *chatFix, phone string) {
			code, _, _ := f.call(rootPhone, "DELETE", "/api/chat/session", nil, phone)
			require.Equal(f.t, http.StatusNoContent, code)
		},
		"session expired": func(f *chatFix, _ string) { f.clock.advance(13 * time.Hour) },
	}
	for name, revoke := range revocations {
		t.Run(name, func(t *testing.T) {
			f, v := accountFix(t)
			phone := f.bootstrap()
			// One account to rename, grant and remove.
			code, body, _ := f.call(rootPhone, "POST", "/api/chat/accounts/token", map[string]string{"driver": "claude", "label": "Claude 1", "token": fenceSecret}, phone)
			require.Equalf(t, http.StatusOK, code, "%s", body)
			var in vault.Info
			require.NoError(t, json.Unmarshal(body, &in))
			held := newGateOnce()
			release := held.releaseOnTestEnd(t)
			httpapi.SetBeforeAccountWrite(f.chat, held.pass)

			for _, r := range []struct {
				method, path string
				body         any
			}{
				{"POST", "/api/chat/accounts/token", map[string]string{"driver": "claude", "label": "Claude 2", "token": fenceSecret + "X"}},
				{"PATCH", "/api/chat/accounts/" + in.ID, map[string]string{"label": "Renamed"}},
				{"DELETE", "/api/chat/accounts/" + in.ID + "/machines/box", nil},
				{"DELETE", "/api/chat/accounts/" + in.ID, nil},
			} {
				// A fresh session for each request, revoked while it is held.
				cookie := f.mint(rootPhone)
				enrolls := f.successAudits("account.enroll")
				held = newGateOnce()
				release = held.releaseOnTestEnd(t)
				httpapi.SetBeforeAccountWrite(f.chat, held.pass)
				held.armed.Store(true)
				done := f.asyncCall(rootPhone, r.method, r.path, r.body, cookie)
				<-held.entered
				revoke(f, cookie)
				release()
				require.Equalf(t, http.StatusForbidden, <-done, "%s %s", r.method, r.path)
				list := v.List()
				require.Len(t, list, 1, "%s %s", r.method, r.path)
				require.Equal(t, "Claude 1", list[0].Label)
				require.True(t, list[0].AllMachines || len(list[0].Machines) > 0)
				require.Equal(t, enrolls, f.successAudits("account.enroll"))
			}
		})
	}
}

// The browser route keeps no typed identity, refuses a token pasted as the
// name, and never echoes the token.
func TestAccountTokenRouteHygiene(t *testing.T) {
	f, v := accountFix(t)
	phone := f.bootstrap()
	code, body, _ := f.call(rootPhone, "POST", "/api/chat/accounts/token", map[string]string{"driver": "claude", "label": fenceSecret, "token": fenceSecret}, phone)
	require.Equal(t, http.StatusBadRequest, code)
	require.NotContains(t, string(body), fenceSecret)
	code, body, _ = f.call(rootPhone, "POST", "/api/chat/accounts/token", map[string]string{"driver": "claude " + fenceSecret, "label": "x", "token": fenceSecret}, phone)
	require.Equal(t, http.StatusBadRequest, code)
	require.NotContains(t, string(body), fenceSecret, "the driver field is echoed")
	code, body, _ = f.call(rootPhone, "POST", "/api/chat/accounts/token", map[string]string{"driver": "claude", "label": "Claude 1", "token": fenceSecret, "identity": "someone@else.example"}, phone)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	require.NotContains(t, string(body), fenceSecret)
	require.Empty(t, v.List()[0].Identity, "a typed identity was stored")
	es, err := f.mem.ListAudit(context.Background(), store.AuditFilter{})
	require.NoError(t, err)
	for _, e := range es {
		raw, _ := json.Marshal(e)
		require.NotContains(t, string(raw), fenceSecret)
	}
}

// A member's chats never run on the hub's (the admin's) accounts.
func TestMembersCannotUseHubAccounts(t *testing.T) {
	f, v := accountFix(t)
	phone := f.bootstrap()
	code, body, _ := f.call(rootPhone, "POST", "/api/chat/accounts/token", map[string]string{"driver": "claude", "label": "Claude 1", "token": fenceSecret}, phone)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	in := v.List()[0]
	aliceS := f.person(alicePhone)
	code, body, _ = f.call(alicePhone, "POST", "/api/threads", map[string]any{"machine": "spare", "agent": agent.KindClaude, "cwd": "/w", "account": agent.HubAccountPrefix + in.ID}, aliceS)
	require.Equalf(t, http.StatusForbidden, code, "%s", body)
	require.Contains(t, string(body), "admin's")
	th := f.createThread(alicePhone, aliceS, map[string]string{"machine": "spare"})
	require.False(t, strings.HasPrefix(th.Account, agent.HubAccountPrefix), "a member's chat defaulted to a hub account: %q", th.Account)
	mine := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	require.Equal(t, agent.HubAccountPrefix+in.ID, mine.Account, "the admin's chats keep the default")
}
