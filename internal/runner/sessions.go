package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	scanSessionsTimeout = 25 * time.Second
	readSessionTimeout  = 30 * time.Second
	stopSessionTimeout  = 15 * time.Second
)

// NativeSession describes one existing native CLI session found on a machine
// (Claude Code, Codex, or Gemini / Antigravity CLI).
type NativeSession struct {
	ID          string `json:"id"`
	Agent       string `json:"agent"` // "claude" | "codex" | "gemini"
	Cwd         string `json:"cwd"`
	ConfigDir   string `json:"configDir,omitempty"`
	Title       string `json:"title,omitempty"`
	FirstUser   string `json:"firstUser,omitempty"`
	LastUser    string `json:"lastUser,omitempty"`
	UpdatedAt   int64  `json:"updatedAt"`
	SizeBytes   int64  `json:"sizeBytes"`
	Live        bool   `json:"live"`
	LivePID     int    `json:"livePid,omitempty"`
	TmuxSession string `json:"tmuxSession,omitempty"`
	TmuxPane    string `json:"tmuxPane,omitempty"`
}

// ImportedItem is one bounded turn/tool entry read from a native transcript
// for read-only history backfill.
type ImportedItem struct {
	Kind      string `json:"kind"` // "user" | "assistant" | "tool"
	Text      string `json:"text,omitempty"`
	ToolName  string `json:"toolName,omitempty"`
	Timestamp int64  `json:"timestamp,omitempty"`
}

// NativeTranscript is the result of `papaya-runner read-session`.
type NativeTranscript struct {
	Session    NativeSession  `json:"session"`
	Items      []ImportedItem `json:"items"`
	TotalItems int            `json:"totalItems"`
	Truncated  bool           `json:"truncated"`
}

// ErrScanSessionsUnsupported is returned when the remote papaya-runner predates scan-sessions.
var ErrScanSessionsUnsupported = errors.New("runner: papaya-runner on the machine does not know scan-sessions (it is older than this hub)")

// ScanSessions runs `papaya-runner scan-sessions` on target over verified SSH.
func (c *SSHClient) ScanSessions(ctx context.Context, target Target, agentFilter string, limit int) ([]NativeSession, error) {
	if _, err := c.EnsureBinary(ctx, target); err != nil {
		return nil, err
	}
	sshClient, release, err := c.acquirer.Acquire(ctx, target)
	if err != nil {
		return nil, err
	}
	defer release()

	cmd := c.runnerCmdPrefix() + " scan-sessions"
	if limit > 0 {
		cmd += " --limit " + strconv.Itoa(limit)
	}
	if agentFilter != "" {
		cmd += " --agent " + shellQuote(agentFilter)
	}
	rctx, cancel := context.WithTimeout(ctx, scanSessionsTimeout)
	defer cancel()
	out, stderr, err := c.execCaptureOnClient(rctx, sshClient, cmd, nil)
	if err != nil {
		if rctx.Err() != nil {
			return nil, fmt.Errorf("runner: scan-sessions timed out: %w", rctx.Err())
		}
		if isMissingBinaryExit(err) {
			return nil, ErrRunnerMissing
		}
		why := strings.TrimSpace(string(stderr))
		if code, ok := extractSSHExitStatus(err); ok && code != 0 && strings.Contains(why, cliPrefix+`unknown subcommand "scan-sessions"`) {
			return nil, ErrScanSessionsUnsupported
		}
		why = strings.TrimPrefix(why, cliPrefix)
		if why == "" {
			why = "failed to scan sessions"
		}
		return nil, fmt.Errorf("runner: scan-sessions: %s", why)
	}
	var resp struct {
		Sessions []NativeSession `json:"sessions"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("runner: scan-sessions: invalid response: %w", err)
	}
	if resp.Sessions == nil {
		resp.Sessions = []NativeSession{}
	}
	return resp.Sessions, nil
}

// ReadSession runs `papaya-runner read-session <agent> <sessionID>` on target.
func (c *SSHClient) ReadSession(ctx context.Context, target Target, agentKind, sessionID string, maxItems int) (*NativeTranscript, error) {
	return c.ReadSessionWithConfig(ctx, target, agentKind, sessionID, "", maxItems)
}

// ReadSessionWithConfig runs `papaya-runner read-session [--config-dir DIR] <agent> <sessionID>` on target.
func (c *SSHClient) ReadSessionWithConfig(ctx context.Context, target Target, agentKind, sessionID, configDir string, maxItems int) (*NativeTranscript, error) {
	if _, err := c.EnsureBinary(ctx, target); err != nil {
		return nil, err
	}
	sshClient, release, err := c.acquirer.Acquire(ctx, target)
	if err != nil {
		return nil, err
	}
	defer release()

	cmd := c.runnerCmdPrefix() + " read-session"
	if maxItems > 0 {
		cmd += " --max-items " + strconv.Itoa(maxItems)
	}
	if configDir != "" {
		cmd += " --config-dir " + shellQuote(configDir)
	}
	cmd += " " + shellQuote(agentKind) + " " + shellQuote(sessionID)

	rctx, cancel := context.WithTimeout(ctx, readSessionTimeout)
	defer cancel()
	out, stderr, err := c.execCaptureOnClient(rctx, sshClient, cmd, nil)
	if err != nil {
		if rctx.Err() != nil {
			return nil, fmt.Errorf("runner: read-session timed out: %w", rctx.Err())
		}
		if isMissingBinaryExit(err) {
			return nil, ErrRunnerMissing
		}
		why := strings.TrimPrefix(strings.TrimSpace(string(stderr)), cliPrefix)
		if why == "" {
			why = "failed to read session"
		}
		return nil, fmt.Errorf("runner: read-session: %s", why)
	}
	var tr NativeTranscript
	if err := json.Unmarshal(out, &tr); err != nil {
		return nil, fmt.Errorf("runner: read-session: invalid response: %w", err)
	}
	return &tr, nil
}

// StopSessionProcess asks papaya-runner on target to cleanly interrupt a live
// terminal agent process/pane before importing its session.
func (c *SSHClient) StopSessionProcess(ctx context.Context, target Target, pid int, tmuxPane string) error {
	if _, err := c.EnsureBinary(ctx, target); err != nil {
		return err
	}
	sshClient, release, err := c.acquirer.Acquire(ctx, target)
	if err != nil {
		return err
	}
	defer release()

	cmd := c.runnerCmdPrefix() + " stop-session"
	if pid > 1 {
		cmd += " --pid " + strconv.Itoa(pid)
	}
	if tmuxPane != "" {
		cmd += " --pane " + shellQuote(tmuxPane)
	}
	rctx, cancel := context.WithTimeout(ctx, stopSessionTimeout)
	defer cancel()
	_, stderr, err := c.execCaptureOnClient(rctx, sshClient, cmd, nil)
	if err != nil {
		why := strings.TrimPrefix(strings.TrimSpace(string(stderr)), cliPrefix)
		if why == "" {
			why = err.Error()
		}
		return fmt.Errorf("runner: stop-session: %s", why)
	}
	return nil
}
