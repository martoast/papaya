package httpapi_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
)

// The single-person pilot runs chat on a machine only as the account
// configured for it in the hub's settings (reviews/chat-wire-r5-3da36e0.md,
// "Main-instance gate"): another login, root included, is refused with 403
// account_not_allowed naming the machine, before the machine is identified
// or dialled (so before readiness or any agent), with nothing written and
// nothing claimed. The configured login, named or left empty, passes.
func TestPilotChatOnlyAsTheConfiguredAccount(t *testing.T) {
	f := newChatFix(t, fixOpts{onePerson: true})
	phone := f.bootstrap()
	ctx := context.Background()

	for _, spelling := range []string{"box", "box.tail0000.ts.net"} {
		for _, login := range []string{"root", "bob", "ops", "Dev", "dev "} {
			writes, ids, sent, p := f.db.writes.Load(), f.ident.callsFor("box.tail0000.ts.net"), f.targets.sentTo("node:nBox"), f.policy()
			code, body, _ := f.call(rootPhone, "POST", "/api/threads", map[string]string{
				"machine": spelling, "sshUser": login, "cwd": "/work/project", "agent": agent.KindClaude,
			}, phone)
			if login == "dev " {
				// Surrounding space is trimmed: this is the configured login.
				require.Equalf(t, http.StatusCreated, code, "%q: %s", login, body)
				continue
			}
			require.Equalf(t, http.StatusForbidden, code, "%s as %q: %s", spelling, login, body)
			r := asRefusal(t, body)
			require.Equal(t, "account_not_allowed", r.Code)
			require.Contains(t, r.Error, "chat on box ")
			require.Equal(t, writes, f.db.writes.Load(), "something was written")
			require.Equal(t, ids, f.ident.callsFor("box.tail0000.ts.net"), "the machine was identified")
			require.Equal(t, sent, f.targets.sentTo("node:nBox"), "a connection was made")
			require.Equal(t, p, f.policy())
		}
	}

	explicit := f.createThread(rootPhone, phone, map[string]string{"machine": "box", "sshUser": "dev"})
	implicit := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	require.Equal(t, "dev", explicit.SSHUser)
	require.Equal(t, "dev", implicit.SSHUser)
	ts, err := f.mem.ListThreads(ctx, storeAll)
	require.NoError(t, err)
	require.Len(t, ts, 4) // the two above and the two trimmed "dev " ones
	for _, th := range ts {
		require.Equal(t, "dev", th.SSHUser, "a thread runs as another account")
	}

	// Another machine: its own configured account, not box's.
	code, body, _ := f.call(rootPhone, "POST", "/api/threads", map[string]string{
		"machine": "bobbox", "sshUser": "dev", "cwd": "/w", "agent": agent.KindClaude,
	}, phone)
	require.Equalf(t, http.StatusForbidden, code, "%s", body)
	r := asRefusal(t, body)
	require.Equal(t, "account_not_allowed", r.Code)
	require.Contains(t, r.Error, "chat on bobbox ")
}
