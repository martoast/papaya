package main

// The runner's end of the credential channel (docs/chat/19-providers.md
// section 19.13, internal/runner/cred.go).
//
// The hub hands the runner a short-lived access token in a "cred" frame on
// the attached connection. The runner holds at most one, for the agent
// process it runs, in memory only (credStore): it is never written to the
// event log, the meta file, stderr or an error message, it is wiped when
// the process exits, and a restarted runner starts without one.
//
// The agent fetches it with `papaya-runner token <socket>` (token.go) from a
// Unix socket the runner makes for that one process before it starts it
// (credServer). The socket has a random name and mode 0600 and sits alone in
// a fresh directory of mode 0700 owned by the runner's account; the server
// answers only a peer of that same uid. What protects the token is the OS
// account, exactly as for runner.sock: any process of the account can ask.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/martoast/papaya/internal/runner"
)

const (
	credMaxConns          = 8
	credMaxRequestBytes   = 256
	credRequestLine       = `{"v":1}`
	credExpiryMarginMS    = 5000
	defaultCredReqTimeout = 2 * time.Second

	credDirRandBytes  = 4 // 8 hex characters
	credSockRandBytes = 8 // 16 hex characters
	credThreadPrefix  = "c."
)

var (
	// credSunPathMax is the longest socket path used: one less than
	// sockaddr_un's sun_path (108 bytes on Linux, 104 on macOS and the BSDs).
	credSunPathMax = func() int {
		if runtime.GOOS == "linux" {
			return 107
		}
		return 103
	}()

	// credTmpRoot is the shared temporary folder of last resort (see
	// credBases). A variable so tests can point it elsewhere.
	credTmpRoot = "/tmp"

	credLeftoverRe = regexp.MustCompile(`^[0-9a-f]{8}$`)

	// The texts of a refused "cred" frame. They start with
	// runner.ErrCredRefused's text so the hub maps them to it, and never
	// contain anything of the frame.
	errCredNoSocket = errors.New(runner.ErrCredRefused.Error() + ": the agent process was not started with a credential socket")
	errCredPayload  = errors.New(runner.ErrCredRefused.Error() + ": the payload is not a credential")
	errCredToken    = errors.New(runner.ErrCredRefused.Error() + ": the token is too long or has whitespace or control characters")
)

// wipe zeroes b, best effort: copies the runtime or the kernel made are out
// of reach.
func wipe(b []byte) { clear(b) }

// runnerCaps is the hello's capability list. The credential channel is only
// offered where the socket's peer can be checked.
func runnerCaps() []string {
	caps := []string{runner.CapMCP}
	if peerCredSupported {
		caps = append(caps, runner.CapCred)
	}
	return caps
}

// credBytes decodes a JSON string into bytes that can be wiped. A string
// with no escapes (every real token) never becomes a Go string on the way.
type credBytes []byte

func (b *credBytes) UnmarshalJSON(raw []byte) error {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return errCredPayload
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		*b = append([]byte(nil), inner...)
		return nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return errCredPayload
	}
	*b = []byte(s)
	return nil
}

// credWire is the payload of a "cred" frame and the socket's answer.
type credWire struct {
	Token     credBytes `json:"token"`
	ExpiresAt int64     `json:"expiresAt"`
	Error     string    `json:"error"`
}

// credStore is the one credential a runner holds: in memory, for the one
// agent process this runner runs. For agents that read an access-token-only
// file from their private agent home (Gemini / Antigravity CLI), tokenFile
// mirrors the active access token atomically (0600, refresh_token "") and is
// removed on clear/close.
type credStore struct {
	mu        sync.Mutex
	token     []byte   // nil: none
	expiresAt int64    // unix ms; 0: unknown
	expired   bool     // the token was dropped because it ran out
	closed    bool     // the process ended: nothing is held or taken any more
	tokenFile string   // optional 0600 access-token-only file path (Gemini)
	tokenPipe *os.File // optional one-shot write end of inherited fd pipe (Claude)
}

// set takes ownership of tok. It reports false, and wipes tok, once the
// store is closed or if writing tokenFile/tokenPipe fails.
func (s *credStore) set(tok []byte, expiresAt int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		wipe(tok)
		return false
	}
	if s.tokenPipe != nil {
		line := make([]byte, len(tok)+1)
		copy(line, tok)
		line[len(tok)] = '\n'
		_, werr := s.tokenPipe.Write(line)
		wipe(line)
		cerr := s.tokenPipe.Close()
		s.tokenPipe = nil
		if werr != nil || cerr != nil {
			wipe(tok)
			return false
		}
	}
	if s.tokenFile != "" {
		if err := writeGeminiTokenFile(s.tokenFile, tok, expiresAt); err != nil {
			wipe(tok)
			return false
		}
	}
	wipe(s.token)
	s.token = tok
	s.expiresAt = expiresAt
	s.expired = false
	return true
}

// clear drops the credential (revocation). False once closed.
func (s *credStore) clear() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.dropLocked()
	return true
}

// close drops the credential for good.
func (s *credStore) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropLocked()
	s.closed = true
}

func (s *credStore) dropLocked() {
	wipe(s.token)
	s.token = nil
	s.expiresAt = 0
	s.expired = false
	if s.tokenFile != "" {
		_ = os.Remove(s.tokenFile)
	}
	if s.tokenPipe != nil {
		_ = s.tokenPipe.Close()
		s.tokenPipe = nil
	}
}

// writeGeminiTokenFile atomically writes an access-token-only antigravity-oauth-token
// file (0600, refresh_token "") inside a 0700 directory.
func writeGeminiTokenFile(dst string, tok []byte, expiresAtMS int64) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(dir, 0o700)
	exp := time.Now().Add(time.Hour).UTC()
	if expiresAtMS > 0 {
		exp = time.UnixMilli(expiresAtMS).UTC()
	}
	expiresIn := int64(time.Until(exp).Seconds())
	if expiresIn < 0 {
		expiresIn = 0
	}
	payload := struct {
		Token struct {
			AccessToken  string `json:"access_token"`
			TokenType    string `json:"token_type"`
			RefreshToken string `json:"refresh_token"`
			Expiry       string `json:"expiry"`
			ExpiresIn    int64  `json:"expires_in"`
		} `json:"token"`
		AuthMethod string `json:"auth_method"`
	}{AuthMethod: "consumer"}
	payload.Token.AccessToken = string(tok)
	payload.Token.TokenType = "Bearer"
	payload.Token.RefreshToken = ""
	payload.Token.Expiry = exp.Format(time.RFC3339Nano)
	payload.Token.ExpiresIn = expiresIn

	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	defer wipe(raw)

	tmp, err := os.CreateTemp(dir, ".tok-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// answer is the one line the socket sends. The caller wipes it after use.
func (s *credStore) answer(nowMS int64) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != nil && s.expiresAt != 0 && s.expiresAt <= nowMS+credExpiryMarginMS {
		// Run out, or about to: it is never served again, so it goes now.
		s.dropLocked()
		s.expired = true
	}
	if s.token == nil {
		if s.expired {
			return []byte(`{"error":"expired"}` + "\n")
		}
		return []byte(`{"error":"no_credential"}` + "\n")
	}
	out := make([]byte, 0, len(s.token)+64)
	out = append(out, `{"token":"`...)
	for _, c := range s.token {
		// A token has no control characters (runner.CredTokenValid), so
		// these two are all a JSON string needs escaped.
		if c == '"' || c == '\\' {
			out = append(out, '\\')
		}
		out = append(out, c)
	}
	out = append(out, `","expiresAt":`...)
	out = strconv.AppendInt(out, s.expiresAt, 10)
	return append(out, '}', '\n')
}

// credServer is the credential socket of one agent process.
type credServer struct {
	dir        string // the private directory made for it
	path       string // the socket
	ln         *net.UnixListener
	store      *credStore
	uid        atomic.Int64 // the only peer uid answered (a test changes it while serving)
	clk        clock
	reqTimeout time.Duration
	sem        chan struct{}
	wg         sync.WaitGroup
	closeOnce  sync.Once
}

// startCredServer makes the directory and the socket and starts answering.
func startCredServer(threadDir string, clk clock, reqTimeout time.Duration) (*credServer, error) {
	if !peerCredSupported {
		return nil, errors.New("credential socket: this platform cannot check who connects to a socket; refusing to serve credentials")
	}
	if reqTimeout <= 0 {
		reqTimeout = defaultCredReqTimeout
	}
	dir, path, ln, err := listenCredSocket(threadDir)
	if err != nil {
		return nil, err
	}
	s := &credServer{
		dir:        dir,
		path:       path,
		ln:         ln,
		store:      &credStore{},
		clk:        clk,
		reqTimeout: reqTimeout,
		sem:        make(chan struct{}, credMaxConns),
	}
	s.uid.Store(int64(os.Geteuid()))
	s.wg.Add(1)
	go s.acceptLoop()
	return s, nil
}

// close drops the credential, stops serving and removes the socket and its
// directory. Safe to call more than once.
func (s *credServer) close() {
	s.closeOnce.Do(func() {
		s.store.close()
		_ = s.ln.Close() // also unlinks the socket
		_ = os.Remove(s.path)
		_ = os.Remove(s.dir)
		s.wg.Wait()
	})
}

func (s *credServer) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.AcceptUnix()
		if err != nil {
			return
		}
		select {
		case s.sem <- struct{}{}:
			go func() {
				defer func() { <-s.sem }()
				s.serveConn(conn)
			}()
		default:
			// Over the limit: no answer.
			_ = conn.Close()
		}
	}
}

// serveConn answers one request and closes. Nothing here is logged.
func (s *credServer) serveConn(conn *net.UnixConn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(s.reqTimeout))

	uid, err := peerUID(conn)
	if err != nil || int64(uid) != s.uid.Load() {
		return
	}

	// One line: at most credMaxRequestBytes before its newline.
	var buf [credMaxRequestBytes + 1]byte
	n := 0
	end := -1
	for end < 0 {
		m, rerr := conn.Read(buf[n:])
		n += m
		end = bytes.IndexByte(buf[:n], '\n')
		if end < 0 && (rerr != nil || n == len(buf)) {
			if rerr == nil {
				_, _ = conn.Write([]byte(`{"error":"bad_request"}` + "\n"))
			}
			return
		}
	}
	if string(buf[:end]) != credRequestLine {
		_, _ = conn.Write([]byte(`{"error":"bad_request"}` + "\n"))
		return
	}

	resp := s.store.answer(s.clk.Now().UnixMilli())
	_, _ = conn.Write(resp)
	wipe(resp)
}

// --- where the socket lives -------------------------------------------------

// credBase is a private directory that may hold credential-socket
// directories, and the name prefix this thread's ones have in it.
type credBase struct {
	dir    string
	prefix string
	own    bool // the thread's own state directory: already there and checked
}

// credThreadKey names a thread in a base shared by all threads.
func credThreadKey(threadDir string) string {
	abs, err := filepath.Abs(threadDir)
	if err != nil {
		abs = threadDir
	}
	sum := sha256.Sum256([]byte(abs))
	return hex.EncodeToString(sum[:8])
}

// credBases lists, in order of preference, the directories this thread's
// credential socket may go under. Each is, once ready, owned by this account
// with no access for anyone else:
//
//  1. the thread's own state directory (0700, checked at start). It is tried
//     first because it lives as long as the thread: $XDG_RUNTIME_DIR
//     (/run/user/<uid>) is removed when the account's last login session
//     ends unless lingering is on, and the runner outlives the SSH session
//     that started it, so a socket there can vanish under a running agent and
//     break "the runner keeps answering until the token expires";
//  2. $XDG_RUNTIME_DIR/papaya, when XDG_RUNTIME_DIR is an absolute path to a
//     real directory of this account with no group or other access (tmpfs:
//     nothing of it outlives a reboot), for a state directory too deep for a
//     socket path;
//  3. <credTmpRoot>/papaya-<uid>, same reason: only when the temporary folder
//     is root's or this account's and, if others can write to it, sticky, so
//     nobody else can rename or replace our 0700 directory in it.
//
// Nothing is made here: ready does that, for the one base that is used.
func credBases(threadDir string) []credBase {
	key := credThreadKey(threadDir) + "-"
	out := []credBase{{dir: threadDir, prefix: credThreadPrefix, own: true}}
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" && filepath.IsAbs(xdg) {
		xdg = filepath.Clean(xdg)
		if info, err := os.Lstat(xdg); err == nil && info.IsDir() && ownedByUs(info) && info.Mode().Perm()&0o077 == 0 {
			out = append(out, credBase{dir: filepath.Join(xdg, "papaya"), prefix: key})
		}
	}
	if root, err := filepath.EvalSymlinks(credTmpRoot); err == nil && sharedTmpUsable(root) {
		out = append(out, credBase{dir: filepath.Join(root, "papaya-"+strconv.Itoa(os.Geteuid())), prefix: key})
	}
	return out
}

// ready reports whether the base can be used, making it first when create
// is set and it is not there.
func (b credBase) ready(create bool) bool {
	return b.own || privateSubdir(b.dir, create)
}

func ownedByUs(info fs.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid()
}

// privateSubdir reports whether d is a real directory of this account with
// mode 0700, making it first when create is set and it is not there. A
// directory somebody else made under that name is never used.
func privateSubdir(d string, create bool) bool {
	if create {
		if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return false
		}
	}
	info, err := os.Lstat(d)
	return err == nil && info.IsDir() && ownedByUs(info) && info.Mode().Perm() == 0o700
}

// sharedTmpUsable applies the owner and sticky rules to a shared temporary
// folder (already resolved): root's or ours, and sticky when group or others
// can write to it.
func sharedTmpUsable(root string) bool {
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || ownerNotTrusted(info) != "" {
		return false
	}
	if info.Mode().Perm()&0o022 != 0 && info.Mode()&fs.ModeSticky == 0 {
		return false
	}
	return true
}

// listenCredSocket makes a fresh directory (0700) under the first base where
// the socket's path fits, and a listening socket (0600) with a random name
// in it.
func listenCredSocket(threadDir string) (dir, path string, ln *net.UnixListener, err error) {
	var lastErr error
	for _, b := range credBases(threadDir) {
		dirRand, rerr := randomHex(credDirRandBytes)
		if rerr != nil {
			return "", "", nil, fmt.Errorf("credential socket: %w", rerr)
		}
		sockRand, rerr := randomHex(credSockRandBytes)
		if rerr != nil {
			return "", "", nil, fmt.Errorf("credential socket: %w", rerr)
		}
		dir = filepath.Join(b.dir, b.prefix+dirRand)
		path = filepath.Join(dir, sockRand)
		if len(path) > credSunPathMax {
			lastErr = fmt.Errorf("%s is too deep for a socket path", b.dir)
			continue
		}
		if !utf8.ValidString(path) {
			lastErr = fmt.Errorf("%q is not valid UTF-8", b.dir)
			continue
		}
		if !b.ready(true) {
			lastErr = fmt.Errorf("%s is not a private directory of this account", b.dir)
			continue
		}
		// Mkdir fails on an existing name, so the directory is new and ours.
		if merr := os.Mkdir(dir, 0o700); merr != nil {
			lastErr = merr
			continue
		}
		if !privateSubdir(dir, false) {
			_ = os.Remove(dir)
			lastErr = fmt.Errorf("%s is not private after it was made", dir)
			continue
		}
		l, lerr := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		if lerr == nil {
			// The directory already keeps everyone else out; the mode is
			// set for whoever looks at the socket itself.
			lerr = os.Chmod(path, 0o600)
			if lerr != nil {
				_ = l.Close()
			}
		}
		if lerr != nil {
			_ = os.Remove(path)
			_ = os.Remove(dir)
			lastErr = lerr
			continue
		}
		return dir, path, l, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no private directory is available")
	}
	return "", "", nil, fmt.Errorf("credential socket: %w", lastErr)
}

// removeCredLeftovers removes the credential-socket directories an earlier
// runner of this thread left behind (a crash or a kill skips its own
// clean-up). The caller holds the thread's runner.lock, so no live runner of
// the thread owns one.
func removeCredLeftovers(threadDir string) {
	for _, b := range credBases(threadDir) {
		if !b.ready(false) {
			continue
		}
		entries, err := os.ReadDir(b.dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			rest, ok := strings.CutPrefix(e.Name(), b.prefix)
			if !ok || !credLeftoverRe.MatchString(rest) {
				continue
			}
			p := filepath.Join(b.dir, e.Name())
			if info, err := os.Lstat(p); err != nil || !info.IsDir() || !ownedByUs(info) {
				continue
			}
			_ = os.RemoveAll(p)
		}
	}
}

// --- argv -------------------------------------------------------------------

// runnerExecutable is this runner's own absolute path, symlinks resolved.
func runnerExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(exe) {
		return "", fmt.Errorf("%q is not an absolute path", exe)
	}
	return exe, nil
}

// substituteCredArgv returns argv with runner.CredSocketPlaceholder and
// runner.RunnerPlaceholder replaced in every argument after the executable.
// An argument that is exactly a placeholder becomes the path itself. Inside
// a larger argument (Codex's `-c key={... command="…" ...}` is TOML) the
// path is inserted escaped as the inside of a JSON string, without the
// quotes the argument already has; a TOML basic string takes the same
// escapes.
func substituteCredArgv(argv []string, sockPath, runnerExe string) ([]string, error) {
	sockEsc, err := jsonStringInside(sockPath)
	if err != nil {
		return nil, err
	}
	exeEsc, err := jsonStringInside(runnerExe)
	if err != nil {
		return nil, err
	}
	// One pass: what a path contains is never read as a placeholder.
	repl := strings.NewReplacer(runner.CredSocketPlaceholder, sockEsc, runner.RunnerPlaceholder, exeEsc)
	out := make([]string, len(argv))
	for i, a := range argv {
		switch {
		case i == 0:
			out[i] = a
		case a == runner.CredSocketPlaceholder:
			out[i] = sockPath
		case a == runner.RunnerPlaceholder:
			out[i] = runnerExe
		default:
			out[i] = repl.Replace(a)
		}
	}
	return out, nil
}

// argvNames reports whether an argument after the executable contains the
// placeholder.
func argvNames(argv []string, placeholder string) bool {
	for _, a := range argv[min(1, len(argv)):] {
		if strings.Contains(a, placeholder) {
			return true
		}
	}
	return false
}

// substituteRunnerArgv replaces runner.RunnerPlaceholder only, as
// substituteCredArgv does, for an agent started without a credential socket.
func substituteRunnerArgv(argv []string, runnerExe string) ([]string, error) {
	exeEsc, err := jsonStringInside(runnerExe)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(argv))
	for i, a := range argv {
		switch {
		case i == 0:
			out[i] = a
		case a == runner.RunnerPlaceholder:
			out[i] = runnerExe
		default:
			out[i] = strings.ReplaceAll(a, runner.RunnerPlaceholder, exeEsc)
		}
	}
	return out, nil
}

// jsonStringInside is s as a JSON string without its quotes.
func jsonStringInside(s string) (string, error) {
	if !utf8.ValidString(s) {
		return "", fmt.Errorf("the path %q is not valid UTF-8 and cannot be put in the agent's arguments", s)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return "", err
	}
	q := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	return string(q[1 : len(q)-1]), nil
}

// --- the "cred" frame ---------------------------------------------------------

// handleCred applies a "cred" hub frame under the rules of a write: only the
// current writer generation, only for the running process. It returns the
// running process and why the frame was refused, in words that never
// contain anything of the frame. Nothing of the frame is logged.
func (d *daemon) handleCred(sub *subscriber, hf runner.HubFrame) (string, error) {
	var p credWire
	var perr error
	if len(hf.Payload) == 0 {
		perr = errCredPayload
	} else if err := json.Unmarshal(hf.Payload, &p); err != nil {
		perr = errCredPayload
	}
	tok := []byte(p.Token)
	defer func() { wipe(tok) }()

	d.mu.Lock()
	defer d.mu.Unlock()
	proc := d.proc
	if d.writerSub != sub || sub.gen != d.writerGen {
		return proc, runner.ErrReadOnly
	}
	if d.closing {
		return proc, runner.ErrClosing
	}
	if d.state == runner.StateStopped {
		return proc, runner.ErrStopped
	}
	if hf.Proc != proc {
		return proc, runner.ErrStaleProcess
	}
	if d.cred == nil {
		return proc, errCredNoSocket
	}
	if perr != nil || p.ExpiresAt < 0 {
		return proc, errCredPayload
	}
	if len(tok) == 0 {
		if !d.cred.store.clear() {
			return proc, runner.ErrStopped
		}
		return proc, nil
	}
	if !runner.CredTokenValid(tok) {
		return proc, errCredToken
	}
	held := tok
	tok = nil // the store owns it now
	if !d.cred.store.set(held, p.ExpiresAt) {
		return proc, runner.ErrStopped
	}
	return proc, nil
}

// agentHome is the thread's private agent home (runner.AgentHomePlaceholder):
// <threadDir>/agent-home, made 0700 when missing. It is used only when it is
// a real directory of this account with mode 0700: a symlink or a directory
// someone else made under that name fails the start.
func agentHome(threadDir string, key ...string) (string, error) {
	d := filepath.Join(threadDir, "agent-home")
	if len(key) > 0 && key[0] != "" {
		// A teammate's own account (Spec.AgentHomeKey): a home of its own.
		if !validHomeKey(key[0]) {
			return "", fmt.Errorf("agent home key %q is not valid", key[0])
		}
		d += "-" + key[0]
	}
	if !privateSubdir(d, true) {
		return "", fmt.Errorf("%s is not a private directory of this account", d)
	}
	return d, nil
}

func validHomeKey(k string) bool {
	if len(k) == 0 || len(k) > 32 {
		return false
	}
	for _, c := range k {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
