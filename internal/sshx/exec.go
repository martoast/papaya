package sshx

import (
	"errors"
	"io"
	"sync"
	"sync/atomic"

	"golang.org/x/crypto/ssh"
)

// Exec is a non-PTY command channel on a shared SSH connection with separate
// stdin, stdout, and stderr streams.
type Exec struct {
	client *ssh.Client
	sess   *ssh.Session
	stdin  io.WriteCloser
	stdout io.Reader
	stderr io.Reader

	// writeMu serializes concurrent Write calls without blocking Close or
	// CloseStdin: if the remote stops reading and fills the SSH channel window,
	// Close tears down only this channel (never the shared pooled client) and
	// unblocks the stalled write.
	writeMu sync.Mutex

	stdinClosed    atomic.Bool
	closed         atomic.Bool
	stdinCloseOnce sync.Once
	closeOnce      sync.Once
}

// OpenExec starts command on client without requesting a PTY, keeping stdout
// and stderr separate so structured protocols (such as papaya-runner's NDJSON)
// are never corrupted by terminal line discipline or merged stderr.
func OpenExec(client *ssh.Client, command string) (*Exec, error) {
	if client == nil {
		return nil, errors.New("ssh client is nil")
	}
	if command == "" {
		return nil, errors.New("exec command is empty")
	}

	sess, err := client.NewSession()
	if err != nil {
		return nil, err
	}

	stdin, err := sess.StdinPipe()
	if err != nil {
		sess.Close()
		return nil, err
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		sess.Close()
		return nil, err
	}
	stderr, err := sess.StderrPipe()
	if err != nil {
		sess.Close()
		return nil, err
	}

	if err := sess.Start(command); err != nil {
		sess.Close()
		return nil, err
	}

	return &Exec{
		client: client,
		sess:   sess,
		stdin:  stdin,
		stdout: stdout,
		stderr: stderr,
	}, nil
}

// Client returns the underlying SSH client this channel runs on, so callers
// can match it against Pool death notifications.
func (e *Exec) Client() *ssh.Client { return e.client }

// Stdout returns the remote command's standard output stream.
func (e *Exec) Stdout() io.Reader { return e.stdout }

// Stderr returns the remote command's standard error stream.
func (e *Exec) Stderr() io.Reader { return e.stderr }

// Write sends bytes to the remote command's stdin.
func (e *Exec) Write(b []byte) (int, error) {
	if e.closed.Load() || e.stdinClosed.Load() {
		return 0, errors.New("exec stdin closed")
	}
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	if e.closed.Load() || e.stdinClosed.Load() {
		return 0, errors.New("exec stdin closed")
	}
	return e.stdin.Write(b)
}

// CloseStdin sends EOF on the remote command's stdin while keeping stdout and
// stderr open until the command finishes. Safe to call more than once.
// Serializes with Write via writeMu because x/crypto/ssh's CloseWrite and Write
// are not safe to call concurrently on the same channel.
func (e *Exec) CloseStdin() error {
	var err error
	e.stdinCloseOnce.Do(func() {
		e.stdinClosed.Store(true)
		e.writeMu.Lock()
		defer e.writeMu.Unlock()
		if !e.closed.Load() {
			err = e.stdin.Close()
		}
	})
	return err
}

// Wait blocks until the remote command exits and returns its exit error, if any.
func (e *Exec) Wait() error { return e.sess.Wait() }

// Close tears down only this session channel (leaving the pooled ssh.Client
// intact for other tabs/channels) and unblocks any stalled Write without
// acquiring writeMu or calling CloseWrite (which would race a blocked Write).
// Safe to call more than once.
func (e *Exec) Close() error {
	var err error
	e.closeOnce.Do(func() {
		e.closed.Store(true)
		e.stdinClosed.Store(true)
		err = e.sess.Close()
	})
	return err
}
