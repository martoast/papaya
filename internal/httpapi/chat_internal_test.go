package httpapi

import (
	"context"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/require"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/types/key"

	"github.com/martoast/papaya/internal/runner"
)

// Every method of the stand-in runner client fails at once with the same
// clear error, so a thread that needs its agent fails visibly instead of
// waiting for a machine.
func TestTheUnavailableRunnerClientRefusesEverything(t *testing.T) {
	var c runner.Client = unavailableRunners{}
	ctx, tg := context.Background(), runner.Target{Host: "box", User: "dev"}
	_, err := c.EnsureBinary(ctx, tg)
	require.ErrorIs(t, err, errNoRunnerClient)
	require.ErrorIs(t, c.Start(ctx, tg, runner.Spec{}), errNoRunnerClient)
	conn, err := c.Attach(ctx, tg, "t", 0, 1)
	require.ErrorIs(t, err, errNoRunnerClient)
	require.Nil(t, conn)
	_, err = c.List(ctx, tg)
	require.ErrorIs(t, err, errNoRunnerClient)
	require.ErrorIs(t, c.Stop(ctx, tg, "t", true), errNoRunnerClient)
	require.ErrorIs(t, c.RemoveState(ctx, tg, "t"), errNoRunnerClient)
	require.EqualError(t, errNoRunnerClient, "the runner client is not built into this version")
}

// Machines are resolved to node ids precisely: a full name only to that
// node, an address only to the node holding it, and a bare name to every
// node answering to it (which errs towards worker).
func TestMachinesResolveToNodeIDs(t *testing.T) {
	ip := func(s string) netip.Addr { return netip.MustParseAddr(s) }
	st := &ipnstate.Status{
		Self: &ipnstate.PeerStatus{ID: "nHub", DNSName: "hub.tail0000.ts.net.", HostName: "hub"},
		Peer: map[key.NodePublic]*ipnstate.PeerStatus{
			key.NewNode().Public(): {ID: "nBoxA", DNSName: "box.tail0000.ts.net.", HostName: "box", TailscaleIPs: []netip.Addr{ip("100.64.0.1")}},
			key.NewNode().Public(): {ID: "nBoxB", DNSName: "box.tail1111.ts.net.", HostName: "box", TailscaleIPs: []netip.Addr{ip("100.64.0.2")}},
			key.NewNode().Public(): {ID: "nLaptop", DNSName: "laptop.tail0000.ts.net.", HostName: "Work-Laptop"},
		},
	}
	require.Equal(t, map[string]bool{"nBoxA": true}, nodeIDsOf(st, []string{"BOX.tail0000.ts.net."}))
	require.Equal(t, map[string]bool{"nBoxB": true}, nodeIDsOf(st, []string{"100.64.0.2"}))
	require.Equal(t, map[string]bool{"nBoxA": true, "nBoxB": true}, nodeIDsOf(st, []string{"box"}))
	require.Equal(t, map[string]bool{"nLaptop": true}, nodeIDsOf(st, []string{"work-laptop"}))
	require.Equal(t, map[string]bool{"nHub": true}, nodeIDsOf(st, []string{"hub"}))
	require.Empty(t, nodeIDsOf(st, []string{"box.example.com", "100.64.0.9", "", "elsewhere"}))
}

// The built-in account resolver resolves nothing, and says so.
func TestTheBuiltInAccountResolverRefuses(t *testing.T) {
	uid, err := unresolvedAccounts{}.EffectiveUser(context.Background(), "box", "dev")
	require.Empty(t, uid)
	require.EqualError(t, err, "cannot resolve the account on box yet")
}
