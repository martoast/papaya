package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// Sign-in callback forwarding over papaya-runner (one-tap ChatGPT sign-in).
//
// Wire protocol over `papaya-runner signin` stdin/stdout (one JSON object per line):
//  1. Runner binds 127.0.0.1:0 and prints SignInReady{Ready: true, Port: N}.
//  2. Hub mints the authorize URL with redirect_uri http://127.0.0.1:N/auth/callback
//     (keeping the PKCE verifier on the hub) and writes SignInRequest{URL, TTLSec}
//     to stdin. Nothing sensitive is ever passed in argv.
//  3. Runner opens the URL in the person's desktop browser and prints
//     SignInOpened{Opened: true} (or Opened: false with Reason/Error).
//  4. Runner waits for one matching /auth/callback request on 127.0.0.1:N,
//     closes the listener immediately, prints SignInCallback{Callback: "..."},
//     and exits. Closing stdin (or the SSH channel) cancels and tears down the
//     listener immediately.
//
// Neither side ever logs the authorize URL, state, code, or callback URL.

const (
	// SignInReasonNoGUISession means macOS `open` failed because nobody is
	// logged in to the GUI on the target machine.
	SignInReasonNoGUISession = "no_gui_session"
	// SignInReasonOpenFailed means the browser launcher failed to start.
	SignInReasonOpenFailed = "open_failed"

	signInMaxLineBytes   = 16 << 10
	signInHandshakeLimit = 20 * time.Second
)

// ErrSignInUnsupported is returned when the papaya-runner on the machine does
// not know the signin subcommand.
var ErrSignInUnsupported = errors.New("runner: papaya-runner on the machine does not know signin (it is older than this hub)")

// SignInReady is the first line printed by `papaya-runner signin`.
type SignInReady struct {
	Ready bool   `json:"ready"`
	Port  int    `json:"port,omitempty"`
	Error string `json:"error,omitempty"`
}

// SignInRequest is written by the hub to `papaya-runner signin` stdin.
type SignInRequest struct {
	URL    string `json:"url"`
	TTLSec int    `json:"ttlSec,omitempty"`
	NoOpen bool   `json:"noOpen,omitempty"`
}

// SignInOpened is the second line printed by `papaya-runner signin`.
type SignInOpened struct {
	Opened bool   `json:"opened"`
	Reason string `json:"reason,omitempty"`
	Error  string `json:"error,omitempty"`
}

// SignInCallback is the final line printed by `papaya-runner signin`.
type SignInCallback struct {
	Callback string `json:"callback,omitempty"`
	Error    string `json:"error,omitempty"`
}

// SignInSession is an active `papaya-runner signin` process on a remote
// machine. Close must always be called to release the SSH session and tear
// down the remote loopback listener.
type SignInSession struct {
	Port int

	ex        *execHandle
	release   func()
	lines     <-chan lineResult
	stderrBuf *cappedBuffer
	closeOnce sync.Once
}

type lineResult struct {
	line []byte
	err  error
}

type cappedBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.buf) < b.max {
		rem := b.max - len(b.buf)
		if len(p) > rem {
			b.buf = append(b.buf, p[:rem]...)
		} else {
			b.buf = append(b.buf, p...)
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

// BeginSignIn ensures papaya-runner is up to date on target, starts
// `papaya-runner signin`, and waits for it to bind a loopback port.
func (c *SSHClient) BeginSignIn(ctx context.Context, target Target) (*SignInSession, error) {
	if _, err := c.EnsureBinary(ctx, target); err != nil {
		return nil, err
	}
	sshClient, release, err := c.acquirer.Acquire(ctx, target)
	if err != nil {
		return nil, err
	}
	startCtx, cancel := context.WithTimeout(ctx, signInHandshakeLimit)
	defer cancel()

	ex, err := c.openExecBounded(startCtx, sshClient, c.runnerCmdPrefix()+" signin")
	if err != nil {
		release()
		return nil, err
	}

	stderrBuf := &cappedBuffer{max: 4 << 10}
	go func() {
		_, _ = io.Copy(stderrBuf, ex.Stderr())
	}()

	lines := make(chan lineResult, 4)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(ex.Stdout())
		sc.Buffer(make([]byte, 0, 4096), signInMaxLineBytes)
		for sc.Scan() {
			b := append([]byte(nil), sc.Bytes()...)
			lines <- lineResult{line: b}
		}
		if err := sc.Err(); err != nil {
			lines <- lineResult{err: err}
		}
	}()

	s := &SignInSession{
		ex:        ex,
		release:   release,
		lines:     lines,
		stderrBuf: stderrBuf,
	}

	raw, err := s.readLine(startCtx)
	if err != nil {
		waitErr := ex.Wait()
		s.Close()
		return nil, classifySignInError(err, waitErr, stderrBuf.String())
	}
	var ready SignInReady
	if err := json.Unmarshal(raw, &ready); err != nil {
		s.Close()
		return nil, errors.New("runner: signin returned an unreadable ready message")
	}
	if !ready.Ready || ready.Port < 1024 || ready.Port > 65535 {
		s.Close()
		msg := strings.TrimSpace(ready.Error)
		if msg == "" {
			msg = "the machine could not listen for the sign-in callback"
		}
		return nil, fmt.Errorf("runner: signin: %s", msg)
	}
	s.Port = ready.Port
	return s, nil
}

// ListenPort returns the loopback port bound on the remote machine.
func (s *SignInSession) ListenPort() int { return s.Port }

// Open sends the authorize URL and TTL to the runner and waits for the runner
// to report whether the browser was opened (or skipped when noOpen is true).
func (s *SignInSession) Open(ctx context.Context, authorizeURL string, ttl time.Duration, noOpen bool) (SignInOpened, error) {
	openCtx, cancel := context.WithTimeout(ctx, signInHandshakeLimit)
	defer cancel()

	ttlSec := int(ttl.Seconds())
	if ttlSec <= 0 {
		ttlSec = 600
	}
	b, err := json.Marshal(SignInRequest{URL: authorizeURL, TTLSec: ttlSec, NoOpen: noOpen})
	if err != nil {
		return SignInOpened{}, errors.New("runner: signin: could not encode request")
	}
	b = append(b, '\n')
	if _, err := s.ex.Write(b); err != nil {
		return SignInOpened{}, errors.New("runner: signin: connection closed before sending sign-in link")
	}
	raw, err := s.readLine(openCtx)
	if err != nil {
		return SignInOpened{}, errors.New("runner: signin: no answer after sending sign-in link")
	}
	var opened SignInOpened
	if err := json.Unmarshal(raw, &opened); err != nil {
		return SignInOpened{}, errors.New("runner: signin: unreadable open status")
	}
	return opened, nil
}

// Wait blocks until the remote loopback listener receives the matching
// /auth/callback, the runner times out, or ctx is cancelled.
func (s *SignInSession) Wait(ctx context.Context) (string, error) {
	raw, err := s.readLine(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("runner: signin: connection ended before sign-in finished")
	}
	var cb SignInCallback
	if err := json.Unmarshal(raw, &cb); err != nil {
		return "", errors.New("runner: signin: unreadable callback result")
	}
	if cb.Error != "" {
		return "", fmt.Errorf("runner: signin: %s", strings.TrimSpace(cb.Error))
	}
	if cb.Callback == "" {
		return "", errors.New("runner: signin: empty callback")
	}
	return cb.Callback, nil
}

// Close tears down the SSH exec session (closing stdin so papaya-runner exits
// and closes its loopback listener) and releases the SSH transport.
func (s *SignInSession) Close() error {
	var err error
	s.closeOnce.Do(func() {
		_ = s.ex.CloseStdin()
		err = s.ex.Close()
		if s.release != nil {
			s.release()
		}
	})
	return err
}

func (s *SignInSession) readLine(ctx context.Context) ([]byte, error) {
	select {
	case res, ok := <-s.lines:
		if !ok {
			return nil, io.EOF
		}
		if res.err != nil {
			return nil, res.err
		}
		return res.line, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func classifySignInError(readErr, waitErr error, stderr string) error {
	if waitErr != nil {
		if isMissingBinaryExit(waitErr) {
			return ErrRunnerMissing
		}
		why := strings.TrimSpace(stderr)
		if code, ok := extractSSHExitStatus(waitErr); ok && code != 0 && strings.Contains(why, cliPrefix+`unknown subcommand "signin"`) {
			return ErrSignInUnsupported
		}
		why = strings.TrimPrefix(why, cliPrefix)
		if why != "" {
			return fmt.Errorf("runner: signin: %s", why)
		}
	}
	if readErr != nil {
		return fmt.Errorf("runner: signin: %w", readErr)
	}
	return errors.New("runner: signin: failed to start")
}
