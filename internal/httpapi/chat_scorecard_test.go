package httpapi_test

import (
	"context"
	"testing"

	"github.com/martoast/papaya/internal/httpapi"
	"github.com/stretchr/testify/require"
)

// A correction becomes a standing rule; the same correction again is a
// repeated mistake; both show in the scorecard.
func TestLogCorrectionAndScorecard(t *testing.T) {
	f := newChatFix(t, fixOpts{script: echoAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	cond, _ := f.mem.GetThread(context.Background(), m["id"].(string))

	text, isErr := f.mcp(cond, "log_correction", map[string]any{"what": "held the deploy for Alex", "rule": "Papaya deploys go to main once Sol signs off"})
	require.False(t, isErr, text)
	require.Contains(t, text, "now one of your standing instructions")
	text, _ = f.mcp(cond, "ledger_get", map[string]any{})
	require.Contains(t, text, "Papaya deploys go to main once Sol signs off")

	text, isErr = f.mcp(cond, "log_correction", map[string]any{"what": "held a deploy again", "rule": "papaya deploys go to main once Sol signs off"})
	require.False(t, isErr, text)
	require.Contains(t, text, "REPEATED mistake")

	text, isErr = f.mcp(cond, "scorecard", map[string]any{})
	require.False(t, isErr, text)
	require.Contains(t, text, "Corrections from the person: 2")
	require.Contains(t, text, "Repeated mistakes (a correction a standing rule already covered): 1")
}
