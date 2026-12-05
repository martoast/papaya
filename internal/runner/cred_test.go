package runner_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/sshx"
	"github.com/martoast/papaya/test/harness"
)

const credTestToken = "tok-ZZ-hub-cred-marker-ZZ.abc_DEF/+="

// attachCredConn attaches to a fake runner whose hello is helloJSON and
// whose answers to "cred" frames come from answer ("" = no answer). It
// returns the connection and what the runner received.
func attachCredConn(t *testing.T, helloJSON string, writeTimeout time.Duration, answer func(f runner.HubFrame) string) (runner.Conn, func() []runner.HubFrame) {
	t.Helper()
	var mu sync.Mutex
	var got []runner.HubFrame
	srv := newFaultSSHServer(t, func(user, cmd string, ch ssh.Channel, req *ssh.Request) {
		_ = req.Reply(true, nil)
		_, _ = io.WriteString(ch, helloJSON+"\n")
		sc := bufio.NewScanner(ch)
		sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for sc.Scan() {
			var f runner.HubFrame
			if err := json.Unmarshal(sc.Bytes(), &f); err != nil || f.Kind != "cred" {
				continue
			}
			mu.Lock()
			got = append(got, f)
			mu.Unlock()
			if a := answer(f); a != "" {
				_, _ = io.WriteString(ch, a+"\n")
			}
		}
		sendExitStatus(ch, 0)
	})
	d := harness.NewCountingDialer(map[string]string{"devbox-1": srv.addr})
	pool := sshx.NewPool(d, sshx.Config{
		UseTailscaleSSH: true,
		KnownHostsPath:  srv.knownHostsFile(t, "devbox-1"),
	})
	t.Cleanup(pool.CloseAll)
	client, err := runner.NewSSHClient(runner.SSHClientConfig{
		Pool:          pool,
		RemoteBinPath: "/usr/local/bin/papaya-runner",
		WriteTimeout:  writeTimeout,
	})
	require.NoError(t, err)
	conn, err := client.Attach(context.Background(), runner.Target{Host: "devbox-1", User: "tester"}, "t_cred", 0, 1)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn, func() []runner.HubFrame {
		mu.Lock()
		defer mu.Unlock()
		return append([]runner.HubFrame(nil), got...)
	}
}

func TestSetCredentialAckRefusalsAndNoTokenInErrors(t *testing.T) {
	const hello = `{"k":"hello","thread":"t_cred","state":"running","proc":"r1.1","logId":"l1","procSeq":1,"caps":["cred"]}`
	conn, received := attachCredConn(t, hello, 1500*time.Millisecond, func(f runner.HubFrame) string {
		id, _ := json.Marshal(f.ID)
		switch {
		case f.Proc != "r1.1":
			return `{"k":"err","id":` + string(id) + `,"proc":"r1.1","msg":"` + runner.ErrStaleProcess.Error() + `"}`
		case f.ID == "c-ro":
			return `{"k":"err","id":"c-ro","proc":"r1.1","msg":"` + runner.ErrReadOnly.Error() + `"}`
		case f.ID == "c-closing":
			return `{"k":"err","id":"c-closing","proc":"r1.1","msg":"` + runner.ErrClosing.Error() + `"}`
		case f.ID == "c-stopped":
			return `{"k":"err","id":"c-stopped","proc":"r1.1","msg":"` + runner.ErrStopped.Error() + `"}`
		case f.ID == "c-refused":
			return `{"k":"err","id":"c-refused","proc":"r1.1","msg":"` + runner.ErrCredRefused.Error() + `: the agent process was not started with a credential socket"}`
		case f.ID == "c-echo":
			// A runner that quotes the token back in its error.
			var p runner.CredPayload
			_ = json.Unmarshal(f.Payload, &p)
			msg, _ := json.Marshal("something went wrong with " + p.Token)
			return `{"k":"err","id":"c-echo","proc":"r1.1","msg":` + string(msg) + `}`
		case f.ID == "c-echo-refused":
			var p runner.CredPayload
			_ = json.Unmarshal(f.Payload, &p)
			msg, _ := json.Marshal(runner.ErrCredRefused.Error() + ": " + p.Token)
			return `{"k":"err","id":"c-echo-refused","proc":"r1.1","msg":` + string(msg) + `}`
		case f.ID == "c-wrong-proc-ack":
			return `{"k":"ack","id":"c-wrong-proc-ack","proc":"r9.9"}`
		case f.ID == "c-silent":
			return ""
		default:
			return `{"k":"ack","id":` + string(id) + `,"proc":"r1.1"}`
		}
	})
	require.Equal(t, []string{"cred"}, conn.Hello().Caps)
	require.True(t, runner.HasCap(conn.Hello(), runner.CapCred))
	cc, ok := conn.(runner.CredentialConn)
	require.True(t, ok, "the attached connection carries credentials")
	ctx := context.Background()

	noToken := func(err error) {
		t.Helper()
		require.Error(t, err)
		require.NotContains(t, err.Error(), credTestToken)
		require.NotContains(t, err.Error(), "ZZ-hub-cred-marker-ZZ")
	}

	// Acked.
	require.NoError(t, cc.SetCredential(ctx, "r1.1", "c-ok", credTestToken, 1_700_000_000_000))
	// The wire shape, exactly.
	frames := received()
	require.Len(t, frames, 1)
	require.Equal(t, "cred", frames[0].Kind)
	require.Equal(t, "r1.1", frames[0].Proc)
	require.Equal(t, "c-ok", frames[0].ID)
	require.JSONEq(t, `{"token":"`+credTestToken+`","expiresAt":1700000000000}`, string(frames[0].Payload))
	require.Empty(t, frames[0].Line)
	require.Empty(t, frames[0].Redact)

	// An id is made up when none is given; an empty token clears.
	require.NoError(t, cc.SetCredential(ctx, "r1.1", "", "", 0))
	frames = received()
	require.Len(t, frames, 2)
	require.NotEmpty(t, frames[1].ID)
	require.JSONEq(t, `{"token":"","expiresAt":0}`, string(frames[1].Payload))

	// Stale process, superseded generation, closing, stopped: Write's errors.
	err := cc.SetCredential(ctx, "r0.7", "c-stale", credTestToken, 0)
	require.ErrorIs(t, err, runner.ErrStaleProcess)
	noToken(err)
	err = cc.SetCredential(ctx, "r1.1", "c-ro", credTestToken, 0)
	require.ErrorIs(t, err, runner.ErrReadOnly)
	noToken(err)
	err = cc.SetCredential(ctx, "r1.1", "c-closing", credTestToken, 0)
	require.ErrorIs(t, err, runner.ErrClosing)
	noToken(err)
	err = cc.SetCredential(ctx, "r1.1", "c-stopped", credTestToken, 0)
	require.ErrorIs(t, err, runner.ErrStopped)
	noToken(err)
	// An ack that names another process is not an ack for ours.
	err = cc.SetCredential(ctx, "r1.1", "c-wrong-proc-ack", credTestToken, 0)
	require.ErrorIs(t, err, runner.ErrStaleProcess)
	noToken(err)

	// Refused by the runner.
	err = cc.SetCredential(ctx, "r1.1", "c-refused", credTestToken, 0)
	require.ErrorIs(t, err, runner.ErrCredRefused)
	require.Contains(t, err.Error(), "credential socket")
	noToken(err)

	// Whatever the runner says, the token is not in the error.
	err = cc.SetCredential(ctx, "r1.1", "c-echo", credTestToken, 0)
	noToken(err)
	err = cc.SetCredential(ctx, "r1.1", "c-echo-refused", credTestToken, 0)
	require.ErrorIs(t, err, runner.ErrCredRefused)
	noToken(err)

	// Tokens the channel does not carry are never sent.
	before := len(received())
	for _, bad := range []string{
		"two words", "tab\there", "line\nbreak", "nul\x00", "nbsp ", "bad\xffutf8",
		strings.Repeat("x", runner.MaxCredTokenBytes+1),
	} {
		err = cc.SetCredential(ctx, "r1.1", "c-invalid", bad, 0)
		require.ErrorIs(t, err, runner.ErrCredInvalid)
		if len(bad) > 16 {
			require.NotContains(t, err.Error(), bad)
		}
	}
	require.ErrorIs(t, cc.SetCredential(ctx, "r1.1", "c-invalid", credTestToken, -1), runner.ErrCredInvalid)
	require.Len(t, received(), before)
	require.NoError(t, cc.SetCredential(ctx, "r1.1", "c-max", strings.Repeat("x", runner.MaxCredTokenBytes), 0))

	// No answer: a deadline error, without the token; the same id is not
	// reused on this attachment, another one works.
	start := time.Now()
	err = cc.SetCredential(ctx, "r1.1", "c-silent", credTestToken, 0)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(start), 10*time.Second)
	noToken(err)
	err = cc.SetCredential(ctx, "r1.1", "c-silent", credTestToken, 0)
	noToken(err)
	require.NoError(t, cc.SetCredential(ctx, "r1.1", "c-after", credTestToken, 0))

	// A cancelled caller.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	err = cc.SetCredential(cancelled, "r1.1", "c-cancelled", credTestToken, 0)
	require.ErrorIs(t, err, context.Canceled)
	noToken(err)

	// A closed connection.
	require.NoError(t, conn.Close())
	err = cc.SetCredential(ctx, "r1.1", "c-closed", credTestToken, 0)
	noToken(err)
}

func TestSetCredentialUnsupportedRunner(t *testing.T) {
	// The hello of a runner from before the credential channel: no caps.
	const hello = `{"k":"hello","thread":"t_cred","state":"running","proc":"r1.1","logId":"l1","procSeq":1}`
	conn, received := attachCredConn(t, hello, 2*time.Second, func(f runner.HubFrame) string {
		return `{"k":"err","msg":"unknown hub frame: cred"}`
	})
	require.Empty(t, conn.Hello().Caps)
	require.False(t, runner.HasCap(conn.Hello(), runner.CapCred))
	cc, ok := conn.(runner.CredentialConn)
	require.True(t, ok)

	err := cc.SetCredential(context.Background(), "r1.1", "c-1", credTestToken, 0)
	require.ErrorIs(t, err, runner.ErrCredUnsupported)
	require.NotContains(t, err.Error(), credTestToken)
	// Clearing is unsupported too, and nothing was sent either time.
	require.ErrorIs(t, cc.SetCredential(context.Background(), "r1.1", "c-2", "", 0), runner.ErrCredUnsupported)
	// Give anything that was wrongly sent the time to arrive.
	time.Sleep(200 * time.Millisecond)
	require.Empty(t, received())
}

func TestCredTokenValid(t *testing.T) {
	for _, ok := range []string{"a", "eyJhbGciOi.J9-_~+/=", "é", `q"u\o`, strings.Repeat("x", runner.MaxCredTokenBytes)} {
		require.True(t, runner.CredTokenValid([]byte(ok)), "%q", ok)
	}
	for _, bad := range []string{"", " ", "a b", "a\tb", "a\nb", "a\rb", "a\x00b", "a\x7fb", "a\u0085b", "a b", "a b", "a b", "a　b", "\xff", "a\xc3", strings.Repeat("x", runner.MaxCredTokenBytes+1)} {
		require.False(t, runner.CredTokenValid([]byte(bad)), "%q", bad)
	}
}
