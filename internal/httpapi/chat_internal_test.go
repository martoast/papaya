package httpapi

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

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

// The built-in account resolver resolves nothing, and says so.
func TestTheBuiltInAccountResolverRefuses(t *testing.T) {
	uid, err := unresolvedAccounts{}.EffectiveUser(context.Background(), &TargetConn{Target: "node:n1", Host: "box", User: "dev"})
	require.Empty(t, uid)
	require.EqualError(t, err, "cannot resolve the account on box yet")
}
