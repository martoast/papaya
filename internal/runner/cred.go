package runner

// The credential channel (docs/chat/19-providers.md section 19.13): the hub
// hands a short-lived access token to the runner of one thread in a typed
// frame of its own on the attached connection. The runner keeps it in memory
// only and serves it to the agent process over a private Unix socket
// (`papaya-runner token <socket>`).
//
// Wire: hub -> runner  {"k":"cred","proc":P,"id":I,"payload":{"token":T,"expiresAt":MS}}
//       runner -> hub  {"k":"ack","id":I,"proc":P}  or  {"k":"err","id":I,"proc":P,"msg":M}
// An empty token clears the credential. Nothing of a cred frame is logged,
// on either side, and no error names the token.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// CapCred in a hello's Caps: the runner takes "cred" frames and can make
	// the credential socket a Spec asks for with CredSocket.
	CapCred = "cred"

	// CapMCP in a hello's Caps: the runner serves the Papaya MCP tools
	// (`{{papaya:runner}} mcp`) to every agent it starts: RunnerPlaceholder
	// is replaced with or without a credential socket, a JSON-RPC
	// notification is passed on as an mcp_call and never answered (the hub
	// answers it with an empty payload, which writes nothing), and a
	// tools/call may take up to 11 minutes. Without it the hub must not offer
	// the tools to the agent.
	CapMCP = "mcp"

	// MaxCredTokenBytes is the longest token a cred frame may carry.
	MaxCredTokenBytes = 16384

	// CredSocketPlaceholder and RunnerPlaceholder are replaced in Spec.Argv
	// (every argument after the executable) when Spec.CredSocket is set: by
	// the credential socket's path and by the runner's own absolute
	// executable path. An argument that is exactly a placeholder becomes the
	// path as it is; inside a larger argument the path is inserted escaped
	// as the inside of a JSON string, without the quotes.
	CredSocketPlaceholder = "{{papaya:cred-socket}}"
	RunnerPlaceholder     = "{{papaya:runner}}"
	// AgentHomePlaceholder, as the whole value of a Spec.Env entry, is
	// replaced (when Spec.CredSocket is set) by a private directory of the
	// thread (0700, inside its state directory) that lives as long as the
	// thread: an agent's own home, holding its history for resume and never
	// a sign-in of the machine's (docs/chat/19-providers.md, 19.13).
	AgentHomePlaceholder = "{{papaya:agent-home}}"
	// ScratchPlaceholder, as a whole Spec.Cwd, is replaced by the runner with
	// <threadDir>/scratch: an empty private folder of that thread's own, made
	// when missing (an away turn's working folder, P2: none of the person's
	// files). A runner too old to know it refuses the start (no such folder).
	ScratchPlaceholder = "{{papaya:scratch}}"
)

var (
	// ErrCredUnsupported is returned by SetCredential when the runner's
	// hello does not list CapCred. Nothing was sent.
	ErrCredUnsupported = errors.New("runner: this runner has no credential channel")

	// ErrCredInvalid is returned by SetCredential for a token or expiry the
	// channel does not carry. Nothing was sent.
	ErrCredInvalid = errors.New("runner: credential is not valid for the credential channel")

	// ErrCredRefused is returned when the runner refused the credential for
	// a reason other than writer generation or process: the process was not
	// started with a credential socket, or the payload was not acceptable.
	// The runner's messages for it start with this text.
	ErrCredRefused = errors.New("runner: credential refused")

	// errCredFailed stands in for any error whose text would have named the
	// token.
	errCredFailed = errors.New("runner: credential request failed")
)

// CredPayload is the payload of a "cred" hub frame.
type CredPayload struct {
	Token     string `json:"token"`
	ExpiresAt int64  `json:"expiresAt"` // unix milliseconds; 0 = no expiry known
}

// CredentialConn is implemented by a Conn that can hand a credential to the
// runner. It is a separate, optional interface so that Conn itself did not
// change: assert it on the Conn Attach returned.
type CredentialConn interface {
	// SetCredential gives the runner the token for the running process proc
	// and waits for its ack. An empty token clears the credential. id names
	// the request on the wire ("" picks one). expiresAt is unix milliseconds
	// (0: unknown). It returns ErrCredUnsupported (runner too old, nothing
	// sent), ErrCredInvalid (nothing sent), ErrReadOnly (a newer attach
	// generation owns the thread), ErrStaleProcess (proc is not the running
	// process), ErrClosing, ErrStopped, ErrCredRefused, or a transport or
	// deadline error, after which the caller must assume nothing about what
	// the runner holds. No error names the token.
	SetCredential(ctx context.Context, proc, id, token string, expiresAt int64) error
}

// HasCap reports whether a hello frame lists the capability.
func HasCap(hello RunnerFrame, name string) bool {
	for _, c := range hello.Caps {
		if c == name {
			return true
		}
	}
	return false
}

// CredTokenValid reports whether tok may travel on the credential channel:
// 1..MaxCredTokenBytes bytes of valid UTF-8 with no control character and no
// whitespace. (The empty token, which clears, is not "valid": callers handle
// it first.)
func CredTokenValid(tok []byte) bool {
	if len(tok) == 0 || len(tok) > MaxCredTokenBytes {
		return false
	}
	for i := 0; i < len(tok); {
		r, size := utf8.DecodeRune(tok[i:])
		if r == utf8.RuneError && size <= 1 {
			return false
		}
		if r <= 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
		i += size
	}
	return true
}

func (c *sshConn) SetCredential(ctx context.Context, proc, id, token string, expiresAt int64) error {
	if !HasCap(c.hello, CapCred) {
		return ErrCredUnsupported
	}
	if expiresAt < 0 {
		return ErrCredInvalid
	}
	if token != "" {
		b := []byte(token)
		ok := CredTokenValid(b)
		clear(b)
		if !ok {
			return ErrCredInvalid
		}
	}
	return scrubCredError(c.setCredential(ctx, proc, id, token, expiresAt), token)
}

func (c *sshConn) setCredential(ctx context.Context, proc, id, token string, expiresAt int64) error {
	credCtx, cancel := context.WithTimeout(ctx, c.writeTimeout)
	defer cancel()
	if err := credCtx.Err(); err != nil {
		return err
	}

	payload, err := json.Marshal(CredPayload{Token: token, ExpiresAt: expiresAt})
	if err != nil {
		return errCredFailed
	}
	defer clear(payload)

	c.pendMu.Lock()
	if c.closed {
		c.pendMu.Unlock()
		return io.EOF
	}
	if id == "" {
		for {
			c.autoSeq++
			cand := "c_" + strconv.FormatInt(c.autoSeq, 10)
			if _, inP := c.pending[cand]; !inP {
				if _, inQ := c.quarantined[cand]; !inQ {
					id = cand
					break
				}
			}
		}
	}
	if _, q := c.quarantined[id]; q {
		c.pendMu.Unlock()
		return fmt.Errorf("runner: credential request id %q was already used on this attachment", id)
	}
	if _, exists := c.pending[id]; exists {
		c.pendMu.Unlock()
		return fmt.Errorf("%w: %s", ErrDuplicateWriteID, id)
	}
	pw := &pendingReq{ch: make(chan writeAck, 1), isCred: true, expectedProc: proc}
	c.pending[id] = pw
	c.pendMu.Unlock()

	handedOff, err := c.sendHubFrame(credCtx, HubFrame{
		Kind:    "cred",
		ID:      id,
		Proc:    proc,
		Payload: payload,
	})
	if err != nil {
		// As for a stop: once bytes began to leave, the id stays reserved so
		// a late answer can never settle another request.
		c.removePending(id, pw, handedOff)
		return err
	}

	select {
	case ack := <-pw.ch:
		return ack.err
	case <-credCtx.Done():
		c.removePending(id, pw, true)
		return fmt.Errorf("runner: credential not acknowledged: %w", credCtx.Err())
	}
}

// scrubCredError makes sure an error of SetCredential cannot carry the
// token, whatever the other end put in its message: such an error is
// replaced by the sentinel it wraps, or by a fixed one.
func scrubCredError(err error, token string) error {
	if err == nil || token == "" || !strings.Contains(err.Error(), token) {
		return err
	}
	for _, sentinel := range []error{ErrStaleProcess, ErrReadOnly, ErrClosing, ErrStopped, ErrCredRefused} {
		if errors.Is(err, sentinel) && !strings.Contains(sentinel.Error(), token) {
			return sentinel
		}
	}
	return errCredFailed
}
