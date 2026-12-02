// Package runner is the frozen contract between the hub and papaya-runner
// (docs/chat/02-protocols.md section 2.2). Drafted by Neon, 2026-12-01.
// It imports nothing from Papaya.
package runner

import (
	"context"
	"encoding/json"
	"errors"
)

const (
	// MaxLineBytes is the maximum NDJSON line size read by both runner and hub.
	MaxLineBytes = 32 << 20

	// DefaultIdleCloseSec is the hub-hinted idle timeout when idle_ok is true.
	DefaultIdleCloseSec = 600

	// DefaultDetachedIdleSec is the runner's safety timeout when no hub is attached.
	DefaultDetachedIdleSec = 3600
)

var (
	// ErrReadOnly is returned by Conn.Write when a newer attach generation has
	// taken over writer ownership for this thread.
	ErrReadOnly = errors.New("runner: attach superseded by newer generation")

	// ErrStopped is returned when writing to a runner whose agent has exited.
	ErrStopped = errors.New("runner: agent is stopped")

	// ErrNotFound is returned when a thread directory does not exist on the machine.
	ErrNotFound = errors.New("runner: thread not found")
)

// State is the runner's view of the agent process.
type State string

const (
	StateRunning State = "running"
	StateIdle    State = "idle"
	StateStopped State = "stopped"
)

// LineSource identifies who produced a log line in events.<firstSeq>.ndjson.
type LineSource string

const (
	SrcAgent  LineSource = "agent"
	SrcHub    LineSource = "hub"
	SrcRunner LineSource = "runner"
)

// ScopeSpec configures optional Linux systemd user-scope resource limits.
type ScopeSpec struct {
	CPUWeight int    `json:"cpuWeight,omitempty"`
	MemoryMax string `json:"memoryMax,omitempty"` // "auto" or systemd size string
}

// Spec is passed as JSON on stdin to `papaya-runner start --thread <id> --spec -`.
type Spec struct {
	Thread          string            `json:"thread"`
	Agent           string            `json:"agent"` // "claude" | "codex"
	Argv            []string          `json:"argv"`
	Cwd             string            `json:"cwd"`
	Env             map[string]string `json:"env,omitempty"`
	UnsetEnv        []string          `json:"unsetEnv,omitempty"`
	IdleCloseSec    int               `json:"idleCloseSec,omitempty"`
	DetachedIdleSec int               `json:"detachedIdleSec,omitempty"`
	Scope           *ScopeSpec        `json:"scope,omitempty"`
}

// Line is one record in events.<firstSeq>.ndjson and in "line" frames.
type Line struct {
	Seq  int64           `json:"seq"`
	Time int64           `json:"t"` // unix milliseconds
	Src  LineSource      `json:"src"`
	Line json.RawMessage `json:"line"`
}

// RunnerFrame is a message sent from papaya-runner to the hub over attach stdout.
type RunnerFrame struct {
	Kind string `json:"k"` // "hello" | "line" | "synced" | "state" | "ack" | "tail" | "err" | "pong"

	// hello
	Runner   string `json:"runner,omitempty"`
	Thread   string `json:"thread,omitempty"`
	State    State  `json:"state,omitempty"`
	LastSeq  int64  `json:"lastSeq,omitempty"`
	AgentPID int    `json:"agentPid,omitempty"`

	// line / synced / ack
	Seq  int64           `json:"seq,omitempty"`
	Time int64           `json:"t,omitempty"`
	Src  LineSource      `json:"src,omitempty"`
	Line json.RawMessage `json:"line,omitempty"`

	// ack
	ID      string `json:"id,omitempty"`
	Deduped bool   `json:"deduped,omitempty"`

	// state
	Reason string `json:"reason,omitempty"` // "idle" | "exit" | "killed" | "detached_idle"
	Code   int    `json:"code,omitempty"`

	// tail: live file output asked for with a hub "tail" frame; never logged
	Offset int64  `json:"offset,omitempty"`
	Text   string `json:"text,omitempty"`

	// err
	Msg string `json:"msg,omitempty"`
}

// HubFrame is a message sent from the hub to papaya-runner over attach stdin.
type HubFrame struct {
	Kind string `json:"k"` // "attach" | "write" | "idle_ok" | "tail" | "untail" | "stop" | "ping"

	// attach
	Gen int64 `json:"gen,omitempty"`

	// write
	ID     string          `json:"id,omitempty"`
	Line   json.RawMessage `json:"line,omitempty"`
	Redact []string        `json:"redact,omitempty"` // JSON Pointer paths replaced with "[redacted]" in log

	// idle_ok
	V *bool `json:"v,omitempty"`

	// tail (ID names the subscription; untail carries only ID)
	Path string `json:"path,omitempty"`
	From int64  `json:"from,omitempty"`

	// stop
	Force bool `json:"force,omitempty"`
}

// ThreadInfo is one entry returned by `papaya-runner list`.
type ThreadInfo struct {
	Thread    string `json:"thread"`
	State     State  `json:"state"`
	LastSeq   int64  `json:"lastSeq"`
	AgentPID  int    `json:"agentPid,omitempty"`
	RunnerPID int    `json:"runnerPid,omitempty"`
	Agent     string `json:"agent,omitempty"`
	Cwd       string `json:"cwd,omitempty"`
	UpdatedAt int64  `json:"updatedAt,omitempty"` // unix milliseconds
}

// Conn is an attached stream to one thread's runner.
// Safe for concurrent Write/SetIdleOK/Stop with a single reader calling Next.
type Conn interface {
	// Hello returns the initial hello frame received when attach connected.
	Hello() RunnerFrame

	// Next blocks until the next runner frame arrives, ctx is cancelled, or the
	// stream closes (io.EOF on clean close).
	Next(ctx context.Context) (RunnerFrame, error)

	// Write sends a JSON line to the agent's stdin via the runner.
	// id is an idempotency key deduplicated by the runner.
	// redact lists JSON Pointer paths scrubbed before writing to events.*.ndjson.
	// Returns the sequence number assigned to the logged hub line.
	Write(ctx context.Context, id string, line json.RawMessage, redact []string) (int64, error)

	// SetIdleOK updates the hub's hint on whether idle-closing the agent is safe.
	SetIdleOK(ctx context.Context, ok bool) error

	// Tail follows a file on the machine from an offset; frames arrive from Next
	// with Kind "tail" and this id. Untail ends it.
	Tail(ctx context.Context, id, path string, from int64) error
	Untail(ctx context.Context, id string) error

	// Stop asks the runner to stop the agent (graceful, or immediate kill if force).
	Stop(ctx context.Context, force bool) error

	// Close detaches from the runner without stopping the agent.
	Close() error
}

// Target identifies a machine and SSH account to run commands on.
type Target struct {
	Host string
	User string
}

// Client manages papaya-runner instances on remote machines over SSH.
// Threads codes against this interface so unit tests can substitute a fake.
type Client interface {
	EnsureBinary(ctx context.Context, t Target) (version string, err error)
	Start(ctx context.Context, t Target, spec Spec) error
	Attach(ctx context.Context, t Target, threadID string, afterSeq int64, gen int64) (Conn, error)
	List(ctx context.Context, t Target) ([]ThreadInfo, error)
	Stop(ctx context.Context, t Target, threadID string, force bool) error
	RemoveState(ctx context.Context, t Target, threadID string) error
}
