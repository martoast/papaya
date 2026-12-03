package test

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/sshx"
	"github.com/martoast/papaya/test/harness"
)

// waitShellExec waits until srv.Execs()[startIdx:] contains a shell-launch
// exec (carrying papaya_dir=) and returns it. This ignores unrelated snapshot
// execs (tmux capture-pane) that a WebSocket attach may issue concurrently.
func waitShellExec(t *testing.T, srv *harness.SSHServer, startIdx int) string {
	t.Helper()
	var found string
	require.Eventually(t, func() bool {
		execs := srv.Execs()
		for i := startIdx; i < len(execs); i++ {
			if strings.Contains(execs[i], "papaya_dir=") {
				found = execs[i]
				return true
			}
		}
		return false
	}, 5*time.Second, 20*time.Millisecond)
	return found
}

// runCapturedSSHCommand executes the exact command string captured by the fake
// SSH server inside a real POSIX sh, with stubbed tmux and SHELL so we can
// verify working directory, tmux arguments, fallback notices, and non-injection.
func runCapturedSSHCommand(t *testing.T, cmd, home string, withTmux bool) (string, error) {
	t.Helper()

	binDir := t.TempDir()
	fakeShell := filepath.Join(binDir, "fake-shell")
	require.NoError(t, os.WriteFile(fakeShell, []byte("#!/bin/sh\necho SHELL_PWD=$(pwd)\n"), 0o755))
	fakeTmux := filepath.Join(binDir, "tmux")
	require.NoError(t, os.WriteFile(fakeTmux, []byte("#!/bin/sh\n[ \"$1\" = set ] && exit 0\necho TMUX_PWD=$(pwd)\necho TMUX_ARGS=$*\n"), 0o755))

	pathEnv := "/usr/bin:/bin"
	if withTmux {
		pathEnv = binDir + ":" + pathEnv
	}
	c := exec.Command("sh", "-c", cmd)
	c.Env = []string{
		"HOME=" + home,
		"SHELL=" + fakeShell,
		"PATH=" + pathEnv,
	}
	out, err := c.CombinedOutput()
	return string(out), err
}

func TestTerminalSessionStartsInCwdAndRecordsThread(t *testing.T) {
	for _, withTmux := range []bool{false, true} {
		name := "plain"
		if withTmux {
			name = "tmux"
		}
		t.Run(name, func(t *testing.T) {
			st, srv := newStack(t, harness.StackOptions{Tmux: withTmux})
			c := st.Client(alice)

			home := t.TempDir()
			dir := filepath.Join(t.TempDir(), "work dir")
			require.NoError(t, os.MkdirAll(dir, 0o755))

			resp, body := c.CreateSessionBody(map[string]any{
				"host":   "devbox-1",
				"name":   "linked-term",
				"cols":   80,
				"rows":   24,
				"cwd":    dir,
				"thread": "thr_chat_42",
			})
			require.Equalf(t, http.StatusCreated, resp.StatusCode, "body: %s", body)

			var created harness.Session
			require.NoError(t, json.Unmarshal(body, &created))
			require.Equal(t, "thr_chat_42", created.Thread)

			ws := c.DialWS(created.ID)
			ws.WaitForState("connected", 10*time.Second)

			listed := c.ListSessions()
			require.Len(t, listed, 1)
			require.Equal(t, "thr_chat_42", listed[0].Thread)

			cmd := waitShellExec(t, srv, 0)
			out, err := runCapturedSSHCommand(t, cmd, home, withTmux)
			require.NoError(t, err, out)
			require.NotContains(t, out, "folder not found")
			if withTmux {
				require.Contains(t, out, "TMUX_PWD="+dir)
				require.Contains(t, out, "-c "+dir)
			} else {
				require.Contains(t, out, "SHELL_PWD="+dir)
			}
		})
	}
}

func TestTerminalSessionMissingCwdFallsBackToHomeWithNotice(t *testing.T) {
	for _, withTmux := range []bool{false, true} {
		name := "plain"
		if withTmux {
			name = "tmux"
		}
		t.Run(name, func(t *testing.T) {
			st, srv := newStack(t, harness.StackOptions{Tmux: withTmux})
			c := st.Client(alice)

			home := t.TempDir()
			missing := filepath.Join(t.TempDir(), "does-not-exist")

			resp, body := c.CreateSessionBody(map[string]any{
				"host": "devbox-1",
				"cwd":  missing,
				"cols": 80,
				"rows": 24,
			})
			require.Equalf(t, http.StatusCreated, resp.StatusCode, "body: %s", body)

			var created harness.Session
			require.NoError(t, json.Unmarshal(body, &created))

			ws := c.DialWS(created.ID)
			ws.WaitForState("connected", 10*time.Second)

			cmd := waitShellExec(t, srv, 0)
			out, err := runCapturedSSHCommand(t, cmd, home, withTmux)
			require.NoError(t, err, out)
			require.Contains(t, out, "folder not found")
			require.Contains(t, out, "starting in home")
			if withTmux {
				require.Contains(t, out, "TMUX_PWD="+home)
				require.Contains(t, out, "-c "+home)
			} else {
				require.Contains(t, out, "SHELL_PWD="+home)
			}
		})
	}
}

func TestTerminalSessionHostileCwdCannotInject(t *testing.T) {
	st, srv := newStack(t, harness.StackOptions{Tmux: true})
	c := st.Client(alice)

	// Invalid paths (relative, control characters including newlines, too long)
	// are rejected at the HTTP boundary before anything reaches SSH.
	invalid := []string{
		"relative/dir",
		"../etc",
		"/tmp/ok\ntouch /tmp/pwned",
		"/tmp/ok\rid",
		"/tmp/ok\x00id",
		"/tmp/ok\tid",
		"/tmp/ok\x1bid",
		"/" + strings.Repeat("a", sshx.MaxCwdLen),
	}
	for _, bad := range invalid {
		resp, _ := c.CreateSessionBody(map[string]any{
			"host": "devbox-1",
			"cwd":  bad,
			"cols": 80,
			"rows": 24,
		})
		require.Equalf(t, http.StatusBadRequest, resp.StatusCode, "expected 400 for cwd %q", bad)
	}
	require.Empty(t, srv.Execs(), "rejected cwd values must never reach SSH")

	// Invalid thread IDs are also rejected.
	for _, badThread := range []string{
		"thr\nbad",
		strings.Repeat("x", 200),
	} {
		resp, _ := c.CreateSessionBody(map[string]any{
			"host":   "devbox-1",
			"thread": badThread,
		})
		require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	}

	// Hostile paths with shell metacharacters (quotes, semicolons, $(), backticks)
	// are safely quoted and passed as arguments, never executed.
	home := t.TempDir()
	sentinel := filepath.Join(t.TempDir(), "pwned")
	hostile := []string{
		"/tmp/'; touch " + sentinel + "; '",
		"/tmp/$(touch " + sentinel + ")",
		"/tmp/`touch " + sentinel + "`",
		"/tmp/a;touch " + sentinel,
	}
	for _, hpath := range hostile {
		before := len(srv.Execs())
		resp, body := c.CreateSessionBody(map[string]any{
			"host": "devbox-1",
			"cwd":  hpath,
			"cols": 80,
			"rows": 24,
		})
		require.Equalf(t, http.StatusCreated, resp.StatusCode, "body: %s", body)

		var created harness.Session
		require.NoError(t, json.Unmarshal(body, &created))
		ws := c.DialWS(created.ID)
		ws.WaitForState("connected", 10*time.Second)

		cmd := waitShellExec(t, srv, before)
		out, err := runCapturedSSHCommand(t, cmd, home, true)
		require.NoError(t, err, out)
		require.NoFileExists(t, sentinel, "hostile path %q must not execute a command", hpath)
		require.Contains(t, out, "TMUX_PWD="+home)
		require.Contains(t, out, "folder not found")
	}
}

func TestTerminalSessionWithoutCwdOrThreadUnchanged(t *testing.T) {
	st, srv := newStack(t, harness.StackOptions{Tmux: false})
	c := st.Client(alice)

	resp, body := c.CreateSessionBody(map[string]any{
		"host": "devbox-1",
		"cols": 80,
		"rows": 24,
	})
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	require.NotContains(t, string(body), `"thread"`, "thread must be omitted when not provided")

	var created harness.Session
	require.NoError(t, json.Unmarshal(body, &created))
	ws := c.DialWS(created.ID)
	ws.WaitForState("connected", 10*time.Second)

	require.Empty(t, srv.Execs(), "plain session without cwd or tmux must use login shell")
}

func TestTerminalSessionThreadPersistsAcrossRestart(t *testing.T) {
	srv := harness.NewSSHServer(t, harness.AuthNone)
	st := harness.NewStack(t, map[string]*harness.SSHServer{"devbox-1": srv}, harness.StackOptions{Tmux: true})
	c := st.Client(alice)

	resp, body := c.CreateSessionBody(map[string]any{
		"host":   "devbox-1",
		"name":   "chat-term",
		"thread": "thr_persist_9",
	})
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	var created harness.Session
	require.NoError(t, json.Unmarshal(body, &created))

	ws := c.DialWS(created.ID)
	ws.WaitForState("connected", 10*time.Second)

	savePath := filepath.Join(t.TempDir(), "sessions.json")
	require.NoError(t, st.Hub.SaveSessions(savePath))

	st2 := harness.NewStack(t, map[string]*harness.SSHServer{"devbox-1": srv}, harness.StackOptions{Tmux: true})
	n, err := st2.Hub.RestoreSessions(savePath)
	require.NoError(t, err)
	require.Equal(t, 1, n)

	c2 := st2.Client(alice)
	restored := c2.ListSessions()
	require.Len(t, restored, 1)
	require.Equal(t, created.ID, restored[0].ID)
	require.Equal(t, "thr_persist_9", restored[0].Thread)
}
