package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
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
		for _, l := range load(t, f) {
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
					switch sub {
					case "initialize":
						err = s.Initialize(agent.LaunchOptions{AppendSystemPrompt: dig(rec, "request", "appendSystemPrompt").(string)})
					case "interrupt":
						err = s.Interrupt()
					case "set_model":
						err = s.SetModel(dig(rec, "request", "model").(string))
					case "set_permission_mode":
						err = s.SetPermissionMode(papayaMode(dig(rec, "request", "mode").(string)))
					case "mcp_set_servers":
						err = s.SetMCPServers(map[string]agent.MCPServer{"papaya": {Type: "http", URL: "http://127.0.0.1:9/mcp", Headers: map[string]string{"Authorization": "Bearer [redacted]"}}})
					default:
						s.nextID++ // a request this adapter does not send (get_context_usage, mcp_status)
						goto apply
					}
					if err != nil {
						t.Fatalf("%s seq %d %s: %v", f, l.Seq, sub, err)
					}
					{
						w := c.take(t)
						// the first recording was made by an earlier script that
						// numbered its requests "r1"; the id is compared wherever
						// the recording uses this adapter's own scheme
						recID, _ := rec["request_id"].(string)
						if w.ID != w.Line["request_id"] {
							t.Errorf("%s seq %d %s: write id %q differs from the request id %v", f, l.Seq, sub, w.ID, w.Line["request_id"])
						}
						if strings.HasPrefix(recID, "h") && w.ID != recID {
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
					if err := s.Respond(native, r); err != nil {
						t.Fatalf("%s seq %d respond: %v", f, l.Seq, err)
					}
					w := c.take(t)
					if !reflect.DeepEqual(w.Line, rec) {
						t.Errorf("%s seq %d: response\n got %v\nwant %v", f, l.Seq, w.Line, rec)
					}
					checked["respond:"+fmt.Sprint(recResp["behavior"])]++
				}
			}
		apply:
			if _, err := s.Apply(l); err != nil {
				t.Fatal(err)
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
	for _, l := range load(t, file) {
		if _, err := s.Apply(l); err != nil {
			t.Fatal(err)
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

func isPermissionRequest(l runner.Line, m map[string]any) bool {
	return l.Src == runner.SrcAgent && m["type"] == "control_request" && dig(m, "request", "subtype") == "can_use_tool"
}

func agentLine(seq int64, v any) runner.Line {
	b, _ := json.Marshal(v)
	return runner.Line{Seq: seq, Time: 1_700_000_100_000 + seq, Src: runner.SrcAgent, Line: b}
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
			b, _ := json.Marshal(map[string]any{"event": "exit", "reason": "exit", "code": 1})
			return runner.Line{Seq: seq, Time: 1, Src: runner.SrcRunner, Line: b}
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
			ups, err := s.Apply(closer(seq+1, native))
			if err != nil {
				t.Fatal(err)
			}
			cancelled := false
			for _, u := range ups {
				if u.RequestCancelled == native {
					cancelled = true
				}
				if u.Item != nil && (u.Item.Status == agent.ItemWaiting || u.Item.Status == agent.ItemRunning) {
					t.Errorf("item %s left %s", u.Item.ID, u.Item.Status)
				}
			}
			if !cancelled {
				t.Errorf("the request was not reported cancelled: %+v", ups)
			}
			if err := s.Respond(native, agent.Response{Decision: agent.DecideAllow}); !errors.Is(err, ErrNoOpenRequest) {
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
	for _, bad := range []agent.Response{
		{Answers: map[string]string{"q": "a"}},
		{Decision: "approve"},
		{},
	} {
		if err := s.Respond(native, bad); err == nil {
			t.Errorf("Respond(%+v) was accepted", bad)
		}
	}
	if len(c.writes) != 0 {
		t.Fatalf("refused responses wrote %d lines", len(c.writes))
	}
	// This recording's suggestions include session-scoped ones: allowed, and
	// only those are sent back.
	if err := s.Respond(native, agent.Response{Decision: agent.DecideAllowSession}); err != nil {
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
	if err := s2.Respond(q, agent.Response{Decision: agent.DecideAllow}); err == nil {
		t.Error("a question accepted a bare allow")
	}
	var p string
	s3, c3, _ := feedUntil(t, "testdata/08-plan.ndjson", "t_shape", func(l runner.Line, m map[string]any) bool {
		if isPermissionRequest(l, m) {
			p = m["request_id"].(string)
			return true
		}
		return false
	})
	if err := s3.Respond(p, agent.Response{Decision: agent.DecideAllowSession}); err == nil {
		t.Error("a plan accepted allow_session")
	}
	if len(c2.writes)+len(c3.writes) != 0 {
		t.Error("refused responses wrote lines")
	}
}

// A control request the agent refuses is reported as a failure and changes
// nothing; a refused interrupt does not turn the turn's own ending into
// "interrupted".
func TestControlFailuresAreVisible(t *testing.T) {
	c := &capture{}
	s := newSession(agent.Thread{ID: "t_ctl"}, c)
	hub := func(seq int64, v any) runner.Line {
		b, _ := json.Marshal(v)
		return runner.Line{Seq: seq, Time: seq, Src: runner.SrcHub, Line: b}
	}
	mustApply := func(l runner.Line) []agent.Update {
		u, err := s.Apply(l)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	if err := s.SetPermissionMode(agent.ModeSupervised); err != nil {
		t.Fatal(err)
	}
	w := c.take(t)
	b, _ := json.Marshal(w.Line)
	mustApply(runner.Line{Seq: 1, Time: 1, Src: runner.SrcHub, Line: b})
	ups := mustApply(agentLine(2, map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": w.ID, "error": "mode is locked by policy"}}))
	if len(ups) != 1 || ups[0].Control == nil || ups[0].Control.OK || ups[0].Control.Subtype != "set_permission_mode" || !strings.Contains(ups[0].Control.Error, "locked") {
		t.Fatalf("a refused mode change must be one failed ControlOutcome and nothing else, got %+v", ups)
	}
	// a second response for the same id changes nothing
	if ups := mustApply(agentLine(3, map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": w.ID, "response": map[string]any{"mode": "default"}}})); len(ups) != 0 {
		t.Errorf("a late duplicate response produced %+v", ups)
	}

	mustApply(hub(4, map[string]any{"type": "user", "uuid": "u-1", "message": map[string]any{"role": "user", "content": "go"}}))
	if err := s.Interrupt(); err != nil {
		t.Fatal(err)
	}
	wi := c.take(t)
	bi, _ := json.Marshal(wi.Line)
	mustApply(runner.Line{Seq: 5, Time: 5, Src: runner.SrcHub, Line: bi})
	mustApply(agentLine(6, map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": wi.ID, "error": "nothing to interrupt"}}))
	end := mustApply(agentLine(7, map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": "done"}))
	last := end[len(end)-1]
	if last.TurnEnd == nil || last.TurnEnd.Status != agent.RunCompleted {
		t.Errorf("after a refused interrupt a successful turn must end completed, got %+v", last.TurnEnd)
	}
}

// After replaying a log, new commands continue the id sequence instead of
// reusing ids the runner has already seen.
func TestCommandIDsContinueAfterReplay(t *testing.T) {
	s, c, _ := feedUntil(t, "testdata/06-live-settings.ndjson", "t_ids", nil)
	if err := s.SetModel("opus"); err != nil {
		t.Fatal(err)
	}
	w := c.take(t)
	seen := map[string]bool{}
	for _, l := range load(t, "testdata/06-live-settings.ndjson") {
		if l.Src == runner.SrcHub {
			if id, ok := asMap(t, l.Line)["request_id"].(string); ok {
				seen[id] = true
			}
		}
	}
	if len(seen) < 5 {
		t.Fatalf("recording has only %d host requests", len(seen))
	}
	if seen[w.ID] {
		t.Errorf("new command reused id %s from the replayed log", w.ID)
	}
	if w.ID != fmt.Sprintf("h%d", len(seen)+1) {
		t.Errorf("new id %s, want h%d", w.ID, len(seen)+1)
	}
}

// The same agent ids in two threads, or in a later process of one thread,
// never produce the same item or request id.
func TestIDsAreScopedToThread(t *testing.T) {
	ids := func(thread string) map[string]bool {
		s := newSession(agent.Thread{ID: thread}, nopWriter{})
		out := map[string]bool{}
		for _, l := range load(t, "testdata/02-approve.ndjson") {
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
		"initialize": s.Initialize(agent.LaunchOptions{}),
		"start":      s.StartTurn(agent.TurnInput{MessageID: "u", Text: "x"}),
		"steer":      s.Steer(agent.TurnInput{MessageID: "u2", Text: "x"}),
		"interrupt":  s.Interrupt(),
		"model":      s.SetModel("opus"),
		"mode":       s.SetPermissionMode(agent.ModeAuto),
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
}
