package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/vault"
	"github.com/stretchr/testify/require"
)

// Who pays (P1): a person spends only their own accounts, or as the chat's
// owner or its collaborator, the owner's quota; a teammate's own account
// runs on the owner's chat only with the share's consent; agents and linked
// people never name a payer.
func TestPayers(t *testing.T) {
	f, v := accountFix(t)
	ctx := context.Background()
	hubAcct, err := v.Enroll(root, vault.NewAccount{Driver: agent.KindClaude, Kind: vault.KindAPIKey, Label: "Hub", APIKey: "sk-ant-oat01-hub-0123456789"})
	require.NoError(t, err)
	velAcct, err := v.Enroll(alice, vault.NewAccount{Owner: alice, Driver: agent.KindClaude, Kind: vault.KindAPIKey, Label: "Alice's", APIKey: "sk-ant-oat01-alice-0123456789"})
	require.NoError(t, err)
	bobAcct, err := v.Enroll("bob@example.com", vault.NewAccount{Owner: "bob@example.com", Driver: agent.KindClaude, Kind: vault.KindAPIKey, Label: "Bob's", APIKey: "sk-ant-oat01-bob-0123456789"})
	require.NoError(t, err)
	hub, vel, bob := agent.HubAccountPrefix+hubAcct.ID, agent.HubAccountPrefix+velAcct.ID, agent.HubAccountPrefix+bobAcct.ID

	th := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder"})
	th, _ = f.mem.GetThread(ctx, th.ID)
	owner := agent.Caller{Login: root}
	collab := agent.Caller{Login: "linked:local:" + alice, AgentOf: "fed:local:share:" + alice, Linked: &agent.LinkedSender{Link: "local", Owner: alice, Person: true}}
	drv := func(acct string) agent.Driver { return agent.Driver{Agent: agent.KindClaude, Account: acct} }

	// The owner: the hub's accounts and the machine; never a teammate's.
	p, msg := f.chat.DriverCheck(ctx, owner, th, drv(hub))
	require.Equal(t, root, p, msg)
	_, msg = f.chat.DriverCheck(ctx, owner, th, drv(vel))
	require.Contains(t, msg, "someone else's")
	require.NotEmpty(t, f.chat.SwitchCheck(ctx, owner, th, agent.KindClaude, vel), "a chat's default on a teammate's account")

	// Not shared: Alice's own account is refused here (no consent).
	_, msg = f.chat.DriverCheck(ctx, collab, th, drv(vel))
	require.Contains(t, msg, "not allowed your own account")
	code, body, _ := f.call(rootPhone, http.MethodPost, "/api/shares", map[string]any{"kind": "thread", "targetId": th.ID, "linkId": "local", "login": alice, "role": "collaborator", "allowSeat": false}, "")
	require.Equal(t, http.StatusCreated, code, string(body))
	var sh agent.Share
	require.NoError(t, json.Unmarshal(body, &sh))
	_, msg = f.chat.DriverCheck(ctx, collab, th, drv(vel))
	require.Contains(t, msg, "not allowed your own account", "consent off")
	// The owner's quota is hers to use either way.
	p, msg = f.chat.DriverCheck(ctx, collab, th, drv(hub))
	require.Equal(t, root, p, msg)
	// Shared with consent (the default for a teammate): her own account, paid by her.
	code, _, _ = f.call(rootPhone, http.MethodDelete, "/api/shares/"+sh.ID, nil, "")
	require.Equal(t, http.StatusNoContent, code)
	code, body, _ = f.call(rootPhone, http.MethodPost, "/api/shares", map[string]any{"kind": "thread", "targetId": th.ID, "linkId": "local", "login": alice, "role": "collaborator"}, "")
	require.Equal(t, http.StatusCreated, code, string(body))
	require.Contains(t, string(body), `"allowSeat":true`)
	// She must consent too: her sign-in runs on the owner's machine.
	_, msg = f.chat.DriverCheck(ctx, collab, th, drv(vel))
	require.Contains(t, msg, "seat-consent")
	code, body, _ = f.call(alicePhone, http.MethodGet, "/api/shared", nil, "")
	require.Contains(t, string(body), `"seatAllowed":true`)
	require.NotContains(t, string(body), `"seatConsented":true`)
	code, body, _ = f.call(alicePhone, http.MethodPost, "/api/shared/local/"+th.ID+"/seat", map[string]any{"consent": true}, "")
	require.Equal(t, http.StatusOK, code, string(body))
	p, msg = f.chat.DriverCheck(ctx, collab, th, drv(vel))
	require.Equal(t, alice, p, msg)
	th.Payer = alice
	th.Account = vel
	require.Empty(t, f.chat.TokenRefusal(ctx, th), "her process gets her token")
	th.Payer = root
	require.NotEmpty(t, f.chat.TokenRefusal(ctx, th), "never as the owner's")
	th.Payer, th.Account = "", ""
	// Never another member's account; never for an agent or a linked person.
	_, msg = f.chat.DriverCheck(ctx, collab, th, drv(bob))
	require.Contains(t, msg, "someone else's")
	_, msg = f.chat.DriverCheck(ctx, agent.Caller{Login: root, AgentOf: "t_bot"}, th, drv(hub))
	require.Empty(t, msg, "an agent of the owner's is the owner's sender here; threads refuses it before")
	linked := agent.Caller{Login: "linked:l1", AgentOf: "fed:l1:share:x", Linked: &agent.LinkedSender{Link: "l1", Owner: "x@y.z", Person: true}}
	_, msg = f.chat.DriverCheck(ctx, linked, th, drv(hub))
	require.NotEmpty(t, msg)

	// A member's own chat runs on her own account, never the hub's.
	code, body, _ = f.call(alicePhone, http.MethodPost, "/api/threads", map[string]string{"machine": "box", "agent": agent.KindClaude, "cwd": "/w", "account": hub}, "")
	require.Equal(t, http.StatusForbidden, code, string(body))
	code, body, _ = f.call(alicePhone, http.MethodPost, "/api/threads", map[string]string{"machine": "box", "agent": agent.KindClaude, "cwd": "/w", "account": bob}, "")
	require.Equal(t, http.StatusForbidden, code, string(body))
	code, body, _ = f.call(alicePhone, http.MethodPost, "/api/threads", map[string]string{"machine": "spare", "agent": agent.KindClaude, "cwd": "/w", "account": vel}, "")
	require.Equal(t, http.StatusCreated, code, string(body))
}

// A person adds, lists and removes their own account; an OpenRouter key is
// refused; nobody sees or removes another's.
func TestMyAccounts(t *testing.T) {
	f, v := accountFix(t)
	phone := f.bootstrap()
	code, body, _ := f.call(rootPhone, http.MethodPost, "/api/chat/my-accounts", map[string]any{"driver": "claude", "label": "Mine", "token": "sk-or-v1-0123456789abcdef0123"}, phone)
	require.Equal(t, http.StatusBadRequest, code, string(body))
	code, body, _ = f.call(rootPhone, http.MethodPost, "/api/chat/my-accounts", map[string]any{"driver": "claude", "label": "Mine", "token": "sk-ant-oat01-mine-0123456789abcdef"}, phone)
	require.Equal(t, http.StatusCreated, code, string(body))
	var in vault.Info
	require.NoError(t, json.Unmarshal(body, &in))
	require.Equal(t, root, in.Owner)
	code, body, _ = f.call(rootPhone, http.MethodGet, "/api/chat/my-accounts", nil, phone)
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, string(body), in.ID)
	require.NotContains(t, string(body), "sk-ant", "never the secret")
	other, err := v.Enroll("bob@example.com", vault.NewAccount{Owner: "bob@example.com", Driver: agent.KindClaude, Kind: vault.KindAPIKey, Label: "Bob's", APIKey: "sk-ant-oat01-bob-0123456789"})
	require.NoError(t, err)
	code, _, _ = f.call(rootPhone, http.MethodDelete, "/api/chat/my-accounts/"+other.ID, nil, phone)
	require.Equal(t, http.StatusNotFound, code)
	code, _, _ = f.call(rootPhone, http.MethodDelete, "/api/chat/my-accounts/"+in.ID, nil, phone)
	require.Equal(t, http.StatusNoContent, code)
	_, ok := v.Get(in.ID)
	require.False(t, ok)
}
