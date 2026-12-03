package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/setup"
)

// A thread names its machine as the hub configures it, never by its identity
// key: from its creation, and after the machine is renamed, from the
// verification pass that follows the change, as a thread event the sidebar
// gets. A machine no longer configured leaves the thread its last name. A
// quarantine of the machine is noted on the thread until it is lifted.
func TestThreadMachineNameFollowsTheSettings(t *testing.T) {
	f := newChatFix(t, fixOpts{machines: true})
	ctx := context.Background()
	phone := f.bootstrap()
	f.verifyAll(phone)
	th := f.createThread(rootPhone, phone, map[string]string{"machine": "spare"})
	require.Equal(t, "node:nSpare", th.Machine)
	require.Equal(t, "spare", th.MachineName)
	require.Zero(t, th.Attention)

	// Quarantined: the thread's row says so, from the pass that found it,
	// until the admin accepts the machine as it was.
	f.ident.set(spareHost, "nImposter")
	f.verifyAll(phone)
	got, err := f.mem.GetThread(ctx, th.ID)
	require.NoError(t, err)
	require.Equal(t, agent.AttentionQuarantined, got.Attention.Kind)
	require.Contains(t, got.Attention.Text, "spare")
	require.Equal(t, "spare", got.MachineName, "a quarantined machine keeps the thread's name")
	f.ident.set(spareHost, "nSpare")
	code, body, _ := f.call(rootPhone, "POST", "/api/chat/machines/verify", map[string]any{"accept": []string{spareHost}}, phone)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	got, err = f.mem.GetThread(ctx, th.ID)
	require.NoError(t, err)
	require.Zero(t, got.Attention, "the quarantine note stays after the machine was accepted")

	require.NoError(t, f.settings.Update(func(s *setup.Settings) {
		i := slices.IndexFunc(s.Machines, func(m setup.Machine) bool { return m.Name == "spare" })
		s.Machines[i].Name = "attic"
	}))
	f.verifyAll(phone)
	got, err = f.mem.GetThread(ctx, th.ID)
	require.NoError(t, err)
	require.Equal(t, "attic", got.MachineName)
	require.Equal(t, th.Machine, got.Machine, "the identity the thread runs on does not change")
	evs, _, err := f.mem.ListEventsAfter(ctx, th.ID, 0, 0, 0)
	require.NoError(t, err)
	last := evs[len(evs)-1]
	var shown agent.Thread
	require.Equal(t, agent.EventThread, last.Kind)
	require.NoError(t, json.Unmarshal(last.Payload, &shown))
	require.Equal(t, "attic", shown.MachineName)

	require.NoError(t, f.settings.Update(func(s *setup.Settings) {
		s.Machines = slices.DeleteFunc(s.Machines, func(m setup.Machine) bool { return m.Name == "attic" })
	}))
	f.verifyAll(phone)
	got, err = f.mem.GetThread(ctx, th.ID)
	require.NoError(t, err)
	require.Equal(t, "attic", got.MachineName, "a machine no longer configured keeps its last name")
}
