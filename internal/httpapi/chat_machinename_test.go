package httpapi_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/setup"
)

// A thread names its machine as the hub configures it, never by its identity
// key: from its creation, and after the machine is renamed, from the
// verification pass that follows the change, as a thread event the sidebar
// gets. A machine no longer configured leaves the thread its last name.
func TestThreadMachineNameFollowsTheSettings(t *testing.T) {
	f := newChatFix(t, fixOpts{machineNames: true})
	ctx := context.Background()
	phone := f.bootstrap()
	f.verifyAll(phone)
	th := f.createThread(rootPhone, phone, map[string]string{"machine": "spare"})
	require.Equal(t, "node:nSpare", th.Machine)
	require.Equal(t, "spare", th.MachineName)

	require.NoError(t, f.settings.Update(func(s *setup.Settings) {
		i := slices.IndexFunc(s.Machines, func(m setup.Machine) bool { return m.Name == "spare" })
		s.Machines[i].Name = "attic"
	}))
	f.verifyAll(phone)
	got, err := f.mem.GetThread(ctx, th.ID)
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
