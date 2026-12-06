package runner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	DriverGemini       = "gemini"
	readTokenTimeout   = 20 * time.Second
	readTokenMaxOutput = 16 << 10
)

// ErrReadTokenUnsupported is returned when the remote papaya-runner does not
// know the read-token subcommand.
var ErrReadTokenUnsupported = errors.New("runner: papaya-runner on the machine does not know read-token (it is older than this hub)")

// ReadToken runs `papaya-runner read-token <driver>` over the verified SSH
// transport and returns the bounded raw token JSON. Nothing is logged.
func (c *SSHClient) ReadToken(ctx context.Context, target Target, driver string) ([]byte, error) {
	if driver != DriverGemini {
		return nil, fmt.Errorf("runner: read-token does not support driver %q", driver)
	}
	if _, err := c.EnsureBinary(ctx, target); err != nil {
		return nil, err
	}
	sshClient, release, err := c.acquirer.Acquire(ctx, target)
	if err != nil {
		return nil, err
	}
	defer release()

	rctx, cancel := context.WithTimeout(ctx, readTokenTimeout)
	defer cancel()
	out, stderr, err := c.execCaptureOnClient(rctx, sshClient, c.runnerCmdPrefix()+" read-token "+shellQuote(driver), nil)
	if err != nil {
		if rctx.Err() != nil {
			return nil, fmt.Errorf("runner: read-token timed out: %w", rctx.Err())
		}
		if isMissingBinaryExit(err) {
			return nil, ErrRunnerMissing
		}
		why := strings.TrimSpace(string(stderr))
		if code, ok := extractSSHExitStatus(err); ok && code != 0 && strings.Contains(why, cliPrefix+`unknown subcommand "read-token"`) {
			return nil, ErrReadTokenUnsupported
		}
		why = strings.TrimPrefix(why, cliPrefix)
		if why == "" {
			why = "failed to read token file"
		}
		return nil, fmt.Errorf("runner: read-token: %s", why)
	}
	if len(out) == 0 || len(out) > readTokenMaxOutput {
		return nil, errors.New("runner: read-token returned invalid output size")
	}
	return out, nil
}
