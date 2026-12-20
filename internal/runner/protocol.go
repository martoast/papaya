// Package runner is the frozen contract between the hub and papaya-runner
// (docs/chat/02-protocols.md section 2.2). Drafted by Neon, 2026-12-01.
// It imports nothing from Papaya.
//
// Idle rule (12 R6): the runner closes an agent only when the last idle_ok hint
// it received was true and IdleCloseSec has passed since. With the last hint
// false, or none ever received, it never closes on its own.
//
// Write ids come from the hub's outbox (12 R1). The runner ignores an id it has
// already applied, including after its own restart, by reading ids back from
// its log.
package runner

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

const (
	// MaxLineBytes is the maximum NDJSON line size read by both runner and hub.
	MaxLineBytes = 32 << 20

	// DefaultIdleCloseSec is the hub-hinted idle timeout when idle_ok is true.
	DefaultIdleCloseSec = 600
)

var (
	// ErrReadOnly is returned by Conn.Write when a newer attach generation has
	// taken over writer ownership for this thread.
	ErrReadOnly = errors.New("runner: attach superseded by newer generation")

	// ErrStaleProcess is returned when a write names an agent process instance
	// that is no longer the running one.
	ErrStaleProcess = errors.New("runner: write is for an earlier agent process")

	// ErrClosing is returned when a write races an idle close (12 R6).
	ErrClosing = errors.New("runner: agent is closing")

	// ErrStopped is returned when writing to a runner whose agent has exited.
	ErrStopped = errors.New("runner: agent is stopped")

	// ErrNotFound is returned when papaya-runner ran on the machine, looked
	// for the thread's state directory and found it positively absent. Only
	// an answer of the runner binary itself gives it: a missing executable
	// is ErrRunnerMissing, a directory that could not be looked at is
	// ErrUninspectable.
	ErrNotFound = errors.New("runner: thread not found")

	// ErrUninspectable is returned when papaya-runner ran but could not tell
	// whether the thread's state directory exists (permission, I/O, a path
	// component that is not a directory): it proves nothing about processes.
	ErrUninspectable = errors.New("runner: thread state could not be inspected")

	// ErrRunnerMissing is returned when the papaya-runner executable is
	// missing on the machine or cannot be run there (the remote shell's exit
	// status 127 or 126). Nothing ran, so it proves nothing about the
	// thread's state or its processes.
	ErrRunnerMissing = errors.New("runner: papaya-runner is not installed or cannot run on the machine")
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
	Thread       string            `json:"thread"`
	Agent        string            `json:"agent"` // "claude" | "codex"
	Argv         []string          `json:"argv"`
	Cwd          string            `json:"cwd"`
	Env          map[string]string `json:"env,omitempty"`
	UnsetEnv     []string          `json:"unsetEnv,omitempty"`
	IdleCloseSec int               `json:"idleCloseSec,omitempty"`
	Scope        *ScopeSpec        `json:"scope,omitempty"`
	// CredSocket asks the runner to make a private credential socket for
	// this process before it starts and to replace CredSocketPlaceholder and
	// RunnerPlaceholder in Argv (cred.go). Old runners ignore it: the hub
	// must check the hello's Caps for CapCred before it relies on it.
	CredSocket bool `json:"credSocket,omitempty"`
	// AgentHomeKey, when set, makes the agent home (AgentHomePlaceholder)
	// <threadDir>/agent-home-<key> instead of agent-home, for a teammate's
	// own account (P1): Codex and Gemini keep their files there, and Claude
	// Code its config dir (settings, sessions), apart from the owner's.
	// It does not keep the sign-in from the machine's owner: the process
	// and its credential socket run as the owner's account, so the owner
	// and anything they run there could read it while the turn runs (the
	// teammate consents to that). Empty keeps the thread's own home, so
	// existing sessions still resume.
	AgentHomeKey string `json:"agentHomeKey,omitempty"`
	// CredPipeEnv, when set alongside CredSocket, asks the runner to pass the
	// first credential token over an inherited pipe fd (never in env/argv/disk)
	// and announce its fd number in this environment variable (e.g.
	// CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR).
	CredPipeEnv string `json:"credPipeEnv,omitempty"`
}

// Line is one record in events.<firstSeq>.ndjson and in "line" frames.
type Line struct {
	Seq  int64           `json:"seq"`
	Time int64           `json:"t"` // unix milliseconds
	Src  LineSource      `json:"src"`
	Line json.RawMessage `json:"line"`
	// ID is the write id, on hub lines. A hub line is the hub's intent, durably
	// logged; it has reached the agent only once an EventWritten with the same
	// ID follows (docs/chat/12-review-resolutions.md R1).
	ID string `json:"id,omitempty"`
	// Proc is the agent process instance the line belongs to: the one a hub
	// line was addressed to, or the one an agent line came from.
	Proc string `json:"proc,omitempty"`
}

// Runner events: the Line of a SrcRunner record decodes into Event.
const (
	EventStart       = "start"        // an agent process started: Proc
	EventExit        = "exit"         // it ended: Proc, Reason, Code, Stderr
	EventWritten     = "written"      // hub line ID was fully written to Proc's stdin; flushed before the ack
	EventWriteFailed = "write_failed" // the write of hub line ID failed or was partial; the process is then stopped
)

// Event is the payload of a runner-sourced line.
type Event struct {
	Event  string `json:"event"`
	Proc   string `json:"proc,omitempty"`
	ID     string `json:"id,omitempty"`
	Reason string `json:"reason,omitempty"` // exit: "idle" | "exit" | "killed" | "write_failed"
	Code   int    `json:"code,omitempty"`
	Stderr string `json:"stderr,omitempty"` // tail, capped
	Error  string `json:"error,omitempty"`
	// Exe is the agent executable a start record ran, as an absolute path
	// when the runner resolved a bare name (cmd/papaya-runner resolve.go).
	Exe string `json:"exe,omitempty"`
}

// RunnerFrame is a message sent from papaya-runner to the hub over attach stdout.
type RunnerFrame struct {
	Kind string `json:"k"` // "hello" | "line" | "synced" | "state" | "ack" | "tail" | "mcp_call" | "err" | "pong"

	// hello
	Runner   string `json:"runner,omitempty"`
	Thread   string `json:"thread,omitempty"`
	State    State  `json:"state,omitempty"`
	LastSeq  int64  `json:"lastSeq,omitempty"`
	AgentPID int    `json:"agentPid,omitempty"`
	// Proc is the agent process instance: "<runner start id>.<n>". The runner
	// start id is random per runner start, so it never repeats (12 R1). On a
	// "line" frame, ID and Proc are the logged line's own (runner.Line.ID and
	// Line.Proc).
	Proc string `json:"proc,omitempty"`
	// hello only. LogID is a random id made when the thread's log was created:
	// a different one means the log was lost or replaced and its sequence
	// numbers cannot be compared with stored ones. ProcSeq is the sequence of
	// the running process's start record (0 when no process runs): a consumer
	// that keeps no state of its own can rebuild it by replaying from there.
	LogID   string `json:"logId,omitempty"`
	ProcSeq int64  `json:"procSeq,omitempty"`
	// ResumeSeq is the sequence of the start record of the process that the
	// first line after the requested cursor belongs to (0 when there is no
	// such line, or it belongs to no process). A consumer that keeps no state
	// of its own must replay from ResumeSeq - 1 to interpret that line: the
	// adapter ignores lines of a process whose start it never saw, so resuming
	// in the middle of an ended process would lose its result or its exit.
	ResumeSeq int64 `json:"resumeSeq,omitempty"`
	// hello only. Caps lists what this runner can do beyond the base
	// contract (CapCred). Old runners send none.
	Caps []string `json:"caps,omitempty"`

	// line / synced / ack
	Seq  int64           `json:"seq,omitempty"`
	Time int64           `json:"t,omitempty"`
	Src  LineSource      `json:"src,omitempty"`
	Line json.RawMessage `json:"line,omitempty"`

	// ack
	ID      string `json:"id,omitempty"`
	Deduped bool   `json:"deduped,omitempty"`

	// state
	Reason string `json:"reason,omitempty"` // "idle" | "exit" | "killed"
	Code   int    `json:"code,omitempty"`

	// tail: live file output asked for with a hub "tail" frame; never logged
	Offset int64  `json:"offset,omitempty"`
	Text   string `json:"text,omitempty"`

	// mcp_call: the agent called a Papaya tool through `papaya-runner mcp`.
	// Payload is the JSON-RPC request; the hub answers with "mcp_result" and the
	// same ID. Never logged (docs/chat/12-review-resolutions.md T4).
	Payload json.RawMessage `json:"payload,omitempty"`

	// err
	Msg string `json:"msg,omitempty"`
}

// HubFrame is a message sent from the hub to papaya-runner over attach stdin.
type HubFrame struct {
	Kind string `json:"k"` // "attach" | "write" | "idle_ok" | "tail" | "untail" | "mcp_result" | "cred" | "stop" | "ping"

	// attach
	Gen int64 `json:"gen,omitempty"`

	// write. Proc names the agent process instance this line is for (12 R1);
	// the runner refuses a write for any other instance.
	Proc   string          `json:"proc,omitempty"`
	ID     string          `json:"id,omitempty"`
	Line   json.RawMessage `json:"line,omitempty"`
	Redact []string        `json:"redact,omitempty"` // JSON Pointer paths replaced with "[redacted]" in log

	// idle_ok: V is the hint; Proc and Seq say what the hub had seen when it
	// decided. The runner honours true only for the running process and only if
	// Seq is still its last sequence (12 R6).
	V   *bool `json:"v,omitempty"`
	Seq int64 `json:"seq,omitempty"`

	// tail (ID names the subscription; untail carries only ID)
	Path string `json:"path,omitempty"`
	From int64  `json:"from,omitempty"`

	// mcp_result (ID matches the mcp_call).
	// cred: Payload is a CredPayload for the running process Proc; the
	// runner answers with an ack or an err naming ID. A cred frame, its
	// payload and the token in it are never logged, on either side (cred.go).
	Payload json.RawMessage `json:"payload,omitempty"`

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
	// proc is the agent process instance the line is for; ErrStaleProcess if
	// the runner is on another one. An ack means durably logged and fully
	// written to that process's stdin, nothing more (12 R1).
	Write(ctx context.Context, proc string, id string, line json.RawMessage, redact []string) (int64, error)

	// SetIdleOK updates the hub's hint on whether idle-closing the agent is safe.
	SetIdleOK(ctx context.Context, ok bool, proc string, seq int64) error

	// Tail follows a file on the machine from an offset; frames arrive from Next
	// with Kind "tail" and this id. Untail ends it.
	Tail(ctx context.Context, id, path string, from int64) error
	Untail(ctx context.Context, id string) error

	// MCPResult answers an "mcp_call" frame received from Next.
	MCPResult(ctx context.Context, id string, payload json.RawMessage) error

	// Stop asks the runner to stop the agent (graceful, or immediate kill if force).
	// proc names the process to stop, as Write does: a stop meant for a
	// retired process must never reach the one that replaced it
	// (ErrStaleProcess). An empty proc stops whatever is running and is for
	// the person's own force stop only.
	Stop(ctx context.Context, proc string, force bool) error

	// Close detaches from the runner without stopping the agent.
	Close() error
}

// AgentSearchDirs are the places papaya-runner looks for the agent after
// PATH, "~/" meaning the account's HOME, in order (cmd/papaya-runner
// resolve.go). The hub's readiness probe looks in the same places.
var AgentSearchDirs = []string{"~/.local/bin", "~/bin", "~/.claude/local", "/usr/local/bin", "/opt/homebrew/bin"}

// AgentNotFound is what a person is told when the agent executable name is
// nowhere the runner looks.
func AgentNotFound(name string) string {
	return name + " was not found on this machine: looked in PATH and " + strings.Join(AgentSearchDirs, ", ") +
		". Install it, or put it on the PATH of a non-interactive SSH login"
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
	// Start starts the thread's runner and agent. If a runner for the thread
	// is already running with an agent process, Start changes nothing and
	// returns nil: the caller attaches and reads the process from hello.
	Start(ctx context.Context, t Target, spec Spec) error
	Attach(ctx context.Context, t Target, threadID string, afterSeq int64, gen int64) (Conn, error)
	List(ctx context.Context, t Target) ([]ThreadInfo, error)
	Stop(ctx context.Context, t Target, threadID string, force bool) error
	// RemoveState has papaya-runner remove the thread's state directory
	// (`papaya-runner remove`), which it does only once its own check finds
	// the thread's runner stopped and the agent's process group drained;
	// nil is that confirmation. ErrNotFound: the directory was already
	// absent; ErrUninspectable, ErrRunnerMissing, or any other error: nothing
	// is known to be removed.
	RemoveState(ctx context.Context, t Target, threadID string) error
}
