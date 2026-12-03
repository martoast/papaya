package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// Attachments on a machine (docs/chat/04-chat-ui.md section 4.5): the files
// a person attached to a message are placed in a private directory of the
// thread under Papaya's own state directory there,
// <state>/attachments/<thread>/, before the message is written to the
// agent, and the agent is launched with that directory added (--add-dir) so
// it may read them. The directory is not inside the runner's own thread
// directory: making it must never look like a runner state the runner did
// not make. RemoveState removes both.
//
// Every write goes through the same checks as the runner's own install
// (installChecks): the whole ancestor chain must be real directories that
// no one else can write, the directory is the account's own with mode 0700,
// and a file arrives in an exclusively created temporary file (mktemp under
// umask 077), is checked for its exact size, made 0600 and renamed into
// place. Names come from the hub (an attachment id and an ASCII stem), never
// from a browser, and are checked again here.

// ErrUnsafeDestination: the attachments directory, or one of its ancestors,
// is not safe to write to (a symlink, another owner, writable by others).
// Trying again does not help until someone fixes it on the machine.
var ErrUnsafeDestination = errors.New("runner: unsafe destination")

// unsafeOr wraps err as ErrUnsafeDestination when the checks refused.
func unsafeOr(err error, stderr []byte) error {
	if bytes.Contains(stderr, []byte("unsafe destination")) {
		return fmt.Errorf("%w: %s", ErrUnsafeDestination, strings.TrimSpace(string(stderr)))
	}
	return err
}

// attachmentNameRe is what a placed file may be called: what
// attach.MachineName produces.
var attachmentNameRe = regexp.MustCompile(`^att[0-9a-f]{32}(-[A-Za-z0-9][A-Za-z0-9._-]{0,80})?$`)

func validAttachmentName(name string) error {
	if !attachmentNameRe.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("runner: %q is not an attachment file name", name)
	}
	return nil
}

func (c *SSHClient) stateBase() string {
	if c.cfg.StateDir != "" {
		return c.cfg.StateDir
	}
	return defaultRemoteState
}

// attachmentDirOf is the thread's attachments directory, possibly starting
// with "$HOME/" (remotePathExpr expands it).
func (c *SSHClient) attachmentDirOf(threadID string) string {
	return c.stateBase() + "/attachments/" + threadID
}

// attachDirChecks is the shell preamble that checks file (a path in the
// thread's attachments directory) as installChecks checks an install
// location, makes the directory (0700 under umask 077) and checks it again
// once it exists.
func attachDirChecks(file string) string {
	return installChecks(remotePathExpr(file)) + `mkdir -p "$dir"
if [ ! -d "$dir" ] || [ -L "$dir" ]; then echo "unsafe destination: $dir is not a directory" >&2; exit 1; fi
if [ ! -O "$dir" ]; then echo "unsafe destination: $dir not owned by user" >&2; exit 1; fi
mode=$(ls -ld "$dir" | awk '{print $1}')
case "$mode" in
  d???------*) ;;
  *) echo "unsafe destination: $dir has permissions $mode, not drwx------" >&2; exit 1 ;;
esac
`
}

// attachTimeout bounds one attachment operation: a fixed allowance plus
// time for the bytes at a slow 256 KiB/s.
func attachTimeout(size int64) time.Duration {
	return 30*time.Second + time.Duration(size/(256<<10))*time.Second
}

// AttachmentDir makes the thread's attachments directory on t (checked as
// above) and returns its absolute path as the machine resolves it, for the
// agent's --add-dir and for the paths named in a message.
func (c *SSHClient) AttachmentDir(ctx context.Context, t Target, threadID string) (string, error) {
	if err := validateThreadID(threadID); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, attachTimeout(0))
	defer cancel()
	// The probe name is never created: installChecks only refuses it if it
	// exists as something other than a regular file.
	cmd := attachDirChecks(c.attachmentDirOf(threadID)+"/.papaya-probe") + `cd "$dir" && pwd -P`
	out, stderr, err := c.execCapture(ctx, t, cmd, nil)
	if err != nil {
		return "", fmt.Errorf("runner: attachments directory for %s: %w (%s)", threadID, unsafeOr(err, stderr), strings.TrimSpace(string(stderr)))
	}
	dir := strings.TrimSpace(string(out))
	if !path.IsAbs(dir) || strings.ContainsAny(dir, "\n\r\x00") || path.Clean(dir) != dir {
		return "", fmt.Errorf("runner: unexpected attachments directory %q", dir)
	}
	return dir, nil
}

// PlaceAttachment writes exactly size bytes from r to name in the thread's
// attachments directory on t: an exclusive temporary file, its size checked,
// mode 0600, renamed over name. A partial or failed copy leaves nothing
// behind (the temporary file is removed on exit).
func (c *SSHClient) PlaceAttachment(ctx context.Context, t Target, threadID, name string, size int64, r io.Reader) error {
	if err := validateThreadID(threadID); err != nil {
		return err
	}
	if err := validAttachmentName(name); err != nil {
		return err
	}
	if size <= 0 {
		return errors.New("runner: an attachment has no bytes")
	}
	ctx, cancel := context.WithTimeout(ctx, attachTimeout(size))
	defer cancel()
	n := strconv.FormatInt(size, 10)
	cmd := attachDirChecks(c.attachmentDirOf(threadID)+"/"+name) + `tmp=$(mktemp "$dir/.part.XXXXXX")
trap 'rm -f "$tmp"' EXIT
cat > "$tmp"
got=$(wc -c < "$tmp" | tr -d ' ')
if [ "$got" != "` + n + `" ]; then echo "short copy: $got of ` + n + ` bytes" >&2; exit 1; fi
chmod 0600 "$tmp"
mv -f "$tmp" "$bin"
trap - EXIT`
	sshClient, release, err := c.acquirer.Acquire(ctx, t)
	if err != nil {
		return err
	}
	defer release()
	if stderr, err := c.execStreamOnClient(ctx, sshClient, cmd, io.LimitReader(r, size)); err != nil {
		return fmt.Errorf("runner: place attachment %s: %w (%s)", name, unsafeOr(err, stderr), strings.TrimSpace(string(stderr)))
	}
	return nil
}

// RemoveAttachment removes name from the thread's attachments directory on
// t; a missing file is not an error. It is used when a message whose files
// were placed is withdrawn before it was written.
func (c *SSHClient) RemoveAttachment(ctx context.Context, t Target, threadID, name string) error {
	if err := validateThreadID(threadID); err != nil {
		return err
	}
	if err := validAttachmentName(name); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, attachTimeout(0))
	defer cancel()
	cmd := "rm -f -- " + remotePathExpr(c.attachmentDirOf(threadID)+"/"+name)
	if _, stderr, err := c.execCapture(ctx, t, cmd, nil); err != nil {
		return fmt.Errorf("runner: remove attachment %s: %w (%s)", name, err, strings.TrimSpace(string(stderr)))
	}
	return nil
}

// maxStderr bounds what is kept of a command's error output.
const maxStderr = 8 << 10

// execStreamOnClient runs cmd with r streamed to its stdin (never held in
// memory whole), and returns the start of its error output.
func (c *SSHClient) execStreamOnClient(ctx context.Context, sshClient *ssh.Client, cmd string, r io.Reader) ([]byte, error) {
	ex, err := c.openExecBounded(ctx, sshClient, cmd)
	if err != nil {
		return nil, err
	}
	defer ex.Close()
	var errBuf bytes.Buffer
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(io.Discard, ex.Stdout())
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(&errBuf, io.LimitReader(ex.Stderr(), maxStderr))
		_, _ = io.Copy(io.Discard, ex.Stderr())
	}()
	waitDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = ex.Close()
		case <-waitDone:
		}
	}()
	_, copyErr := io.Copy(ex, r)
	_ = ex.CloseStdin()
	waitErr := ex.Wait()
	close(waitDone)
	wg.Wait()
	switch {
	case ctx.Err() != nil:
		return errBuf.Bytes(), ctx.Err()
	case waitErr != nil:
		return errBuf.Bytes(), waitErr
	case copyErr != nil:
		return errBuf.Bytes(), copyErr
	}
	return errBuf.Bytes(), nil
}
