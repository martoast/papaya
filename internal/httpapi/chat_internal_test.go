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

func TestSameHostErrsTowardsWorker(t *testing.T) {
	require.True(t, sameHost("box.tail0000.ts.net", "box"))
	require.True(t, sameHost("BOX.", "box.other.net"))
	require.True(t, sameHost("100.64.0.9", "100.64.0.9"))
	require.False(t, sameHost("100.64.0.9", "100.64.0.10"))
	require.False(t, sameHost("100.64.0.9", "100"))
	require.False(t, sameHost("", "box"))
	require.False(t, sameHost("phone", "box"))
}
