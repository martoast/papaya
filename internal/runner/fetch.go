package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrFileTooLarge refuses a fetched file over its cap.
var ErrFileTooLarge = errors.New("runner: the file is too large")

const fetchTimeout = 3 * time.Minute

// FetchFile reads the file at absPath on t's machine, as t's account, with
// `papaya-runner fetch`: the file must be a regular file (a symlink, FIFO or
// device is refused there) of at most max bytes; more is ErrFileTooLarge.
// The bytes are read into memory: max bounds them.
func (c *SSHClient) FetchFile(ctx context.Context, t Target, absPath string, max int64) ([]byte, error) {
	if absPath == "" || !strings.HasPrefix(absPath, "/") || path.Clean(absPath) != absPath || absPath == "/" {
		return nil, fmt.Errorf("runner: %q is not an absolute file path", absPath)
	}
	if _, err := c.EnsureBinary(ctx, t); err != nil {
		return nil, err
	}
	sshClient, release, err := c.acquire(ctx, t)
	if err != nil {
		return nil, err
	}
	defer release()
	fctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	cmd := c.runnerCmdPrefix() + " fetch --max " + strconv.FormatInt(max, 10) +
		" --root " + shellQuote(path.Dir(absPath)) + " -- " + shellQuote(path.Base(absPath))
	ex, err := c.openExecBounded(fctx, sshClient, cmd)
	if err != nil {
		return nil, err
	}
	defer ex.Close()
	go func() {
		<-fctx.Done()
		_ = ex.Close()
	}()
	var out bytes.Buffer
	var errBuf bytes.Buffer
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(&errBuf, io.LimitReader(ex.Stderr(), 4096))
		_, _ = io.Copy(io.Discard, ex.Stderr())
	}()
	_ = ex.CloseStdin()
	n, rerr := io.Copy(&out, io.LimitReader(ex.Stdout(), max+1))
	if n > max {
		return nil, ErrFileTooLarge
	}
	waitErr := ex.Wait()
	wg.Wait()
	if fctx.Err() != nil {
		return nil, fmt.Errorf("runner: fetch timed out: %w", fctx.Err())
	}
	if waitErr != nil || rerr != nil {
		if isMissingBinaryExit(waitErr) {
			return nil, ErrRunnerMissing
		}
		why := strings.TrimPrefix(strings.TrimSpace(errBuf.String()), cliPrefix)
		if strings.Contains(why, "more than the") {
			return nil, ErrFileTooLarge
		}
		if why == "" {
			why = "could not read the file"
		}
		return nil, fmt.Errorf("runner: fetch: %s", why)
	}
	return out.Bytes(), nil
}
