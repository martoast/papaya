package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/runner"
)

// credMarker is in every token these tests hand over, so one search of the
// state directory proves none of them reached a file.
const credMarker = "ZZ-papaya-cred-marker-ZZ"

// credAsk sends req on a fresh connection to the credential socket and
// returns everything the server sent before it closed.
func credAsk(t *testing.T, sock, req string) string {
	t.Helper()
	conn, err := net.DialTimeout("unix", sock, 2*time.Second)
	require.NoError(t, err)
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = conn.Write([]byte(req)) // the server may already have closed
	return string(readToClose(t, conn))
}

// readToClose reads until the server closes. A close that left bytes of
// ours unread reaches us as a reset, not an end of file: both are "closed".
func readToClose(t *testing.T, r io.Reader) []byte {
	t.Helper()
	out, err := io.ReadAll(r)
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatalf("the server did not close the connection: %v", err)
	}
	return out
}

// shortThreadDir is a private thread directory with a path short enough
// that a socket fits under it on every platform.
func shortThreadDir(t *testing.T) (parent, threadDir string) {
	t.Helper()
	parent = shortDir(t)
	threadDir = filepath.Join(parent, "t")
	require.NoError(t, os.Mkdir(threadDir, 0o700))
	return parent, threadDir
}

func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "pc-")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(d) })
	require.NoError(t, os.Chmod(d, 0o700))
	return d
}

type credAnswer struct {
	Token     *string `json:"token"`
	ExpiresAt int64   `json:"expiresAt"`
	Error     string  `json:"error"`
}

func credRequest(t *testing.T, sock string) credAnswer {
	t.Helper()
	out := credAsk(t, sock, `{"v":1}`+"\n")
	require.True(t, strings.HasSuffix(out, "\n"), "answer must be one line: %q", out)
	require.Equal(t, 1, strings.Count(out, "\n"), "answer must be one line: %q", out)
	var a credAnswer
	require.NoError(t, json.Unmarshal([]byte(out), &a))
	return a
}

type credDaemon struct {
	t     *testing.T
	m     Meta
	done  chan error
	c     net.Conn
	r     *bufio.Reader
	hello runner.RunnerFrame
	arg   string // the agent's first argument, as the agent saw it
}

// startCredDaemon starts a daemon whose fake agent reports its first
// argument (the credential socket placeholder) and then reads stdin, and
// attaches to it as writer generation gen.
func startCredDaemon(t *testing.T, parent, dir, thread string, credSocket bool, gen int64) *credDaemon {
	t.Helper()
	ready := make(chan Meta, 1)
	done := make(chan error, 1)
	go func() {
		done <- runDaemon(daemonConfig{
			threadDir:       dir,
			ancestorStopDir: parent,
			spec: runner.Spec{
				Thread:     thread,
				Agent:      "fake",
				Argv:       []string{"/bin/sh", "-c", `printf '{"arg":"%s"}\n' "$1"; while IFS= read -r l; do :; done`, "sh", runner.CredSocketPlaceholder},
				Cwd:        dir,
				CredSocket: credSocket,
			},
			intWait:        300 * time.Millisecond,
			termWait:       300 * time.Millisecond,
			credReqTimeout: 700 * time.Millisecond,
			readyNotify:    func(m Meta) { ready <- m },
		})
	}()
	var m Meta
	select {
	case m = <-ready:
	case err := <-done:
		t.Fatalf("daemon did not start: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("daemon did not become ready")
	}

	d := &credDaemon{t: t, m: m, done: done}
	d.c, d.r, d.hello = credAttach(t, dir, gen)
	// The agent's line may be in the replay or arrive live after it.
	synced := false
	for !synced || d.arg == "" {
		f := readFrame(t, d.r)
		switch {
		case f.Kind == "synced":
			synced = true
		case f.Kind == "line" && f.Src == runner.SrcAgent && f.Proc == m.Proc:
			var l struct {
				Arg string `json:"arg"`
			}
			require.NoError(t, json.Unmarshal(f.Line, &l))
			d.arg = l.Arg
		}
	}
	return d
}

func credAttach(t *testing.T, dir string, gen int64) (net.Conn, *bufio.Reader, runner.RunnerFrame) {
	t.Helper()
	c := dialRunnerSock(t, dir)
	r := bufio.NewReader(c)
	require.NoError(t, writeFrame(c, sockHello{Kind: "attach", Gen: gen, After: 0}))
	hello := readFrame(t, r)
	require.Equal(t, "hello", hello.Kind)
	return c, r, hello
}

// credReply reads frames until the ack or err that names id.
func credReply(t *testing.T, r *bufio.Reader, id string) runner.RunnerFrame {
	t.Helper()
	for {
		f := readFrame(t, r)
		if (f.Kind == "ack" || f.Kind == "err") && f.ID == id {
			return f
		}
	}
}

func credFrame(proc, id, token string, expiresAt int64) runner.HubFrame {
	payload, _ := json.Marshal(runner.CredPayload{Token: token, ExpiresAt: expiresAt})
	return runner.HubFrame{Kind: "cred", Proc: proc, ID: id, Payload: payload}
}

func (d *credDaemon) send(id, token string, expiresAt int64) runner.RunnerFrame {
	d.t.Helper()
	require.NoError(d.t, writeFrame(d.c, credFrame(d.m.Proc, id, token, expiresAt)))
	return credReply(d.t, d.r, id)
}

func (d *credDaemon) stop() {
	d.t.Helper()
	require.NoError(d.t, writeFrame(d.c, runner.HubFrame{Kind: "stop", ID: "stop-now", Proc: d.m.Proc, Force: true}))
	select {
	case err := <-d.done:
		require.NoError(d.t, err)
	case <-time.After(15 * time.Second):
		d.t.Fatal("daemon did not stop")
	}
}

// requireNoMarker reads every file under root and fails if one holds the
// marker that every test token carries.
func requireNoMarker(t *testing.T, root string) {
	t.Helper()
	files := 0
	require.NoError(t, filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !e.Type().IsRegular() {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files++
		require.False(t, bytes.Contains(raw, []byte(credMarker)), "%s holds a token", p)
		require.False(t, bytes.Contains(raw, []byte(`"cred"`)), "%s holds a cred frame", p)
		return nil
	}))
	require.Greater(t, files, 2, "the state directory should hold the log and the meta file")
}

func TestCredChannelScenario(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	parent, dir := shortThreadDir(t)
	d := startCredDaemon(t, parent, dir, "t_cred", true, 1)

	require.Equal(t, []string{runner.CapMCP, runner.CapCred}, d.hello.Caps)

	// The socket: random name, mode 0600, alone in a fresh 0700 directory
	// under the thread's state directory, short enough for sockaddr_un.
	sock := d.arg
	require.NotEqual(t, runner.CredSocketPlaceholder, sock)
	require.True(t, filepath.IsAbs(sock))
	require.LessOrEqual(t, len(sock), credSunPathMax)
	sockDir := filepath.Dir(sock)
	require.Equal(t, dir, filepath.Dir(sockDir))
	require.True(t, strings.HasPrefix(filepath.Base(sockDir), credThreadPrefix))
	di, err := os.Lstat(sockDir)
	require.NoError(t, err)
	require.True(t, di.IsDir())
	require.Equal(t, fs.FileMode(0o700), di.Mode().Perm())
	si, err := os.Lstat(sock)
	require.NoError(t, err)
	require.NotZero(t, si.Mode()&fs.ModeSocket)
	require.Equal(t, fs.FileMode(0o600), si.Mode().Perm())
	entries, err := os.ReadDir(sockDir)
	require.NoError(t, err)
	require.Len(t, entries, 1)

	// Nothing held yet.
	a := credRequest(t, sock)
	require.Equal(t, "no_credential", a.Error)
	require.Nil(t, a.Token)

	// Wrong process: refused with the stale-process error, nothing held.
	require.NoError(t, writeFrame(d.c, credFrame("other.1", "c-stale", "stale-"+credMarker, 0)))
	f := credReply(t, d.r, "c-stale")
	require.Equal(t, "err", f.Kind)
	require.Equal(t, d.m.Proc, f.Proc)
	require.Contains(t, f.Msg, runner.ErrStaleProcess.Error())
	require.NotContains(t, f.Msg, credMarker)
	require.Equal(t, "no_credential", credRequest(t, sock).Error)

	// A second attach of the same generation is not the writer: refused.
	c2, r2, _ := credAttach(t, dir, 1)
	for readFrame(t, r2).Kind != "synced" {
	}
	require.NoError(t, writeFrame(c2, credFrame(d.m.Proc, "c-ro", "reader-"+credMarker, 0)))
	f = credReply(t, r2, "c-ro")
	require.Equal(t, "err", f.Kind)
	require.Contains(t, f.Msg, runner.ErrReadOnly.Error())
	require.NotContains(t, f.Msg, credMarker)
	require.Equal(t, "no_credential", credRequest(t, sock).Error)
	c2.Close()

	// The writer, for the running process: taken and served.
	token := "tok-" + credMarker + `-A.b_c/+=`
	f = d.send("c-1", token, 0)
	require.Equal(t, "ack", f.Kind, f.Msg)
	require.Equal(t, d.m.Proc, f.Proc)
	a = credRequest(t, sock)
	require.Empty(t, a.Error)
	require.NotNil(t, a.Token)
	require.Equal(t, token, *a.Token)
	require.EqualValues(t, 0, a.ExpiresAt)

	// The exact bytes of the answer.
	require.Equal(t, `{"token":"`+token+`","expiresAt":0}`+"\n", credAsk(t, sock, `{"v":1}`+"\n"))

	// Tokens the channel does not carry are refused and change nothing.
	for i, bad := range []string{
		"has space-" + credMarker,
		"has\ttab-" + credMarker,
		"has\nnewline-" + credMarker,
		"has\x00nul-" + credMarker,
		"has nbsp-" + credMarker,
		"has ls-" + credMarker,
		credMarker + strings.Repeat("x", runner.MaxCredTokenBytes),
	} {
		id := "c-bad-" + string(rune('a'+i))
		f = d.send(id, bad, 0)
		require.Equal(t, "err", f.Kind, "token %d", i)
		require.Contains(t, f.Msg, runner.ErrCredRefused.Error())
		require.NotContains(t, f.Msg, credMarker)
	}
	// A payload that is not a credential, a negative expiry, no payload.
	for id, payload := range map[string]string{
		"c-bad-type": `{"token":42}`,
		"c-bad-null": `{"token":null}`,
		"c-bad-exp":  `{"token":"neg-` + credMarker + `","expiresAt":-1}`,
		"c-bad-arr":  `["` + credMarker + `"]`,
	} {
		require.NoError(t, writeFrame(d.c, runner.HubFrame{Kind: "cred", Proc: d.m.Proc, ID: id, Payload: json.RawMessage(payload)}))
		f = credReply(t, d.r, id)
		require.Equal(t, "err", f.Kind, id)
		require.Contains(t, f.Msg, runner.ErrCredRefused.Error())
		require.NotContains(t, f.Msg, credMarker)
	}
	require.NoError(t, writeFrame(d.c, runner.HubFrame{Kind: "cred", Proc: d.m.Proc, ID: "c-bad-none"}))
	require.Equal(t, "err", credReply(t, d.r, "c-bad-none").Kind)
	// A damaged frame is refused without quoting it.
	_, err = d.c.Write([]byte(`{"k":"cred","id":"c-torn","payload":{"token":"torn-` + credMarker + "\n"))
	require.NoError(t, err)
	for {
		f = readFrame(t, d.r)
		if f.Kind == "err" {
			break
		}
	}
	require.Equal(t, "invalid hub frame", f.Msg)
	a = credRequest(t, sock)
	require.NotNil(t, a.Token)
	require.Equal(t, token, *a.Token, "a refused frame must leave the held credential alone")

	// The longest token, and one that needs escaping in the answer.
	long := credMarker + strings.Repeat("y", runner.MaxCredTokenBytes-len(credMarker))
	require.Equal(t, "ack", d.send("c-long", long, 0).Kind)
	a = credRequest(t, sock)
	require.NotNil(t, a.Token)
	require.Equal(t, long, *a.Token)
	quoted := `q"u\o<t>&é-` + credMarker
	require.Equal(t, "ack", d.send("c-quoted", quoted, 0).Kind)
	a = credRequest(t, sock)
	require.NotNil(t, a.Token)
	require.Equal(t, quoted, *a.Token)

	// One request per connection: a second one is not answered.
	func() {
		conn, err := net.DialTimeout("unix", sock, 2*time.Second)
		require.NoError(t, err)
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		br := bufio.NewReader(conn)
		_, err = conn.Write([]byte(`{"v":1}` + "\n"))
		require.NoError(t, err)
		first, err := br.ReadString('\n')
		require.NoError(t, err)
		require.Contains(t, first, credMarker)
		_, _ = conn.Write([]byte(`{"v":1}` + "\n"))
		rest := readToClose(t, br)
		require.Empty(t, rest, "a second request on one connection must not be answered")
	}()
	// Two requests sent at once get one answer.
	require.Equal(t, 1, strings.Count(credAsk(t, sock, `{"v":1}`+"\n"+`{"v":1}`+"\n"), credMarker))

	// A wrong, an oversized or an unfinished first line gets no token.
	for name, req := range map[string]string{
		"other version": `{"v":2}` + "\n",
		"spaces":        `{"v": 1}` + "\n",
		"crlf":          `{"v":1}` + "\r\n",
		"empty line":    "\n",
		"extra key":     `{"v":1,"x":1}` + "\n",
		"oversized":     `{"v":1,"pad":"` + strings.Repeat("p", 400) + `"}` + "\n",
		"oversized raw": strings.Repeat("p", credMaxRequestBytes+1),
		"no newline":    `{"v":1}`,
		"nothing":       "",
	} {
		out := credAsk(t, sock, req)
		require.NotContains(t, out, credMarker, name)
		require.NotContains(t, out, `"token"`, name)
	}
	// A line of exactly the limit is read whole (and is still not the request).
	require.Equal(t, `{"error":"bad_request"}`+"\n", credAsk(t, sock, strings.Repeat("p", credMaxRequestBytes)+"\n"))

	// Expiry: served while more than five seconds remain, "expired" after.
	now := time.Now().UnixMilli()
	require.Equal(t, "ack", d.send("c-exp-far", token, now+60_000).Kind)
	a = credRequest(t, sock)
	require.NotNil(t, a.Token)
	require.EqualValues(t, now+60_000, a.ExpiresAt)
	require.Equal(t, "ack", d.send("c-exp-near", token, now+3_000).Kind)
	a = credRequest(t, sock)
	require.Equal(t, "expired", a.Error)
	require.Nil(t, a.Token)
	require.Equal(t, "expired", credRequest(t, sock).Error)
	require.Equal(t, "ack", d.send("c-exp-past", token, now-1_000).Kind)
	require.Equal(t, "expired", credRequest(t, sock).Error)

	// A fresh one replaces it; an empty token clears it.
	require.Equal(t, "ack", d.send("c-2", token, 0).Kind)
	require.NotNil(t, credRequest(t, sock).Token)
	f = d.send("c-clear", "", 0)
	require.Equal(t, "ack", f.Kind, f.Msg)
	a = credRequest(t, sock)
	require.Equal(t, "no_credential", a.Error)
	require.Nil(t, a.Token)

	// A newer generation takes the thread over: the old writer's credential
	// frames are refused, the new writer's are taken.
	c3, r3, _ := credAttach(t, dir, 2)
	for readFrame(t, r3).Kind != "synced" {
	}
	f = d.send("c-old-gen", "old-"+credMarker, 0)
	require.Equal(t, "err", f.Kind)
	require.Contains(t, f.Msg, runner.ErrReadOnly.Error())
	require.Equal(t, "no_credential", credRequest(t, sock).Error)
	require.NoError(t, writeFrame(c3, credFrame(d.m.Proc, "c-3", token, 0)))
	require.Equal(t, "ack", credReply(t, r3, "c-3").Kind)
	require.NotNil(t, credRequest(t, sock).Token)

	// An ordinary write, so the log holds hub lines too.
	require.NoError(t, writeFrame(c3, runner.HubFrame{Kind: "write", Proc: d.m.Proc, ID: "w-1", Line: json.RawMessage(`{"hello":1}`)}))
	require.Equal(t, "ack", credReply(t, r3, "w-1").Kind)

	// The process ends: the socket and its directory go, and nothing of any
	// token is in the thread's files.
	require.NoError(t, writeFrame(c3, runner.HubFrame{Kind: "stop", ID: "stop-now", Proc: d.m.Proc, Force: true}))
	select {
	case err := <-d.done:
		require.NoError(t, err)
	case <-time.After(15 * time.Second):
		t.Fatal("daemon did not stop")
	}
	_, err = os.Lstat(sock)
	require.ErrorIs(t, err, fs.ErrNotExist)
	_, err = os.Lstat(sockDir)
	require.ErrorIs(t, err, fs.ErrNotExist)
	_, err = net.DialTimeout("unix", sock, time.Second)
	require.Error(t, err)
	requireNoMarker(t, parent)
	meta, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	require.NoError(t, err)
	require.NotContains(t, string(meta), filepath.Base(sock), "the meta file does not name the socket")

	// A new process: a new socket path, and no credential.
	d2 := startCredDaemon(t, parent, dir, "t_cred", true, 3)
	require.NotEqual(t, d.m.Proc, d2.m.Proc)
	require.NotEqual(t, sock, d2.arg)
	require.NotEqual(t, sockDir, filepath.Dir(d2.arg))
	a = credRequest(t, d2.arg)
	require.Equal(t, "no_credential", a.Error)
	require.Nil(t, a.Token)
	// A credential addressed to the process that ended is refused.
	require.NoError(t, writeFrame(d2.c, credFrame(d.m.Proc, "c-prev", "prev-"+credMarker, 0)))
	f = credReply(t, d2.r, "c-prev")
	require.Equal(t, "err", f.Kind)
	require.Contains(t, f.Msg, runner.ErrStaleProcess.Error())
	d2.stop()
	requireNoMarker(t, parent)
}

func TestCredNoSocketWithoutSpecAndLeftoversRemoved(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	parent, dir := shortThreadDir(t)

	// What a killed runner leaves: its socket directory.
	leftover := filepath.Join(dir, credThreadPrefix+"0123abcd")
	require.NoError(t, os.Mkdir(leftover, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(leftover, "00112233aabbccdd"), nil, 0o600))
	// Not ours to touch: another name.
	keep := filepath.Join(dir, "c.keep")
	require.NoError(t, os.Mkdir(keep, 0o700))

	d := startCredDaemon(t, parent, dir, "t_nocred", false, 1)
	_, err := os.Lstat(leftover)
	require.ErrorIs(t, err, fs.ErrNotExist, "a dead runner's socket directory is removed at the next start")
	_, err = os.Lstat(keep)
	require.NoError(t, err)

	// Without CredSocket nothing is substituted and no socket is made.
	require.Equal(t, runner.CredSocketPlaceholder, d.arg)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		require.False(t, strings.HasPrefix(e.Name(), credThreadPrefix) && e.Name() != "c.keep", "unexpected %s", e.Name())
	}
	// The runner still says it can; a credential for a process that has no
	// socket is refused, not held.
	require.Equal(t, []string{runner.CapMCP, runner.CapCred}, d.hello.Caps)
	f := d.send("c-1", "nosock-"+credMarker, 0)
	require.Equal(t, "err", f.Kind)
	require.Contains(t, f.Msg, runner.ErrCredRefused.Error())
	require.NotContains(t, f.Msg, credMarker)
	d.stop()
	requireNoMarker(t, parent)
}

func TestCredStoreDropsOnClose(t *testing.T) {
	s := &credStore{}
	tok := []byte("abc-" + credMarker)
	require.True(t, s.set(tok, 0))
	require.Contains(t, string(s.answer(0)), credMarker)

	// Replaced: the old bytes are wiped.
	tok2 := []byte("def-" + credMarker)
	require.True(t, s.set(tok2, 0))
	require.Equal(t, make([]byte, len(tok)), tok)

	// Closed (the process exited): wiped, and nothing is taken any more.
	s.close()
	require.Equal(t, make([]byte, len(tok2)), tok2)
	require.Equal(t, `{"error":"no_credential"}`+"\n", string(s.answer(0)))
	tok3 := []byte("ghi-" + credMarker)
	require.False(t, s.set(tok3, 0))
	require.Equal(t, make([]byte, len(tok3)), tok3)
	require.False(t, s.clear())
	require.Equal(t, `{"error":"no_credential"}`+"\n", string(s.answer(0)))

	// Expiry drops the bytes too.
	s = &credStore{}
	tok4 := []byte("jkl-" + credMarker)
	require.True(t, s.set(tok4, 10_000))
	require.Contains(t, string(s.answer(4_999)), credMarker)
	require.Equal(t, `{"error":"expired"}`+"\n", string(s.answer(5_000)))
	require.Equal(t, make([]byte, len(tok4)), tok4)
	require.Equal(t, `{"error":"expired"}`+"\n", string(s.answer(0)))
}

func newTestCredServer(t *testing.T, reqTimeout time.Duration) *credServer {
	t.Helper()
	t.Setenv("XDG_RUNTIME_DIR", "")
	_, dir := shortThreadDir(t)
	srv, err := startCredServer(dir, realClock{}, reqTimeout)
	require.NoError(t, err)
	t.Cleanup(srv.close)
	return srv
}

func TestCredServerPeerLimitAndTimeout(t *testing.T) {
	srv := newTestCredServer(t, 3*time.Second)
	require.True(t, srv.store.set([]byte("tok-"+credMarker), 0))

	// A peer of another uid gets nothing at all.
	srv.uid.Add(1)
	require.Empty(t, credAsk(t, srv.path, `{"v":1}`+"\n"))
	srv.uid.Add(-1)
	require.Contains(t, credAsk(t, srv.path, `{"v":1}`+"\n"), credMarker)

	// Eight connections may be open; the ninth is closed unanswered.
	var held []net.Conn
	defer func() {
		for _, c := range held {
			c.Close()
		}
	}()
	for i := 0; i < credMaxConns; i++ {
		c, err := net.DialTimeout("unix", srv.path, 2*time.Second)
		require.NoError(t, err)
		held = append(held, c)
	}
	start := time.Now()
	require.Empty(t, credAsk(t, srv.path, `{"v":1}`+"\n"))
	require.Less(t, time.Since(start), 2*time.Second, "the ninth connection is refused at once, not after the request timeout")
	// One of the eight still gets its answer.
	_, werr := held[0].Write([]byte(`{"v":1}` + "\n"))
	require.NoError(t, werr)
	_ = held[0].SetReadDeadline(time.Now().Add(5 * time.Second))
	line, rerr := bufio.NewReader(held[0]).ReadString('\n')
	require.NoError(t, rerr)
	require.Contains(t, line, credMarker)

	// A client that says nothing is dropped after the request timeout.
	_ = held[1].SetReadDeadline(time.Now().Add(10 * time.Second))
	start = time.Now()
	rest := readToClose(t, held[1])
	require.Empty(t, rest)
	require.Less(t, time.Since(start), 8*time.Second)

	// Closed: the socket and the directory are gone and the token wiped.
	srv.close()
	_, err := os.Lstat(srv.dir)
	require.ErrorIs(t, err, fs.ErrNotExist)
	require.Equal(t, `{"error":"no_credential"}`+"\n", string(srv.store.answer(0)))
}

func runToken(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, errOut bytes.Buffer
	err = runCLI(append([]string{"token"}, args...), strings.NewReader(""), &out, &errOut)
	return out.String(), errOut.String(), err
}

func TestTokenSubcommand(t *testing.T) {
	srv := newTestCredServer(t, time.Second)

	// No credential: fails, nothing on stdout, no token in the reason.
	out, errOut, err := runToken(t, srv.path)
	require.Error(t, err)
	require.Empty(t, out)
	require.Empty(t, errOut)
	require.Contains(t, err.Error(), "no credential")
	require.NotContains(t, err.Error(), "\n")

	token := `tok-"q\-` + credMarker
	require.True(t, srv.store.set([]byte(token), 0))

	// Exactly the token and a newline.
	out, errOut, err = runToken(t, srv.path)
	require.NoError(t, err)
	require.Equal(t, token+"\n", out)
	require.Empty(t, errOut)

	requireRefused := func(why string, args ...string) {
		t.Helper()
		out, errOut, err := runToken(t, args...)
		require.Error(t, err, why)
		require.Empty(t, out, why)
		require.Empty(t, errOut, why)
		require.NotContains(t, err.Error(), credMarker, why)
		require.NotContains(t, err.Error(), "\n", why)
	}

	// A socket reached through a symlink is refused, and so is a directory
	// that is a symlink.
	other := shortDir(t)
	link := filepath.Join(other, "sock")
	require.NoError(t, os.Symlink(srv.path, link))
	requireRefused("symlink to the socket", link)
	_, _, err = runToken(t, link)
	require.Contains(t, err.Error(), "symbolic link")
	dirLink := filepath.Join(other, "dirlink")
	require.NoError(t, os.Symlink(srv.dir, dirLink))
	requireRefused("symlinked directory", filepath.Join(dirLink, filepath.Base(srv.path)))

	// Not a socket, missing, relative, wrong usage.
	plain := filepath.Join(other, "plain")
	require.NoError(t, os.WriteFile(plain, []byte("x"), 0o600))
	requireRefused("regular file", plain)
	requireRefused("missing", filepath.Join(other, "none"))
	requireRefused("relative", "sock")
	requireRefused("no argument")
	requireRefused("two arguments", srv.path, srv.path)

	// A directory others can enter is refused.
	for _, mode := range []fs.FileMode{0o755, 0o750, 0o710, 0o701} {
		require.NoError(t, os.Chmod(srv.dir, mode))
		requireRefused("directory mode "+mode.String(), srv.path)
		_, _, err = runToken(t, srv.path)
		require.Contains(t, err.Error(), "0700")
	}
	require.NoError(t, os.Chmod(srv.dir, 0o700))
	out, _, err = runToken(t, srv.path)
	require.NoError(t, err)
	require.Equal(t, token+"\n", out)

	// Expired.
	require.True(t, srv.store.set([]byte(token), time.Now().UnixMilli()+1000))
	requireRefused("expired", srv.path)
	_, _, err = runToken(t, srv.path)
	require.Contains(t, err.Error(), "expired")

	// The runner is gone.
	require.True(t, srv.store.set([]byte(token), 0))
	path := srv.path
	srv.close()
	requireRefused("server closed", path)
}

// A server that is not the runner cannot make `token` print something that
// is not a token.
func TestTokenSubcommandRejectsBadAnswers(t *testing.T) {
	dir := shortDir(t)
	for i, answer := range []string{
		`{"token":"two words ` + credMarker + `","expiresAt":0}` + "\n",
		`{"token":"line\nbreak` + credMarker + `","expiresAt":0}` + "\n",
		`{"token":"","expiresAt":0}` + "\n",
		`{"token":7}` + "\n",
		`{"error":"` + credMarker + `"}` + "\n",
		`{"token":"` + credMarker + `","error":"nope"}` + "\n",
		`not json ` + credMarker + "\n",
		`{"token":"no-newline-` + credMarker + `"}`,
		"",
	} {
		sock := filepath.Join(dir, "s"+string(rune('a'+i)))
		ln, err := net.Listen("unix", sock)
		require.NoError(t, err)
		go func() {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = bufio.NewReader(c).ReadString('\n')
			_, _ = c.Write([]byte(answer))
			c.Close()
		}()
		out, errOut, err := runToken(t, sock)
		ln.Close()
		require.Error(t, err, answer)
		require.Empty(t, out, answer)
		require.Empty(t, errOut, answer)
		require.NotContains(t, err.Error(), credMarker, answer)
	}
}

func TestCredArgvSubstitution(t *testing.T) {
	const codexArg = `model_providers.x={auth={command="{{papaya:runner}}",args=["token","{{papaya:cred-socket}}"]}}`

	// Ordinary paths.
	got, err := substituteCredArgv([]string{
		"codex", "-c", codexArg, runner.CredSocketPlaceholder, runner.RunnerPlaceholder, "--plain",
	}, "/run/user/1000/papaya/ab-cd/0011", "/home/u/.local/bin/papaya-runner")
	require.NoError(t, err)
	require.Equal(t, []string{
		"codex", "-c",
		`model_providers.x={auth={command="/home/u/.local/bin/papaya-runner",args=["token","/run/user/1000/papaya/ab-cd/0011"]}}`,
		"/run/user/1000/papaya/ab-cd/0011",
		"/home/u/.local/bin/papaya-runner",
		"--plain",
	}, got)

	// A path with a quote, a backslash, a tab and a placeholder look-alike:
	// escaped inside the larger argument, as it is when it is the whole one.
	sock := `/tmp/we"ird\dir` + "\t" + `<é>/{{papaya:runner}}/s`
	exe := `/opt/pa"pa\ya/runner`
	got, err = substituteCredArgv([]string{"{{papaya:runner}}", "-c", codexArg, runner.CredSocketPlaceholder, runner.RunnerPlaceholder}, sock, exe)
	require.NoError(t, err)
	require.Equal(t, "{{papaya:runner}}", got[0], "the executable itself is not rewritten")
	require.Equal(t,
		`model_providers.x={auth={command="/opt/pa\"pa\\ya/runner",args=["token","/tmp/we\"ird\\dir\t<é>/{{papaya:runner}}/s"]}}`,
		got[2])
	require.Equal(t, sock, got[3])
	require.Equal(t, exe, got[4])

	// What was inserted reads back, as a JSON string, as the path itself.
	i := strings.Index(got[2], `args=["token",`) + len(`args=["token",`)
	var back string
	require.NoError(t, json.Unmarshal([]byte(got[2][i:len(got[2])-3]), &back))
	require.Equal(t, sock, back)
	j := strings.Index(got[2], `command=`) + len(`command=`)
	require.NoError(t, json.Unmarshal([]byte(got[2][j:strings.Index(got[2], `,args=`)]), &back))
	require.Equal(t, exe, back)

	// A path that is not UTF-8 cannot be put in a string: refused.
	_, err = substituteCredArgv([]string{"codex", codexArg}, "/tmp/\xff/s", exe)
	require.Error(t, err)

	// The runner's own path is absolute and has no symlink in it.
	self, err := runnerExecutable()
	require.NoError(t, err)
	require.True(t, filepath.IsAbs(self))
	resolved, err := filepath.EvalSymlinks(self)
	require.NoError(t, err)
	require.Equal(t, resolved, self)
}

func TestCredSocketDirectoryChoice(t *testing.T) {
	_, threadDir := shortThreadDir(t)
	uidDir := func(root string) string {
		resolved, err := filepath.EvalSymlinks(root)
		require.NoError(t, err)
		return filepath.Join(resolved, "papaya-"+strconv.Itoa(os.Geteuid()))
	}
	listen := func(threadDir string) (string, string) {
		t.Helper()
		dir, path, ln, err := listenCredSocket(threadDir)
		require.NoError(t, err)
		t.Cleanup(func() { ln.Close() })
		require.Equal(t, dir, filepath.Dir(path))
		require.LessOrEqual(t, len(path), credSunPathMax)
		di, err := os.Lstat(dir)
		require.NoError(t, err)
		require.Equal(t, fs.FileMode(0o700), di.Mode().Perm())
		si, err := os.Lstat(path)
		require.NoError(t, err)
		require.Equal(t, fs.FileMode(0o600), si.Mode().Perm())
		require.NotZero(t, si.Mode()&fs.ModeSocket)
		return dir, path
	}

	// A temporary folder that must not be used unless nothing else fits.
	tmpRoot := shortDir(t)
	require.NoError(t, os.Chmod(tmpRoot, 0o777|fs.ModeSticky))
	oldRoot := credTmpRoot
	credTmpRoot = tmpRoot
	t.Cleanup(func() { credTmpRoot = oldRoot })

	// A state directory too deep for a socket path in itself.
	deepOf := func(base string) string {
		t.Helper()
		deep := base
		for len(deep) < credSunPathMax {
			deep = filepath.Join(deep, strings.Repeat("d", 40))
			require.NoError(t, os.Mkdir(deep, 0o700))
		}
		return deep
	}

	// 1. The thread's own state directory comes first, even with a private
	// XDG_RUNTIME_DIR: it lives as long as the thread, /run/user may not.
	xdg := shortDir(t)
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	dir, _ := listen(threadDir)
	require.Equal(t, threadDir, filepath.Dir(dir))
	require.True(t, strings.HasPrefix(filepath.Base(dir), credThreadPrefix))
	_, err := os.Lstat(filepath.Join(xdg, "papaya"))
	require.ErrorIs(t, err, fs.ErrNotExist, "XDG_RUNTIME_DIR is not touched while the thread directory fits")
	// A second one for the same thread is another directory.
	dir2, _ := listen(threadDir)
	require.NotEqual(t, dir, dir2)
	removeCredLeftovers(threadDir)
	for _, d := range []string{dir, dir2} {
		_, err = os.Lstat(d)
		require.ErrorIs(t, err, fs.ErrNotExist)
	}
	entries, err := os.ReadDir(threadDir)
	require.NoError(t, err)
	require.Empty(t, entries)

	// 2. A state directory too deep: a private XDG_RUNTIME_DIR is next.
	deep := deepOf(threadDir)
	dir, _ = listen(deep)
	require.Equal(t, filepath.Join(xdg, "papaya"), filepath.Dir(dir))
	require.True(t, strings.HasPrefix(filepath.Base(dir), credThreadKey(deep)+"-"))
	bi, err := os.Lstat(filepath.Join(xdg, "papaya"))
	require.NoError(t, err)
	require.Equal(t, fs.FileMode(0o700), bi.Mode().Perm())
	// Another deep thread's directory in the same base.
	_, otherThread := shortThreadDir(t)
	otherDeep := deepOf(otherThread)
	otherDir, _ := listen(otherDeep)
	require.Equal(t, filepath.Join(xdg, "papaya"), filepath.Dir(otherDir))
	// Leftovers of this thread are removed, the other thread's are not.
	removeCredLeftovers(deep)
	_, err = os.Lstat(dir)
	require.ErrorIs(t, err, fs.ErrNotExist)
	_, err = os.Lstat(otherDir)
	require.NoError(t, err)
	removeCredLeftovers(otherDeep)

	// 3. Too deep, and an XDG_RUNTIME_DIR others can enter, a relative one,
	// one that is a symlink, a "papaya" in it that is not private, a missing
	// or no XDG_RUNTIME_DIR: the short directory under the temporary folder,
	// private to this account.
	open := shortDir(t)
	require.NoError(t, os.Chmod(open, 0o750))
	linked := filepath.Join(shortDir(t), "l")
	require.NoError(t, os.Symlink(xdg, linked))
	loose := shortDir(t)
	require.NoError(t, os.Mkdir(filepath.Join(loose, "papaya"), 0o700))
	require.NoError(t, os.Chmod(filepath.Join(loose, "papaya"), 0o755))
	_, err = os.Lstat(uidDir(tmpRoot))
	require.ErrorIs(t, err, fs.ErrNotExist, "the temporary folder is not touched while something else fits")
	for _, v := range []string{open, "relative/dir", linked, loose, filepath.Join(xdg, "missing"), ""} {
		t.Setenv("XDG_RUNTIME_DIR", v)
		dir, _ := listen(deep)
		require.Equal(t, uidDir(tmpRoot), filepath.Dir(dir), "XDG_RUNTIME_DIR=%q", v)
		require.True(t, strings.HasPrefix(filepath.Base(dir), credThreadKey(deep)+"-"))
		removeCredLeftovers(deep)
		_, err = os.Lstat(dir)
		require.ErrorIs(t, err, fs.ErrNotExist)
	}

	// A temporary folder anyone can rename things in (writable, not sticky),
	// or a papaya-<uid> in it that is not private, is never used.
	require.NoError(t, os.Chmod(tmpRoot, 0o777))
	_, _, _, err = listenCredSocket(deep)
	require.Error(t, err)
	require.NoError(t, os.Chmod(tmpRoot, 0o777|fs.ModeSticky))
	require.NoError(t, os.Chmod(uidDir(tmpRoot), 0o755))
	_, _, _, err = listenCredSocket(deep)
	require.Error(t, err)
	require.NoError(t, os.Remove(uidDir(tmpRoot)))
	require.NoError(t, os.Symlink(xdg, uidDir(tmpRoot)))
	_, _, _, err = listenCredSocket(deep)
	require.Error(t, err)
}

func TestCredBytesNeverBecomeAStringWithoutEscapes(t *testing.T) {
	var w credWire
	require.NoError(t, json.Unmarshal([]byte(`{"token":"plain-token","expiresAt":12}`), &w))
	require.Equal(t, "plain-token", string(w.Token))
	require.EqualValues(t, 12, w.ExpiresAt)
	require.NoError(t, json.Unmarshal([]byte(`{"token":"a\"b\\c<d"}`), &w))
	require.Equal(t, `a"b\c<d`, string(w.Token))
	require.Error(t, json.Unmarshal([]byte(`{"token":12}`), &w))
	require.Error(t, json.Unmarshal([]byte(`{"token":null}`), &w))
	require.Error(t, json.Unmarshal([]byte(`{"token":["x"]}`), &w))
}

// TestCredEndToEndWithRealBinary runs the built papaya-runner: `start` with
// a credential socket, the hub's frames through `attach`, and an agent that
// runs `{{papaya:runner}} token {{papaya:cred-socket}}` as Codex would.
func TestCredEndToEndWithRealBinary(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	bin := filepath.Join(t.TempDir(), "papaya-runner")
	build := exec.Command("go", "build", "-o", bin, ".")
	out, err := build.CombinedOutput()
	require.NoError(t, err, "build papaya-runner: %s", string(out))

	stateDir := shortDir(t)
	work := filepath.Join(stateDir, "proj")
	require.NoError(t, os.Mkdir(work, 0o700))
	// On every line of stdin the agent asks for its token and reports the
	// command's stdout, stderr and exit status in files.
	script := `while IFS= read -r l; do "$1" token "$2" >out 2>err; echo "$?" >rc; printf '{"asked":1}\n'; done`
	specBytes, err := json.Marshal(runner.Spec{
		Thread:     "t_e2e",
		Agent:      "fake",
		Argv:       []string{"/bin/sh", "-c", script, "sh", runner.RunnerPlaceholder, runner.CredSocketPlaceholder},
		Cwd:        work,
		CredSocket: true,
	})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	startCmd := exec.CommandContext(ctx, bin, "--state-dir", stateDir, "start", "--thread", "t_e2e", "--spec", "-")
	startCmd.Stdin = bytes.NewReader(specBytes)
	startOut, err := startCmd.CombinedOutput()
	require.NoError(t, err, "start: %s", string(startOut))
	t.Cleanup(func() {
		_ = exec.Command(bin, "--state-dir", stateDir, "stop", "--thread", "t_e2e", "--force").Run()
	})
	var started struct {
		Proc string `json:"proc"`
	}
	require.NoError(t, json.Unmarshal(startOut, &started))

	attach := exec.CommandContext(ctx, bin, "--state-dir", stateDir, "attach", "--thread", "t_e2e", "--gen", "1")
	in, err := attach.StdinPipe()
	require.NoError(t, err)
	stdout, err := attach.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, attach.Start())
	t.Cleanup(func() { in.Close(); _ = attach.Wait() })
	r := bufio.NewReader(stdout)
	hello := readFrame(t, r)
	require.Equal(t, "hello", hello.Kind)
	require.Equal(t, started.Proc, hello.Proc)
	require.Contains(t, hello.Caps, runner.CapCred)

	n := 0
	ask := func() (string, string, string) {
		t.Helper()
		n++
		id := "w-" + strconv.Itoa(n)
		require.NoError(t, writeFrame(in, runner.HubFrame{Kind: "write", Proc: started.Proc, ID: id, Line: json.RawMessage(`{"go":1}`)}))
		for {
			f := readFrame(t, r)
			if f.Kind == "err" {
				t.Fatalf("runner error: %s", f.Msg)
			}
			if f.Kind == "line" && f.Src == runner.SrcAgent && f.Seq > hello.LastSeq && string(f.Line) == `{"asked":1}` {
				break
			}
		}
		read := func(name string) string {
			raw, err := os.ReadFile(filepath.Join(work, name))
			require.NoError(t, err)
			return string(raw)
		}
		return read("out"), read("err"), strings.TrimSpace(read("rc"))
	}

	// No credential: exit 1, nothing on stdout, one line on stderr.
	sout, serr, rc := ask()
	require.Equal(t, "1", rc)
	require.Empty(t, sout)
	require.True(t, strings.HasPrefix(serr, "papaya-runner: token: "), serr)
	require.Equal(t, 1, strings.Count(serr, "\n"), serr)
	require.True(t, strings.HasSuffix(serr, "\n"))

	// The hub's credential, through `attach`: the command prints the token
	// and a newline, nothing else, and exits 0.
	token := "e2e-" + credMarker + ".x_y-z"
	require.NoError(t, writeFrame(in, credFrame(started.Proc, "c-1", token, time.Now().UnixMilli()+3_600_000)))
	f := credReply(t, r, "c-1")
	require.Equal(t, "ack", f.Kind, f.Msg)
	sout, serr, rc = ask()
	require.Equal(t, "0", rc, serr)
	require.Equal(t, token+"\n", sout)
	require.Empty(t, serr)

	// Revoked.
	require.NoError(t, writeFrame(in, credFrame(started.Proc, "c-2", "", 0)))
	require.Equal(t, "ack", credReply(t, r, "c-2").Kind)
	sout, serr, rc = ask()
	require.Equal(t, "1", rc)
	require.Empty(t, sout)
	require.NotContains(t, serr, credMarker)

	// Stop, then nothing of the token is in the runner's state directory.
	// (The agent's own "out" file, which held it, is in the project folder.)
	require.NoError(t, os.Remove(filepath.Join(work, "out")))
	stopOut, err := exec.CommandContext(ctx, bin, "--state-dir", stateDir, "stop", "--thread", "t_e2e", "--force").CombinedOutput()
	require.NoError(t, err, string(stopOut))
	requireNoMarker(t, filepath.Join(stateDir, "threads"))
	left, err := filepath.Glob(filepath.Join(stateDir, "threads", "t_e2e", credThreadPrefix+"*"))
	require.NoError(t, err)
	require.Empty(t, left, "the socket directory is removed when the process ends")
}

func TestAgentHome(t *testing.T) {
	_, threadDir := shortThreadDir(t)
	home, err := agentHome(threadDir)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(threadDir, "agent-home"), home)
	fi, err := os.Lstat(home)
	require.NoError(t, err)
	require.True(t, fi.IsDir())
	require.Equal(t, fs.FileMode(0o700), fi.Mode().Perm())
	// It lives on: the same directory for the thread's next process, with
	// what the agent left in it (its history, for resume).
	require.NoError(t, os.WriteFile(filepath.Join(home, "history"), []byte("x"), 0o600))
	again, err := agentHome(threadDir)
	require.NoError(t, err)
	require.Equal(t, home, again)
	_, err = os.Stat(filepath.Join(again, "history"))
	require.NoError(t, err)

	// Not private, or a symlink someone left there: refused.
	require.NoError(t, os.Chmod(home, 0o755))
	_, err = agentHome(threadDir)
	require.Error(t, err)
	require.NoError(t, os.RemoveAll(home))
	require.NoError(t, os.Symlink(t.TempDir(), home))
	_, err = agentHome(threadDir)
	require.Error(t, err)
}
