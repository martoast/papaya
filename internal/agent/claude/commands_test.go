package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

type write struct {
	ID     string
	Line   map[string]any
	Redact []string
}

type capture struct {
	writes []write
	fail   error
}

func (c *capture) Write(id string, line json.RawMessage, redact []string) error {
	if c.fail != nil {
		return c.fail
	}
	var m map[string]any
	if err := json.Unmarshal(line, &m); err != nil {
		return err
	}
	c.writes = append(c.writes, write{id, m, redact})
	return nil
}

func (c *capture) take(t *testing.T) write {
	t.Helper()
	if len(c.writes) != 1 {
		t.Fatalf("want exactly one write, got %d", len(c.writes))
	}
	w := c.writes[0]
	c.writes = nil
	return w
}

func asMap(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func dig(m map[string]any, path ...string) any {
	var cur any = m
	for _, p := range path {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[p]
	}
	return cur
}

// TestCommandsReproduceRecordings walks every recorded session. At each line
// the host sent, it asks the session to produce that command itself and
// compares the result with what the real host sent, before applying the
// recorded line. So the command side is checked against the same real sessions
// as the reading side.
func TestCommandsReproduceRecordings(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.ndjson")
	checked := map[string]int{}
	for _, f := range files {
		c := &capture{}
		s := newSession(agent.Thread{ID: "t_cmd"}, c)
		stored := map[string]string{} // agent request id -> stored request id
		for _, l := range loadFor(t, f, "t_cmd") {
			if l.Src == runner.SrcHub {
				rec := asMap(t, l.Line)
				switch rec["type"] {
				case "user":
					in := agent.TurnInput{RunID: "r", MessageID: rec["uuid"].(string), Text: dig(rec, "message", "content").(string)}
					var err error
					if rec["priority"] == "next" {
						err = s.Steer(in)
					} else {
						err = s.StartTurn(in)
					}
					if err != nil {
						t.Fatalf("%s seq %d: %v", f, l.Seq, err)
					}
					w := c.take(t)
					if w.ID != in.MessageID {
						t.Errorf("%s seq %d: write id %q, want the message uuid", f, l.Seq, w.ID)
					}
					for _, k := range []string{"type", "uuid", "priority", "parent_tool_use_id"} {
						if !reflect.DeepEqual(w.Line[k], rec[k]) {
							t.Errorf("%s seq %d: user.%s = %v, recorded %v", f, l.Seq, k, w.Line[k], rec[k])
						}
					}
					if !reflect.DeepEqual(w.Line["message"], rec["message"]) {
						t.Errorf("%s seq %d: message differs", f, l.Seq)
					}
					checked["user"]++
				case "control_request":
					sub := dig(rec, "request", "subtype").(string)
					var err error
					id := l.ID
					switch sub {
					case "initialize":
						err = s.Initialize(id, agent.LaunchOptions{AppendSystemPrompt: dig(rec, "request", "appendSystemPrompt").(string)})
					case "interrupt":
						err = s.Interrupt(id)
					case "set_model":
						err = s.SetModel(id, dig(rec, "request", "model").(string))
					case "set_permission_mode":
						err = s.SetPermissionMode(id, papayaMode(dig(rec, "request", "mode").(string)))
					case "mcp_set_servers":
						err = s.SetMCPServers(id, map[string]agent.MCPServer{"papaya": {Type: "http", URL: "http://127.0.0.1:9/mcp", Headers: map[string]string{"Authorization": "Bearer [redacted]"}}})
					default:
						goto apply // a request this adapter does not send (get_context_usage, mcp_status)
					}
					if err != nil {
						t.Fatalf("%s seq %d %s: %v", f, l.Seq, sub, err)
					}
					{
						w := c.take(t)
						// the write id and the request id are both the id the caller
						// supplied (the outbox row's), here the recorded one
						if w.ID != id || w.Line["request_id"] != rec["request_id"] {
							t.Errorf("%s seq %d %s: id %q / %v, recorded %v", f, l.Seq, sub, w.ID, w.Line["request_id"], rec["request_id"])
						}
						if !reflect.DeepEqual(w.Line["request"], rec["request"]) {
							t.Errorf("%s seq %d %s: request = %v, recorded %v", f, l.Seq, sub, w.Line["request"], rec["request"])
						}
						if sub == "mcp_set_servers" && !reflect.DeepEqual(w.Redact, []string{"/request/servers/papaya/headers/Authorization"}) {
							t.Errorf("mcp_set_servers must redact the header, got %v", w.Redact)
						}
						checked[sub]++
					}
				case "control_response":
					native := dig(rec, "response", "request_id").(string)
					recResp := dig(rec, "response", "response").(map[string]any)
					r := agent.Response{Decision: agent.DecideAllow}
					if recResp["behavior"] == "deny" {
						r = agent.Response{Decision: agent.DecideDeny, Feedback: recResp["message"].(string)}
					} else if ans, ok := dig(recResp, "updatedInput", "answers").(map[string]any); ok {
						r = agent.Response{Answers: map[string]string{}}
						for k, v := range ans {
							r.Answers[k] = v.(string)
						}
					}
					if stored[native] == "" {
						t.Fatalf("%s seq %d: no stored id for agent request %s", f, l.Seq, native)
					}
					if err := s.Respond(stored[native], testProc, r); err != nil {
						t.Fatalf("%s seq %d respond: %v", f, l.Seq, err)
					}
					w := c.take(t)
					if w.ID != "resp:"+stored[native] {
						t.Errorf("%s seq %d: response write id %q is not derived from the stored request id", f, l.Seq, w.ID)
					}
					if !reflect.DeepEqual(w.Line, rec) {
						t.Errorf("%s seq %d: response\n got %v\nwant %v", f, l.Seq, w.Line, rec)
					}
					checked["respond:"+fmt.Sprint(recResp["behavior"])]++
				}
			}
		apply:
			ups, err := s.Apply(l)
			if err != nil {
				t.Fatal(err)
			}
			for _, u := range ups {
				if u.Request != nil && u.Request.Status == agent.ReqPending {
					stored[u.Request.NativeID] = u.Request.ID
				}
			}
			if len(c.writes) != 0 {
				t.Fatalf("%s seq %d: Apply wrote %d lines; reading must never write", f, l.Seq, len(c.writes))
			}
		}
	}
	for _, k := range []string{"user", "initialize", "interrupt", "set_model", "set_permission_mode", "mcp_set_servers", "respond:allow", "respond:deny"} {
		if checked[k] == 0 {
			t.Errorf("no recording exercised %s", k)
		}
	}
	t.Logf("commands checked against recordings: %v", checked)
}

// feedUntil replays a recording until stop returns true for a line (that line
// included) and returns the session and its writer.
func feedUntil(t *testing.T, file, thread string, stop func(runner.Line, map[string]any) bool) (*session, *capture, int64) {
	t.Helper()
	c := &capture{}
	s := newSession(agent.Thread{ID: thread}, c)
	var seq int64
	for _, l := range loadFor(t, file, thread) {
		ups, err := s.Apply(l)
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range ups {
			if u.Request != nil && u.Request.Status == agent.ReqPending {
				lastPending = u.Request.ID
			}
		}
		seq = l.Seq
		if stop != nil && stop(l, asMap(t, l.Line)) {
			return s, c, seq
		}
	}
	if stop != nil {
		t.Fatalf("%s: stop condition never met", file)
	}
	return s, c, seq
}

// lastPending is the stored id of the newest pending request seen by feedUntil.
var lastPending string

func isPermissionRequest(l runner.Line, m map[string]any) bool {
	return l.Src == runner.SrcAgent && m["type"] == "control_request" && dig(m, "request", "subtype") == "can_use_tool"
}

func agentLine(seq int64, v any) runner.Line {
	b, _ := json.Marshal(v)
	return runner.Line{Seq: seq, Time: 1_700_000_100_000 + seq, Src: runner.SrcAgent, Line: b, Proc: testProc}
}

// hubLine is a logged host line; written is the runner's record that it
// reached the agent.
func hubLine(seq int64, id string, v any) runner.Line {
	b, _ := json.Marshal(v)
	return runner.Line{Seq: seq, Time: 1_700_000_100_000 + seq, Src: runner.SrcHub, Line: b, ID: id, Proc: testProc}
}

func written(seq int64, id string) runner.Line {
	return runnerEvent(seq, runner.Event{Event: runner.EventWritten, ID: id, Proc: testProc})
}

// A request that was withdrawn, or whose turn or process ended, must not be
// answerable: Respond writes nothing.
func TestRespondRefusesClosedRequests(t *testing.T) {
	const rec = "testdata/02-approve.ndjson"
	cases := map[string]func(seq int64, native string) runner.Line{
		"withdrawn by the agent": func(seq int64, native string) runner.Line {
			return agentLine(seq, map[string]any{"type": "control_cancel_request", "request_id": native})
		},
		"turn ended": func(seq int64, native string) runner.Line {
			return agentLine(seq, map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": "x"})
		},
		"agent process exited": func(seq int64, native string) runner.Line {
			return runnerEvent(seq, runner.Event{Event: runner.EventExit, Proc: testProc, Reason: "exit", Code: 1})
		},
	}
	for name, closer := range cases {
		t.Run(name, func(t *testing.T) {
			var native string
			s, c, seq := feedUntil(t, rec, "t_stale", func(l runner.Line, m map[string]any) bool {
				if isPermissionRequest(l, m) {
					native = m["request_id"].(string)
					return true
				}
				return false
			})
			storedID := lastPending
			ups, err := s.Apply(closer(seq+1, native))
			if err != nil {
				t.Fatal(err)
			}
			cancelled := false
			for _, u := range ups {
				if u.RequestCancelled == storedID {
					cancelled = true
				}
				if u.Item != nil && (u.Item.Status == agent.ItemWaiting || u.Item.Status == agent.ItemRunning) {
					t.Errorf("item %s left %s", u.Item.ID, u.Item.Status)
				}
			}
			if !cancelled {
				t.Errorf("the request was not reported cancelled: %+v", ups)
			}
			if err := s.Respond(storedID, testProc, agent.Response{Decision: agent.DecideAllow}); !errors.Is(err, ErrNoOpenRequest) {
				t.Errorf("Respond = %v, want ErrNoOpenRequest", err)
			}
			if len(c.writes) != 0 {
				t.Errorf("Respond wrote %d lines for a closed request", len(c.writes))
			}
			if !s.IdleOK() && name != "withdrawn by the agent" {
				t.Errorf("session not idle after %s", name)
			}
		})
	}
}

// A decision that does not fit the request is refused without a write, and
// "always allow" exists only when the agent offered a session-scoped rule.
func TestRespondRejectsWrongShape(t *testing.T) {
	var native string
	s, c, _ := feedUntil(t, "testdata/02-approve.ndjson", "t_shape", func(l runner.Line, m map[string]any) bool {
		if isPermissionRequest(l, m) {
			native = m["request_id"].(string)
			return true
		}
		return false
	})
	id := lastPending
	_ = native
	for _, bad := range []agent.Response{
		{Answers: map[string]string{"q": "a"}},
		{Decision: "approve"},
		{},
	} {
		if err := s.Respond(id, testProc, bad); err == nil {
			t.Errorf("Respond(%+v) was accepted", bad)
		}
	}
	// the right request, named for another process: refused
	if err := s.Respond(id, "run0.9", agent.Response{Decision: agent.DecideAllow}); !errors.Is(err, ErrNoOpenRequest) {
		t.Errorf("a response for another process was accepted: %v", err)
	}
	if len(c.writes) != 0 {
		t.Fatalf("refused responses wrote %d lines", len(c.writes))
	}
	// This recording's suggestions include session-scoped ones: allowed, and
	// only those are sent back.
	if err := s.Respond(id, testProc, agent.Response{Decision: agent.DecideAllowSession}); err != nil {
		t.Fatalf("allow_session: %v", err)
	}
	w := c.take(t)
	perms, _ := dig(w.Line, "response", "response", "updatedPermissions").([]any)
	if len(perms) == 0 {
		t.Fatal("allow_session sent no permission update")
	}
	for _, p := range perms {
		if p.(map[string]any)["destination"] != "session" {
			t.Errorf("a non-session rule was sent: %v", p)
		}
	}

	var q string
	s2, c2, _ := feedUntil(t, "testdata/07-question.ndjson", "t_shape", func(l runner.Line, m map[string]any) bool {
		if isPermissionRequest(l, m) {
			q = m["request_id"].(string)
			return true
		}
		return false
	})
	_ = q
	qid := lastPending
	for name, bad := range map[string]agent.Response{
		"a bare allow":        {Decision: agent.DecideAllow},
		"answers with deny":   {Decision: agent.DecideDeny, Answers: map[string]string{"Which colour do you choose?": "Red"}},
		"answers with cancel": {Decision: agent.DecideCancel, Answers: map[string]string{"Which colour do you choose?": "Red"}},
		"answers with allow":  {Decision: agent.DecideAllow, Answers: map[string]string{"Which colour do you choose?": "Red"}},
		"nothing":             {},
	} {
		if err := s2.Respond(qid, testProc, bad); err == nil {
			t.Errorf("a question accepted %s", name)
		}
	}
	// refusing a question is a deny, never an allow
	if err := s2.Respond(qid, testProc, agent.Response{Decision: agent.DecideDeny}); err != nil {
		t.Fatalf("refusing a question: %v", err)
	}
	if got := dig(c2.take(t).Line, "response", "response", "behavior"); got != "deny" {
		t.Errorf("a refused question was sent as %v", got)
	}
	var p string
	s3, c3, _ := feedUntil(t, "testdata/08-plan.ndjson", "t_shape", func(l runner.Line, m map[string]any) bool {
		if isPermissionRequest(l, m) {
			p = m["request_id"].(string)
			return true
		}
		return false
	})
	_ = p
	pid := lastPending
	if err := s3.Respond(pid, testProc, agent.Response{Decision: agent.DecideAllowSession}); err == nil {
		t.Error("a plan accepted allow_session")
	}
	if len(c3.writes) != 0 {
		t.Error("a refused plan response wrote a line")
	}
	// cancelling a plan refuses it and stops the turn
	if err := s3.Respond(pid, testProc, agent.Response{Decision: agent.DecideCancel}); err != nil {
		t.Fatalf("cancelling a plan: %v", err)
	}
	pw := c3.take(t)
	if dig(pw.Line, "response", "response", "behavior") != "deny" || dig(pw.Line, "response", "response", "interrupt") != true {
		t.Errorf("a cancelled plan must be deny with interrupt, got %v", dig(pw.Line, "response", "response"))
	}
	if len(c2.writes)+len(c3.writes) != 0 {
		t.Error("refused responses wrote lines")
	}
}

// newLive returns a session with a running process.
func newLive(t *testing.T, thread string) (*session, *capture, func(runner.Line) []agent.Update) {
	t.Helper()
	c := &capture{}
	s := newSession(agent.Thread{ID: thread}, c)
	apply := func(l runner.Line) []agent.Update {
		u, err := s.Apply(l)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	apply(runnerEvent(1, runner.Event{Event: runner.EventStart, Proc: testProc}))
	return s, c, apply
}

// logAndWrite feeds the line the session just wrote back as a logged host
// line, and, when delivered is true, the runner's "written" record.
func logAndWrite(t *testing.T, c *capture, apply func(runner.Line) []agent.Update, seq int64, delivered bool) (write, []agent.Update) {
	t.Helper()
	w := c.take(t)
	ups := apply(hubLine(seq, w.ID, w.Line))
	if delivered {
		ups = append(ups, apply(written(seq+1, w.ID))...)
	}
	return w, ups
}

func turnEnd(ups []agent.Update) *agent.TurnEnd {
	for _, u := range ups {
		if u.TurnEnd != nil {
			return u.TurnEnd
		}
	}
	return nil
}

// A control request the agent refuses is reported as a failure and changes
// nothing; a success that does not name the mode is reported unverified.
func TestControlOutcomes(t *testing.T) {
	s, c, apply := newLive(t, "t_ctl")
	if err := s.SetPermissionMode("o_1", agent.ModeSupervised); err != nil {
		t.Fatal(err)
	}
	w, _ := logAndWrite(t, c, apply, 2, true)
	if w.ID != "o_1" || w.Line["request_id"] != "o_1" {
		t.Fatalf("the caller's id must be the write id and the request id, got %q / %v", w.ID, w.Line["request_id"])
	}
	ups := apply(agentLine(4, map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": "o_1", "error": "mode is locked by policy"}}))
	if len(ups) != 1 || ups[0].Control == nil || ups[0].Control.OK || ups[0].Control.Verified || ups[0].Control.Subtype != "set_permission_mode" || !strings.Contains(ups[0].Control.Error, "locked") {
		t.Fatalf("a refused mode change must be one failed ControlOutcome and nothing else, got %+v", ups)
	}
	if ups := apply(agentLine(5, map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": "o_1", "response": map[string]any{"mode": "default"}}})); len(ups) != 0 {
		t.Errorf("a late duplicate response produced %+v", ups)
	}

	// success without a recognised mode: OK, but not verified, and no mode change
	if err := s.SetPermissionMode("o_2", agent.ModeAuto); err != nil {
		t.Fatal(err)
	}
	logAndWrite(t, c, apply, 6, true)
	ups = apply(agentLine(8, map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": "o_2", "response": map[string]any{}}}))
	if len(ups) != 1 || ups[0].Control == nil || !ups[0].Control.OK || ups[0].Control.Verified {
		t.Fatalf("a success that names no mode must be OK and unverified with no mode update, got %+v", ups)
	}
	// success naming the mode: verified, and the mode is reported
	if err := s.SetPermissionMode("o_3", agent.ModeAuto); err != nil {
		t.Fatal(err)
	}
	logAndWrite(t, c, apply, 9, true)
	ups = apply(agentLine(11, map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": "o_3", "response": map[string]any{"mode": "auto"}}}))
	if len(ups) != 2 || !ups[0].Control.Verified || ups[1].Thread == nil || *ups[1].Thread.PermMode != agent.ModeAuto {
		t.Fatalf("a confirmed mode change: %+v", ups)
	}
	// "default" is never sent as a model id: it asks for the account's own
	// default (set_model with no model; threads/driver.go).
	if err := s.SetModel("o_4", "default"); err != nil || len(c.writes) != 1 || dig(c.writes[0].Line, "request", "model") != nil {
		t.Errorf("back to the default model: err %v, writes %q", err, c.writes)
	}
}

// How a turn ends is decided by what the agent confirmed, in order.
func TestInterruptOutcomes(t *testing.T) {
	user := func(id string) map[string]any {
		return map[string]any{"type": "user", "uuid": id, "message": map[string]any{"role": "user", "content": "go"}}
	}
	ok := func(id string) runner.Line {
		return agentLine(50, map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": id, "response": map[string]any{"still_queued": []any{}}}})
	}
	refused := func(id string) runner.Line {
		return agentLine(51, map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": id, "error": "nothing to interrupt"}})
	}
	result := func(subtype string, isErr bool) runner.Line {
		return agentLine(60, map[string]any{"type": "result", "subtype": subtype, "is_error": isErr, "result": "done"})
	}
	open := func(t *testing.T) (*session, *capture, func(runner.Line) []agent.Update) {
		s, c, apply := newLive(t, "t_int")
		apply(hubLine(2, "u-1", user("u-1")))
		apply(written(3, "u-1"))
		if err := s.Interrupt("o_i"); err != nil {
			t.Fatal(err)
		}
		logAndWrite(t, c, apply, 4, true)
		return s, c, apply
	}
	t.Run("confirmed, then the result", func(t *testing.T) {
		_, _, apply := open(t)
		apply(ok("o_i"))
		if e := turnEnd(apply(result("error_during_execution", true))); e == nil || e.Status != agent.RunInterrupted {
			t.Errorf("got %+v, want interrupted", e)
		}
	})
	t.Run("refused, then a successful result", func(t *testing.T) {
		_, _, apply := open(t)
		apply(refused("o_i"))
		if e := turnEnd(apply(result("success", false))); e == nil || e.Status != agent.RunCompleted {
			t.Errorf("got %+v, want completed", e)
		}
	})
	t.Run("a successful result arrives before the refusal", func(t *testing.T) {
		_, _, apply := open(t)
		if e := turnEnd(apply(result("success", false))); e == nil || e.Status != agent.RunCompleted {
			t.Errorf("got %+v, want completed: an unanswered interrupt must not relabel the turn", e)
		}
		if ups := apply(refused("o_i")); len(ups) != 1 || ups[0].Control == nil || ups[0].Control.OK {
			t.Errorf("the late refusal must still be reported: %+v", ups)
		}
	})
	t.Run("a late confirmation does not mark the next turn", func(t *testing.T) {
		_, _, apply := open(t)
		apply(result("success", false))
		apply(hubLine(70, "u-2", user("u-2")))
		apply(written(71, "u-2"))
		apply(ok("o_i")) // confirms the interrupt of the previous turn
		if e := turnEnd(apply(result("success", false))); e == nil || e.Status != agent.RunCompleted {
			t.Errorf("got %+v: an interrupt issued in one turn marked the next", e)
		}
	})
	t.Run("logged but never written", func(t *testing.T) {
		s, c, apply := newLive(t, "t_int2")
		apply(hubLine(2, "u-1", user("u-1")))
		apply(written(3, "u-1"))
		if err := s.Interrupt("o_i"); err != nil {
			t.Fatal(err)
		}
		logAndWrite(t, c, apply, 4, false) // logged only
		if e := turnEnd(apply(result("success", false))); e == nil || e.Status != agent.RunCompleted {
			t.Errorf("got %+v: an interrupt that never reached the agent ended the turn as interrupted", e)
		}
	})
}

// A response the hub logged is not a response the agent received. Until the
// runner reports it written the request stays pending; if the process ends
// first, the request is closed as cancelled, never as resolved.
func TestLoggedOnlyResponseIsNotDelivered(t *testing.T) {
	var native string
	s, c, seq := feedUntil(t, "testdata/02-approve.ndjson", "t_logged", func(l runner.Line, m map[string]any) bool {
		if isPermissionRequest(l, m) {
			native = m["request_id"].(string)
			return true
		}
		return false
	})
	id := lastPending
	if err := s.Respond(id, testProc, agent.Response{Decision: agent.DecideAllow}); err != nil {
		t.Fatal(err)
	}
	w := c.take(t)
	ups, _ := s.Apply(hubLine(seq+1, w.ID, w.Line))
	for _, u := range ups {
		if u.Request != nil || u.Item != nil || u.Run != nil {
			t.Fatalf("a logged-only response changed state: %+v", u)
		}
	}
	if s.byID[id] == nil || s.byID[id].Status != agent.ReqPending || s.requests[native] == nil {
		t.Fatal("the request is no longer pending after a logged-only response")
	}
	ups, _ = s.Apply(runnerEvent(seq+2, runner.Event{Event: runner.EventWriteFailed, ID: w.ID, Proc: testProc, Error: "broken pipe"}))
	if len(ups) != 0 {
		t.Errorf("write_failed alone produced %+v", ups)
	}
	ups, _ = s.Apply(runnerEvent(seq+3, runner.Event{Event: runner.EventExit, Proc: testProc, Reason: "write_failed", Code: -1}))
	cancelled, resolved := false, false
	for _, u := range ups {
		if u.RequestCancelled == id {
			cancelled = true
		}
		if u.Request != nil && u.Request.Status == agent.ReqResolved {
			resolved = true
		}
	}
	if !cancelled || resolved {
		t.Errorf("after the process ended the request must be cancelled and never resolved (cancelled=%v resolved=%v)", cancelled, resolved)
	}
	if e := turnEnd(ups); e == nil || e.Status != agent.RunFailed {
		t.Errorf("the open turn must end failed, got %+v", e)
	}
}

// The agent reuses its request ids. A decision made for an earlier request
// must never answer a later one that carries the same native id, in the same
// process or in a replacement process.
func TestOldDecisionCannotAnswerReplacement(t *testing.T) {
	req := func(tool string) map[string]any {
		return map[string]any{"type": "control_request", "request_id": "same", "request": map[string]any{"subtype": "can_use_tool", "tool_name": "Bash", "input": map[string]any{"command": tool}, "tool_use_id": "toolu_" + tool}}
	}
	pending := func(ups []agent.Update) string {
		for _, u := range ups {
			if u.Request != nil && u.Request.Status == agent.ReqPending {
				return u.Request.ID
			}
		}
		t.Fatal("no pending request")
		return ""
	}
	t.Run("same process", func(t *testing.T) {
		s, c, apply := newLive(t, "t_old")
		first := pending(apply(agentLine(10, req("one"))))
		apply(agentLine(11, map[string]any{"type": "control_cancel_request", "request_id": "same"}))
		second := pending(apply(agentLine(12, req("two"))))
		if first == second {
			t.Fatal("two requests share a stored id")
		}
		if err := s.Respond(first, testProc, agent.Response{Decision: agent.DecideAllow}); !errors.Is(err, ErrNoOpenRequest) {
			t.Errorf("the old decision was accepted: %v", err)
		}
		if len(c.writes) != 0 {
			t.Fatalf("the old decision wrote %d lines", len(c.writes))
		}
		if err := s.Respond(second, testProc, agent.Response{Decision: agent.DecideDeny}); err != nil {
			t.Fatal(err)
		}
		w := c.take(t)
		if w.ID != "resp:"+second || dig(w.Line, "response", "response", "toolUseID") != "toolu_two" {
			t.Errorf("the new decision did not answer the new request: %q %v", w.ID, w.Line)
		}
	})
	t.Run("replacement process", func(t *testing.T) {
		s, c, apply := newLive(t, "t_old2")
		first := pending(apply(agentLine(10, req("one"))))
		apply(runnerEvent(11, runner.Event{Event: runner.EventExit, Proc: testProc, Reason: "idle"}))
		if !s.IdleOK() {
			t.Error("not idle after the process ended")
		}
		apply(runnerEvent(12, runner.Event{Event: runner.EventStart, Proc: "run2.1"}))
		l := agentLine(13, req("two"))
		l.Proc = "run2.1"
		second := pending(apply(l))
		for _, proc := range []string{testProc, "run2.1"} {
			if err := s.Respond(first, proc, agent.Response{Decision: agent.DecideAllow}); !errors.Is(err, ErrNoOpenRequest) {
				t.Errorf("the old decision was accepted for process %s: %v", proc, err)
			}
		}
		if err := s.Respond(second, testProc, agent.Response{Decision: agent.DecideAllow}); !errors.Is(err, ErrNoOpenRequest) {
			t.Errorf("a decision naming the old process answered the new request: %v", err)
		}
		if len(c.writes) != 0 {
			t.Fatalf("refused decisions wrote %d lines", len(c.writes))
		}
		if err := s.Respond(second, "run2.1", agent.Response{Decision: agent.DecideAllow}); err != nil {
			t.Fatal(err)
		}
		c.take(t)
	})
}

// Command identity belongs to the caller (the outbox), never to a counter in
// the session: a command committed but not yet logged cannot collide with one
// issued after a replay.
func TestCommandIdentityIsTheCallers(t *testing.T) {
	s, c, _ := feedUntil(t, "testdata/06-live-settings.ndjson", "t_ids", nil)
	for _, id := range []string{"o_committed_not_logged", "o_next"} {
		if err := s.SetModel(id, "opus"); err != nil {
			t.Fatal(err)
		}
		w := c.take(t)
		if w.ID != id || w.Line["request_id"] != id {
			t.Errorf("id %q became write %q / request %v", id, w.ID, w.Line["request_id"])
		}
	}
	if err := s.Interrupt(""); err == nil || len(c.writes) != 0 {
		t.Error("a command without an id was written")
	}
}

// The same agent ids in two threads, or in a later process of one thread,
// never produce the same item or request id.
func TestIDsAreScopedToThread(t *testing.T) {
	ids := func(thread string) map[string]bool {
		s := newSession(agent.Thread{ID: thread}, nopWriter{})
		out := map[string]bool{}
		for _, l := range loadFor(t, "testdata/02-approve.ndjson", thread) {
			ups, _ := s.Apply(l)
			for _, u := range ups {
				if u.Item != nil {
					out[u.Item.ID] = true
				}
				if u.Request != nil {
					out[u.Request.ID] = true
				}
			}
		}
		return out
	}
	a, b := ids("t_a"), ids("t_b")
	if len(a) == 0 {
		t.Fatal("no ids")
	}
	for id := range a {
		if b[id] {
			t.Errorf("id %s appears in two threads", id)
		}
		if !strings.HasPrefix(id, "t_a/") {
			t.Errorf("id %s does not carry its thread", id)
		}
	}
	// the same native request id on two different lines of one thread
	s := newSession(agent.Thread{ID: "t_c"}, nopWriter{})
	req := map[string]any{"type": "control_request", "request_id": "same", "request": map[string]any{"subtype": "can_use_tool", "tool_name": "Bash", "input": map[string]any{"command": "x"}, "tool_use_id": "toolu_1"}}
	s.Apply(runnerEvent(1, runner.Event{Event: runner.EventStart, Proc: testProc}))
	u1, _ := s.Apply(agentLine(10, req))
	s.Apply(agentLine(11, map[string]any{"type": "control_cancel_request", "request_id": "same"}))
	u2, _ := s.Apply(agentLine(12, req))
	if u1[0].Request.ID == u2[0].Request.ID {
		t.Errorf("a reused native request id produced the same request id %s", u1[0].Request.ID)
	}
}

func TestLaunchSpec(t *testing.T) {
	a := Adapter{}
	th := agent.Thread{ID: "t1", Cwd: "/home/dev/work", NativeSessionID: "sid-1", PermMode: agent.ModeAuto, Model: "opus"}
	has := func(argv []string, flag, val string) bool {
		for i := range argv {
			if argv[i] == flag && (val == "" || (i+1 < len(argv) && argv[i+1] == val)) {
				return true
			}
		}
		return false
	}
	first, err := a.LaunchSpec(th, agent.LaunchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !has(first.Argv, "--session-id", "sid-1") || has(first.Argv, "--resume", "") {
		t.Errorf("first launch must pass --session-id only: %v", first.Argv)
	}
	if !has(first.Argv, "--permission-mode", "auto") || !has(first.Argv, "--permission-prompt-tool", "stdio") || !has(first.Argv, "--model", "opus") {
		t.Errorf("first launch argv: %v", first.Argv)
	}
	if has(first.Argv, "--allow-dangerously-skip-permissions", "") {
		t.Error("full access flag passed without authorization")
	}
	if first.Env["CLAUDE_CODE_ENTRYPOINT"] != "papaya" || first.Cwd != th.Cwd {
		t.Errorf("env/cwd: %v %s", first.Env, first.Cwd)
	}
	foundUnset := false
	for _, v := range first.UnsetEnv {
		if v == "CLAUDECODE" {
			foundUnset = true
		}
	}
	if !foundUnset {
		t.Error("CLAUDECODE is not unset")
	}
	th.NativeOpened = true
	again, _ := a.LaunchSpec(th, agent.LaunchOptions{})
	if !has(again.Argv, "--resume", "sid-1") || has(again.Argv, "--session-id", "") {
		t.Errorf("a thread with stored turns must pass --resume only: %v", again.Argv)
	}
	th.PermMode = agent.ModeFull
	if _, err := a.LaunchSpec(th, agent.LaunchOptions{}); err == nil {
		t.Error("full access launched without explicit authorization")
	}
	full, err := a.LaunchSpec(th, agent.LaunchOptions{AllowFullAccess: true})
	if err != nil || !has(full.Argv, "--allow-dangerously-skip-permissions", "") || !has(full.Argv, "--permission-mode", "bypassPermissions") {
		t.Errorf("authorized full access: %v %v", err, full.Argv)
	}
	for _, bad := range []agent.Thread{{ID: "x", Cwd: "/w"}, {ID: "x", NativeSessionID: "s"}, {ID: "x", Cwd: "/w", NativeSessionID: "s", PermMode: "root"}} {
		if _, err := a.LaunchSpec(bad, agent.LaunchOptions{}); err == nil {
			t.Errorf("LaunchSpec accepted %+v", bad)
		}
	}
}

func TestWriterFailureIsReturned(t *testing.T) {
	boom := errors.New("runner gone")
	s := newSession(agent.Thread{ID: "t"}, &capture{fail: boom})
	for name, err := range map[string]error{
		"initialize": s.Initialize("o1", agent.LaunchOptions{}),
		"start":      s.StartTurn(agent.TurnInput{MessageID: "u", Text: "x"}),
		"steer":      s.Steer(agent.TurnInput{MessageID: "u2", Text: "x"}),
		"interrupt":  s.Interrupt("o2"),
		"model":      s.SetModel("o3", "opus"),
		"mode":       s.SetPermissionMode("o4", agent.ModeAuto),
	} {
		if !errors.Is(err, boom) {
			t.Errorf("%s: %v, want the writer's error", name, err)
		}
	}
	if s.turnOpen {
		t.Error("a failed write changed session state")
	}
}

// Inline data is dropped, not the attachment, when the line would exceed the
// budget: the agent still gets the path.
func TestInlineBudget(t *testing.T) {
	c := &capture{}
	s := newSession(agent.Thread{ID: "t"}, c)
	big := make([]byte, 9<<20)
	att := func(n string) agent.SentAttachment {
		return agent.SentAttachment{AttachmentRef: agent.AttachmentRef{ID: n, Name: n + ".png", Mime: "image/png", Kind: "image"}, RemotePath: "/home/dev/att/" + n + ".png", Data: big}
	}
	if err := s.StartTurn(agent.TurnInput{MessageID: "u", Text: "look", Attachments: []agent.SentAttachment{att("a"), att("b"), att("c")}}); err != nil {
		t.Fatal(err)
	}
	w := c.take(t)
	raw, _ := json.Marshal(w.Line)
	if len(raw) > agent.MaxInlineEncodedSize {
		t.Errorf("line is %d bytes, over the %d budget", len(raw), agent.MaxInlineEncodedSize)
	}
	content := dig(w.Line, "message", "content").([]any)
	images, text := 0, ""
	for _, b := range content {
		bm := b.(map[string]any)
		if bm["type"] == "image" {
			images++
		} else {
			text = bm["text"].(string)
		}
	}
	if images != 1 {
		t.Errorf("%d images inline, want 1 (3 x 12 MB encoded against a 20 MB line)", images)
	}
	for _, n := range []string{"a", "b", "c"} {
		if !strings.Contains(text, "/home/dev/att/"+n+".png") {
			t.Errorf("attachment %s lost its path line", n)
		}
	}
	// text alone over the budget: refused, nothing written
	if err := s.StartTurn(agent.TurnInput{MessageID: "u2", Text: strings.Repeat("x", agent.MaxInlineEncodedSize+1)}); err == nil {
		t.Error("an over-budget text message was accepted")
	}
	if len(c.writes) != 0 {
		t.Error("an over-budget message was written")
	}
}

// The hub's form of an attachment message: an image travels as a placeholder
// the sender replaces, at a spot named by a redact pointer, ahead of the
// text (the Messages API image block verified in 02 section 2.1b); a file is
// a path line in the text. Nothing of the image's bytes is in the line.
func TestAttachmentLineWithPlaceholders(t *testing.T) {
	c := &capture{}
	s := newSession(agent.Thread{ID: "t"}, c)
	ph := agent.InlinePlaceholder("m1", "att1")
	in := agent.TurnInput{MessageID: "m1", Text: "what is this?", Attachments: []agent.SentAttachment{
		{AttachmentRef: agent.AttachmentRef{ID: "att1", Name: "shot.png", Mime: "image/png", Size: 3000, Kind: agent.AttachImage, Inline: true}, Placeholder: ph},
		{AttachmentRef: agent.AttachmentRef{ID: "att2", Name: "notes \"v2\".txt", Mime: "text/plain", Size: 12, Kind: agent.AttachFile}, RemotePath: "/home/dev/.local/state/papaya/attachments/t/att2-notes_v2_.txt"},
	}}
	if err := s.StartTurn(in); err != nil {
		t.Fatal(err)
	}
	w := c.take(t)
	if w.ID != "m1" || !slices.Equal(w.Redact, []string{"/message/content/0/source/data"}) {
		t.Fatalf("write %q, redact %v", w.ID, w.Redact)
	}
	want := map[string]any{
		"type": "user", "uuid": "m1", "parent_tool_use_id": nil,
		"message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": ph}},
			map[string]any{"type": "text", "text": "what is this?\n[Attached file \"notes \\\"v2\\\".txt\" is saved at: /home/dev/.local/state/papaya/attachments/t/att2-notes_v2_.txt]"},
		}},
	}
	if !reflect.DeepEqual(w.Line, want) {
		got, _ := json.Marshal(w.Line)
		exp, _ := json.Marshal(want)
		t.Fatalf("line\n got %s\nwant %s", got, exp)
	}

	// Images alone: no empty text block, which the Messages API refuses.
	if err := s.StartTurn(agent.TurnInput{MessageID: "m2", Attachments: in.Attachments[:1]}); err != nil {
		t.Fatal(err)
	}
	content := dig(c.take(t).Line, "message", "content").([]any)
	if len(content) != 1 || content[0].(map[string]any)["type"] != "image" {
		t.Fatalf("an image-only message: %v", content)
	}

	// An inline-only image cannot fall back to a path: over the budget, the
	// message is refused and nothing is written.
	huge := agent.SentAttachment{AttachmentRef: agent.AttachmentRef{ID: "att3", Name: "big.png", Mime: "image/png", Size: agent.MaxInlineEncodedSize, Kind: agent.AttachImage, Inline: true},
		Placeholder: agent.InlinePlaceholder("m3", "att3")}
	if err := s.StartTurn(agent.TurnInput{MessageID: "m3", Text: "x", Attachments: []agent.SentAttachment{huge}}); err == nil {
		t.Fatal("an over-budget inline image was accepted")
	}
	if len(c.writes) != 0 {
		t.Fatal("an over-budget message was written")
	}
}
