package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/martoast/papaya/internal/runner"
)

// fakeRunners is a minimal runner.Client for these tests: one in-memory log
// per thread, an "agent" played by a script, and connections that replay the
// log and then follow it. It is a smaller copy of the thread manager's own
// test fake, which a test in this package cannot import.
type fakeRunners struct {
	mu      sync.Mutex
	threads map[string]*fakeLog
	script  func(line json.RawMessage) []json.RawMessage
	// unreachable: every call to the machine fails. calls records the
	// deletion's calls (stop, remove, list) as "<call> <thread>".
	unreachable bool
	calls       []string
	// received is every line written to an "agent", as it received it
	// (before redaction), in order.
	received []json.RawMessage
}

var errFakeUnreachable = errors.New("fake: machine unreachable")

func (r *fakeRunners) setUnreachable(v bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unreachable = v
}

func (r *fakeRunners) callsOf() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

type fakeLog struct {
	lines   []runner.Line
	proc    string
	procSeq int64
	starts  int
	written map[string]int64
	changed chan struct{}
}

func newFakeRunners(script func(json.RawMessage) []json.RawMessage) *fakeRunners {
	return &fakeRunners{threads: map[string]*fakeLog{}, script: script}
}

func (r *fakeRunners) log(id string) *fakeLog {
	l, ok := r.threads[id]
	if !ok {
		l = &fakeLog{written: map[string]int64{}, changed: make(chan struct{})}
		r.threads[id] = l
	}
	return l
}

func (l *fakeLog) append(line runner.Line) int64 {
	line.Seq = int64(len(l.lines)) + 1
	line.Time = 1_700_000_000_000 + line.Seq
	l.lines = append(l.lines, line)
	close(l.changed)
	l.changed = make(chan struct{})
	return line.Seq
}

func (l *fakeLog) event(ev runner.Event) int64 {
	b, _ := json.Marshal(ev)
	return l.append(runner.Line{Src: runner.SrcRunner, Line: b, Proc: ev.Proc})
}

func (r *fakeRunners) EnsureBinary(context.Context, runner.Target) (string, error) {
	return "fake", nil
}

func (r *fakeRunners) Start(_ context.Context, _ runner.Target, spec runner.Spec) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	l := r.log(spec.Thread)
	if l.proc != "" {
		return errors.New("fake: already running")
	}
	l.starts++
	l.proc = fmt.Sprintf("run1.%d", l.starts)
	l.procSeq = l.event(runner.Event{Event: runner.EventStart, Proc: l.proc})
	return nil
}

func (r *fakeRunners) Attach(_ context.Context, _ runner.Target, threadID string, afterSeq, _ int64) (runner.Conn, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unreachable {
		return nil, errFakeUnreachable
	}
	l, ok := r.threads[threadID]
	if !ok || len(l.lines) == 0 {
		return nil, runner.ErrNotFound
	}
	return &fakeConn{r: r, id: threadID, pos: afterSeq, closed: make(chan struct{})}, nil
}

func (r *fakeRunners) List(context.Context, runner.Target) ([]runner.ThreadInfo, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, "list")
	if r.unreachable {
		return nil, errFakeUnreachable
	}
	return nil, nil
}

func (r *fakeRunners) Stop(_ context.Context, _ runner.Target, id string, _ bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, "stop "+id)
	if r.unreachable {
		return errFakeUnreachable
	}
	return nil
}

func (r *fakeRunners) RemoveState(_ context.Context, _ runner.Target, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, "remove "+id)
	if r.unreachable {
		return errFakeUnreachable
	}
	return nil
}

type fakeConn struct {
	r      *fakeRunners
	id     string
	pos    int64
	synced bool
	closed chan struct{}
	once   sync.Once
}

func (c *fakeConn) Hello() runner.RunnerFrame {
	c.r.mu.Lock()
	defer c.r.mu.Unlock()
	l := c.r.log(c.id)
	return runner.RunnerFrame{Kind: "hello", Thread: c.id, LastSeq: int64(len(l.lines)), Proc: l.proc, LogID: "log-" + c.id, ProcSeq: l.procSeq}
}

func (c *fakeConn) Next(ctx context.Context) (runner.RunnerFrame, error) {
	for {
		c.r.mu.Lock()
		l := c.r.log(c.id)
		if c.pos < int64(len(l.lines)) {
			line := l.lines[c.pos]
			c.pos++
			c.r.mu.Unlock()
			return runner.RunnerFrame{Kind: "line", Seq: line.Seq, Time: line.Time, Src: line.Src, Line: line.Line, ID: line.ID, Proc: line.Proc}, nil
		}
		if !c.synced {
			c.synced = true
			c.r.mu.Unlock()
			return runner.RunnerFrame{Kind: "synced", Seq: c.pos}, nil
		}
		ch := l.changed
		c.r.mu.Unlock()
		select {
		case <-ch:
		case <-c.closed:
			return runner.RunnerFrame{}, errors.New("fake: closed")
		case <-ctx.Done():
			return runner.RunnerFrame{}, ctx.Err()
		}
	}
}

func (c *fakeConn) Write(_ context.Context, proc, id string, line json.RawMessage, redact []string) (int64, error) {
	c.r.mu.Lock()
	defer c.r.mu.Unlock()
	l := c.r.log(c.id)
	if seq, ok := l.written[id]; ok {
		return seq, nil
	}
	if l.proc == "" || proc != l.proc {
		return 0, runner.ErrStaleProcess
	}
	// The log keeps the line as the runner does: what redact names is
	// replaced; the agent gets it whole.
	c.r.received = append(c.r.received, bytes.Clone(line))
	seq := l.append(runner.Line{Src: runner.SrcHub, Line: redactPointers(line, redact), ID: id, Proc: proc})
	l.event(runner.Event{Event: runner.EventWritten, ID: id, Proc: proc})
	l.written[id] = seq
	if c.r.script != nil {
		for _, out := range c.r.script(line) {
			l.append(runner.Line{Src: runner.SrcAgent, Line: out, Proc: proc})
		}
	}
	return seq, nil
}

// emit appends lines from the agent of thread threadID, unprompted (a turn
// the agent begins by itself).
func (r *fakeRunners) emit(threadID string, lines ...json.RawMessage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	l := r.log(threadID)
	for _, out := range lines {
		l.append(runner.Line{Src: runner.SrcAgent, Line: out, Proc: l.proc})
	}
}

func (c *fakeConn) SetIdleOK(context.Context, bool, string, int64) error     { return nil }
func (c *fakeConn) Tail(context.Context, string, string, int64) error        { return nil }
func (c *fakeConn) Untail(context.Context, string) error                     { return nil }
func (c *fakeConn) MCPResult(context.Context, string, json.RawMessage) error { return nil }

func (c *fakeConn) Stop(context.Context, string, bool) error {
	c.r.mu.Lock()
	defer c.r.mu.Unlock()
	l := c.r.log(c.id)
	if l.proc != "" {
		l.event(runner.Event{Event: runner.EventExit, Proc: l.proc, Reason: "killed", Code: 137})
		l.proc, l.procSeq = "", 0
	}
	return nil
}

func (c *fakeConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

// redactPointers replaces the values at the JSON Pointer paths with
// "[redacted]", as papaya-runner does in its log (numeric segments index
// arrays). A path that does not resolve is left alone.
func redactPointers(line json.RawMessage, paths []string) json.RawMessage {
	if len(paths) == 0 {
		return bytes.Clone(line)
	}
	var doc any
	if json.Unmarshal(line, &doc) != nil {
		return bytes.Clone(line)
	}
	for _, p := range paths {
		segs := strings.Split(strings.TrimPrefix(p, "/"), "/")
		cur := doc
		for i, seg := range segs {
			last := i == len(segs)-1
			switch v := cur.(type) {
			case map[string]any:
				if last {
					if _, ok := v[seg]; ok {
						v[seg] = "[redacted]"
					}
				} else {
					cur = v[seg]
				}
			case []any:
				n, err := strconv.Atoi(seg)
				if err != nil || n < 0 || n >= len(v) {
					cur = nil
					continue
				}
				if last {
					v[n] = "[redacted]"
				} else {
					cur = v[n]
				}
			}
		}
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return bytes.Clone(line)
	}
	return out
}

func (r *fakeRunners) receivedLines() []json.RawMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]json.RawMessage(nil), r.received...)
}

func (r *fakeRunners) logLines(threadID string) []runner.Line {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]runner.Line(nil), r.log(threadID).lines...)
}

// ---- scripted agents ----

func jsonLine(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// askingAgent answers every control request with success. Every turn asks
// for permission to run a command and waits; the answer to it finishes the
// turn.
func askingAgent() func(json.RawMessage) []json.RawMessage {
	var mu sync.Mutex
	turns := 0
	pending := map[string]string{} // native request id -> user message uuid
	return func(line json.RawMessage) []json.RawMessage {
		var m struct {
			Type      string `json:"type"`
			UUID      string `json:"uuid"`
			RequestID string `json:"request_id"`
			Request   struct {
				Subtype string `json:"subtype"`
				Mode    string `json:"mode"`
			} `json:"request"`
			Response struct {
				RequestID string `json:"request_id"`
			} `json:"response"`
		}
		_ = json.Unmarshal(line, &m)
		mu.Lock()
		defer mu.Unlock()
		switch m.Type {
		case "control_request":
			resp := map[string]any{}
			if m.Request.Subtype == "set_permission_mode" {
				resp["mode"] = m.Request.Mode
			}
			return []json.RawMessage{jsonLine(map[string]any{"type": "control_response", "response": map[string]any{
				"subtype": "success", "request_id": m.RequestID, "response": resp}})}
		case "control_response":
			uuid, ok := pending[m.Response.RequestID]
			if !ok {
				return nil
			}
			delete(pending, m.Response.RequestID)
			return []json.RawMessage{
				jsonLine(map[string]any{"type": "assistant", "message": map[string]any{"id": "msg-" + uuid, "role": "assistant",
					"content": []any{map[string]any{"type": "text", "text": "done"}}}}),
				jsonLine(map[string]any{"type": "result", "subtype": "success", "result": "done", "user_message_uuid": uuid}),
			}
		case "user":
			turns++
			rid := fmt.Sprintf("r%d", turns)
			pending[rid] = m.UUID
			return []json.RawMessage{
				jsonLine(map[string]any{"type": "command_lifecycle", "command_uuid": m.UUID, "state": "started"}),
				jsonLine(map[string]any{"type": "control_request", "request_id": rid, "request": map[string]any{
					"subtype": "can_use_tool", "tool_name": "Bash", "input": map[string]any{"command": "ls"}, "tool_use_id": "tu" + rid}}),
			}
		}
		return nil
	}
}

// echoAgent answers every control request with success and finishes every
// turn at once with one line of text.
func echoAgent() func(json.RawMessage) []json.RawMessage {
	return func(line json.RawMessage) []json.RawMessage {
		var m struct {
			Type      string `json:"type"`
			UUID      string `json:"uuid"`
			RequestID string `json:"request_id"`
		}
		_ = json.Unmarshal(line, &m)
		switch m.Type {
		case "control_request":
			return []json.RawMessage{jsonLine(map[string]any{"type": "control_response", "response": map[string]any{
				"subtype": "success", "request_id": m.RequestID, "response": map[string]any{}}})}
		case "user":
			return []json.RawMessage{
				jsonLine(map[string]any{"type": "command_lifecycle", "command_uuid": m.UUID, "state": "started"}),
				jsonLine(map[string]any{"type": "assistant", "message": map[string]any{"id": "msg-" + m.UUID, "role": "assistant",
					"content": []any{map[string]any{"type": "text", "text": "done: " + m.UUID}}}}),
				jsonLine(map[string]any{"type": "result", "subtype": "success", "result": "done", "user_message_uuid": m.UUID}),
			}
		}
		return nil
	}
}
