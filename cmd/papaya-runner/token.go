package main

// `papaya-runner token <socket>`: what the agent CLI runs to get its access
// token (Codex: a model provider whose auth is a command). It asks the
// thread's runner over the credential socket (cred.go) and prints the token
// and a newline on stdout, nothing else. On any failure it prints nothing on
// stdout and fails with a one-line reason that never holds a token.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/martoast/papaya/internal/runner"
)

const (
	credTokenTimeout   = 3 * time.Second
	credMaxAnswerBytes = 32 << 10
)

func cmdToken(args []string, stdout io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: papaya-runner token SOCKET")
	}
	tok, err := fetchCredToken(args[0], credTokenTimeout)
	if err != nil {
		return fmt.Errorf("token: %w", err)
	}
	out := make([]byte, 0, len(tok)+1)
	out = append(append(out, tok...), '\n')
	wipe(tok)
	_, werr := stdout.Write(out)
	wipe(out)
	if werr != nil {
		return errors.New("token: could not write the token to stdout")
	}
	return nil
}

// fetchCredToken checks the socket is the caller's own private one, asks it
// once and returns the token. The caller wipes it.
func fetchCredToken(sock string, timeout time.Duration) ([]byte, error) {
	if !filepath.IsAbs(sock) {
		return nil, errors.New("the socket must be an absolute path")
	}
	sock = filepath.Clean(sock)
	dir := filepath.Dir(sock)

	// The directory is what keeps other accounts out: it must be a real
	// directory of the caller, closed to everyone else. A socket anyone else
	// could have put there is never asked.
	di, err := os.Lstat(dir)
	if err != nil {
		return nil, fmt.Errorf("cannot inspect the socket's directory %q", dir)
	}
	if di.Mode()&fs.ModeSymlink != 0 || !di.IsDir() {
		return nil, fmt.Errorf("%q is not a directory", dir)
	}
	if !ownedByUs(di) {
		return nil, fmt.Errorf("the directory %q is not owned by this account", dir)
	}
	if perm := di.Mode().Perm(); perm != 0o700 {
		return nil, fmt.Errorf("the directory %q has mode %04o; it must be 0700", dir, perm)
	}
	si, err := os.Lstat(sock)
	if err != nil {
		return nil, fmt.Errorf("there is no socket at %q", sock)
	}
	if si.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("%q is a symbolic link", sock)
	}
	if si.Mode()&fs.ModeSocket == 0 {
		return nil, fmt.Errorf("%q is not a socket", sock)
	}
	if !ownedByUs(si) {
		return nil, fmt.Errorf("the socket %q is not owned by this account", sock)
	}

	deadline := time.Now().Add(timeout)
	conn, err := (&net.Dialer{Deadline: deadline}).Dial("unix", sock)
	if err != nil {
		return nil, errors.New("the runner is not answering on the socket")
	}
	defer conn.Close()
	_ = conn.SetDeadline(deadline)
	if _, err := conn.Write([]byte(credRequestLine + "\n")); err != nil {
		return nil, errors.New("could not send the request to the runner")
	}

	buf := make([]byte, credMaxAnswerBytes)
	defer wipe(buf)
	n := 0
	end := -1
	for end < 0 {
		m, rerr := conn.Read(buf[n:])
		n += m
		end = bytes.IndexByte(buf[:n], '\n')
		if end < 0 && (rerr != nil || n == len(buf)) {
			return nil, errors.New("the runner gave no complete answer")
		}
	}

	var ans credWire
	if err := json.Unmarshal(buf[:end], &ans); err != nil {
		wipe(ans.Token)
		return nil, errors.New("the runner's answer could not be read")
	}
	switch ans.Error {
	case "":
	case "no_credential":
		return nil, errors.New("the runner holds no credential for this process")
	case "expired":
		return nil, errors.New("the credential has expired")
	default:
		wipe(ans.Token)
		return nil, errors.New("the runner refused the request")
	}
	if !runner.CredTokenValid(ans.Token) {
		wipe(ans.Token)
		return nil, errors.New("the runner's answer holds no usable token")
	}
	return ans.Token, nil
}
