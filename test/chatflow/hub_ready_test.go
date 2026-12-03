//go:build linux

package chatflow

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/store"
)

// Case 1b. A machine where the agent cannot be found is reported when the
// thread is created, not after the first message (16-cutover.md F2, F3):
// through the real hub and real SSH, the creation is refused with code
// machine_not_ready and words that name the machine and the agent; no
// thread stored. The probe installs papaya-runner to ask it (the verdict is
// the runner's own, the one its start applies: reviews/chat-wire-d039b30.md,
// blocking 2), so the runner is on the machine afterwards; nothing was
// started. With the agent there, the same creation succeeds.
func TestHubCreationRefusedWhenTheAgentIsMissing(t *testing.T) {
	h := newHubEnv(t)
	missing := filepath.Join(h.dir, "no-such-agent")
	fake := h.adapter.bin
	h.adapter.bin = missing
	h.restart()
	cookie := h.bootstrap()

	body := map[string]string{"machine": machine, "cwd": h.project, "agent": "claude"}
	code, out, _ := h.call(phone, "POST", "/api/threads", body, cookie)
	require.Equalf(t, http.StatusServiceUnavailable, code, "create: %s", out)
	var refusal struct{ Error, Code string }
	require.NoError(t, json.Unmarshal(out, &refusal))
	require.Equal(t, "machine_not_ready", refusal.Code)
	require.Contains(t, refusal.Error, "chat cannot run on "+machine)
	require.Contains(t, refusal.Error, missing+" was not found on this machine")
	_, err := os.Stat(h.remoteBin)
	require.NoError(t, err, "the probe did not install the runner to ask it")
	_, err = os.Stat(filepath.Join(h.runnerDir, "threads"))
	require.True(t, os.IsNotExist(err), "something was started on the machine")
	ts, err := h.chat.Store.ListThreads(h.ctx, store.ThreadFilter{IncludeArchived: true, IncludeSettled: true})
	require.NoError(t, err)
	require.Empty(t, ts)

	h.adapter.bin = fake
	h.restart()
	h.createThread(h.mint(), nil)
}
