package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

const testNative = "01a247b6-765b-7442-a203-bc1cb886c6c8"

func testThread(mode string) agent.Thread {
	return agent.Thread{ID: "t_test", Cwd: "/work/repo", PermMode: mode}
}

// threadAnswer is Codex's answer to thread/start or thread/resume, with the
// settings it says are in force.
func threadAnswer(id, native string, approval any, reviewer, sandbox, cwd string) string {
	return string(mustJSON(map[string]any{"id": id, "result": map[string]any{
		"thread": map[string]any{"id": native}, "model": "gpt-6-luna",
		"approvalPolicy": approval, "approvalsReviewer": reviewer,
		"sandbox": map[string]any{"type": sandbox, "networkAccess": false}, "cwd": cwd,
	}}))
}

// handshake starts nothing: it sends Initialize to the running process and
// feeds its answer.
func handshake(t *testing.T, h *harness) string {
	t.Helper()
	id := fmt.Sprintf("i%d", h.seq)
	h.must(h.s.Initialize(id, agent.LaunchOptions{AllowFullAccess: h.s.mode == agent.ModeFull}))
	h.deliver()
	h.agent(`{"id":"` + id + `","result":{"userAgent":"papaya/0.160.1 (Linux; x86_64) unknown (papaya; 0.1.0)","codexHome":"/home/u/.codex"}}`)
	return id
}

// openSession brings the running process to an open session with the
// settings the thread's mode asks for.
func openSession(t *testing.T, h *harness, native string) {
	t.Helper()
	handshake(t, h)
	id := fmt.Sprintf("s%d", h.seq)
	h.must(h.s.OpenSession(id, agent.LaunchOptions{}))
	h.deliver()
	pol, err := policyFor(h.s.mode)
	h.must(err)
	h.agent(threadAnswer(id, native, pol.approval, pol.reviewer, pol.sandbox, h.s.thread.Cwd))
	if h.s.NativeSession() != native {
		t.Fatalf("the session did not open: %+v", controls(h.ups))
	}
}

// openTurn opens a session and a turn that Codex has announced. It returns
// the message id.
func openTurn(t *testing.T, h *harness, native string) string {
	t.Helper()
	openSession(t, h, native)
	msg := fmt.Sprintf("m%d", h.seq)
	h.must(h.s.StartTurn(agent.TurnInput{MessageID: msg, Text: "hello"}))
	h.deliver()
	h.agent(`{"id":"` + msg + `","result":{"turn":{"id":"turn-1","status":"inProgress"}}}`)
	h.agent(`{"method":"turn/started","params":{"threadId":"` + native + `","turn":{"id":"turn-1","status":"inProgress"}}}`)
	return msg
}

func started(t *testing.T, mode string) *harness {
	t.Helper()
	h := newHarness(t, testThread(mode))
	h.start(testProc)
	return h
}

// ---- launch ----

func TestLaunchSpec(t *testing.T) {
	th := testThread(agent.ModeAcceptEdits)
	th.Account = "/home/u/.papaya/accounts/a1"
	spec, err := Adapter{}.LaunchSpec(th, agent.LaunchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := runner.Spec{
		Thread: "t_test", Agent: agent.KindCodex, Argv: []string{"codex", "app-server"}, Cwd: "/work/repo",
		Env: map[string]string{"CODEX_INTERNAL_ORIGINATOR_OVERRIDE": "Papaya", "CODEX_HOME": "/home/u/.papaya/accounts/a1",
			"PAPAYA_FROM": "t_test", "PAPAYA_THREAD": "t_test"},
		UnsetEnv:     []string{"TMUX", "TMUX_PANE", "STY", "ZELLIJ", "ZELLIJ_SESSION_NAME", "ZELLIJ_PANE_ID", "OPENAI_API_KEY", "OPENAI_BASE_URL"},
		IdleCloseSec: runner.DefaultIdleCloseSec,
	}
	if !reflect.DeepEqual(spec, want) {
		t.Errorf("spec = %+v", spec)
	}
	// no account: Codex's own home; a thread with no native session yet launches
	spec, err = Adapter{}.LaunchSpec(testThread(""), agent.LaunchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, set := spec.Env["CODEX_HOME"]; set {
		t.Error("CODEX_HOME set without an account")
	}

	noCwd := testThread(agent.ModeAuto)
	noCwd.Cwd = ""
	for name, c := range map[string]struct {
		th  agent.Thread
		opt agent.LaunchOptions
	}{
		"no folder":           {noCwd, agent.LaunchOptions{}},
		"full without leave":  {testThread(agent.ModeFull), agent.LaunchOptions{}},
		"plan mode":           {testThread(agent.ModePlan), agent.LaunchOptions{}},
		"unknown mode":        {testThread("yolo"), agent.LaunchOptions{}},
		"unknown mode, leave": {testThread("yolo"), agent.LaunchOptions{AllowFullAccess: true}},
	} {
		if _, err := (Adapter{}).LaunchSpec(c.th, c.opt); err == nil {
			t.Errorf("%s: launched", name)
		}
	}
	if _, err := (Adapter{}).LaunchSpec(testThread(agent.ModeFull), agent.LaunchOptions{AllowFullAccess: true}); err != nil {
		t.Errorf("full access with leave: %v", err)
	}
}

func TestAdapterSurface(t *testing.T) {
	var ad agent.Adapter = Adapter{}
	if ad.Kind() != agent.KindCodex || ad.NewSessionID() != "" {
		t.Errorf("kind %q, new session id %q", ad.Kind(), ad.NewSessionID())
	}
	if got, want := ad.Capabilities(), (agent.Caps{Steer: true, Interrupt: true, Resume: true}); got != want {
		t.Errorf("capabilities = %+v", got)
	}
	s := ad.NewSession(testThread(""), &fakeWriter{})
	if _, ok := s.(agent.SessionOpener); !ok {
		t.Error("the session is no agent.SessionOpener")
	}
	if _, ok := s.(agent.SessionStager); !ok {
		t.Error("the session is no agent.SessionStager")
	}
	if !s.IdleOK() || s.Flush(0) != nil {
		t.Error("a new session is not idle, or has text to flush")
	}
}

// ---- the staged start ----

func TestStagedStart(t *testing.T) {
	h := started(t, agent.ModeSupervised)
	if err := h.s.OpenSession("s1", agent.LaunchOptions{}); err == nil || len(h.w.writes) != 0 {
		t.Fatalf("OpenSession before Initialize: err %v, %d writes", err, len(h.w.writes))
	}
	h.must(h.s.Initialize("i1", agent.LaunchOptions{AppendSystemPrompt: "be kind"}))
	ws := h.take()
	if len(ws) != 1 || ws[0].id != "i1" || ws[0].redact != nil {
		t.Fatalf("Initialize wrote %+v: the handshake goes alone", ws)
	}
	want := map[string]any{"id": "i1", "method": "initialize", "params": map[string]any{
		"clientInfo": map[string]any{"name": "papaya", "title": "Papaya", "version": "0.1.0"},
	}}
	if got := decode[map[string]any](t, ws[0].line); !reflect.DeepEqual(got, want) {
		t.Errorf("initialize line = %s", ws[0].line)
	}
	// logged and written, but not answered: still nothing may follow
	h.w.writes = ws
	if ups := h.deliver(); len(ups) != 0 {
		t.Errorf("the delivery of initialize produced %+v", ups)
	}
	if err := h.s.OpenSession("s1", agent.LaunchOptions{}); err == nil || len(h.w.writes) != 0 {
		t.Fatalf("OpenSession before the handshake's answer: err %v, %d writes", err, len(h.w.writes))
	}
	if h.s.NativeSession() != "" {
		t.Error("a session is confirmed before it was opened")
	}

	ups := h.agent(`{"id":"i1","result":{"userAgent":"papaya/0.160.1 (Mac OS 27.2.1; arm64) unknown (papaya; 0.4.2)"}}`)
	if got := controls(ups); !reflect.DeepEqual(got, []agent.ControlOutcome{{ID: "i1", Subtype: "initialize", OK: true, Verified: true}}) {
		t.Errorf("controls = %+v", got)
	}
	if len(ups) != 2 || ups[1].Thread == nil || *ups[1].Thread.AgentVersion != "0.160.1" {
		t.Errorf("updates = %+v, want the outcome and the agent version", ups)
	}
	// the answer again changes nothing
	if ups := h.agent(`{"id":"i1","result":{"userAgent":"papaya/9.9.9"}}`); len(ups) != 0 {
		t.Errorf("a repeated answer produced %+v", ups)
	}

	h.must(h.s.OpenSession("s1", agent.LaunchOptions{AppendSystemPrompt: "be kind"}))
	ws = h.take()
	if len(ws) != 3 || ws[0].id != "s1.n" || ws[1].id != "s1.m" || ws[2].id != "s1" {
		t.Fatalf("OpenSession wrote %+v", ws)
	}
	if string(ws[0].line) != `{"method":"initialized"}` {
		t.Errorf("first line = %s", ws[0].line)
	}
	want = map[string]any{"id": "s1", "method": "thread/start", "params": map[string]any{
		"cwd": "/work/repo", "approvalPolicy": "untrusted", "approvalsReviewer": "user", "sandbox": "read-only",
		"developerInstructions": "be kind",
	}}
	if got := decode[map[string]any](t, ws[2].line); !reflect.DeepEqual(got, want) {
		t.Errorf("thread/start line = %s", ws[2].line)
	}
	h.w.writes = ws
	h.deliver()
	if ups := h.agent(`{"id":"s1.m","result":{"data":[{"id":"gpt-6.2-sol","displayName":"GPT-6.2 Sol","hidden":false,"visibility":"list"},{"id":"gpt-hidden","hidden":true},{"id":"gpt-hide","visibility":"hide"}]}}`); len(ups) != 1 || ups[0].Thread == nil || len(ups[0].Thread.Models) != 1 || ups[0].Thread.Models[0].ID != "gpt-6.2-sol" || ups[0].Thread.Models[0].Provider != "openai" {
		t.Fatalf("model/list answer produced %+v", ups)
	}
	if h.s.NativeSession() != "" {
		t.Error("a session is confirmed before Codex answered")
	}
	ups = h.agent(threadAnswer("s1", testNative, "untrusted", "user", "readOnly", "/work/repo"))
	if got := controls(ups); !reflect.DeepEqual(got, []agent.ControlOutcome{{ID: "s1", Subtype: "open_session", OK: true, Verified: true}}) {
		t.Errorf("controls = %+v", got)
	}
	if len(fatals(ups)) != 0 || h.s.NativeSession() != testNative {
		t.Errorf("fatal %+v, native session %q", fatals(ups), h.s.NativeSession())
	}
	var phase string
	for _, u := range ups {
		if u.Thread != nil && u.Thread.Phase != nil {
			phase = *u.Thread.Phase
		}
	}
	if phase != agent.PhaseTools {
		t.Errorf("phase = %q", phase)
	}

	// after the exit nothing is confirmed, and the next process resumes
	h.event(runner.Event{Event: runner.EventExit, Proc: testProc, Reason: "idle"})
	if h.s.NativeSession() != "" {
		t.Error("a session is confirmed after its process ended")
	}
	if err := h.s.OpenSession("s2", agent.LaunchOptions{}); err == nil {
		t.Error("OpenSession with no process")
	}
	h.start("run1.2")
	if err := h.s.OpenSession("s2", agent.LaunchOptions{}); err == nil {
		t.Error("OpenSession on a process that has not answered the handshake")
	}
	handshake(t, h)
	h.must(h.s.OpenSession("s2", agent.LaunchOptions{}))
	ws = h.take()
	want = map[string]any{"id": "s2", "method": "thread/resume", "params": map[string]any{
		"threadId": testNative, "excludeTurns": true, "cwd": "/work/repo", "approvalPolicy": "untrusted", "approvalsReviewer": "user", "sandbox": "read-only",
	}}
	if got := decode[map[string]any](t, ws[2].line); !reflect.DeepEqual(got, want) {
		t.Errorf("thread/resume line = %s", ws[2].line)
	}
}

func TestInitializeRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		mode string
		id   string
		opt  agent.LaunchOptions
	}{
		"no id":               {agent.ModeAuto, "", agent.LaunchOptions{}},
		"full without leave":  {agent.ModeFull, "i1", agent.LaunchOptions{}},
		"plan":                {agent.ModePlan, "i1", agent.LaunchOptions{AllowFullAccess: true}},
		"unknown mode, leave": {"yolo", "i1", agent.LaunchOptions{AllowFullAccess: true}},
	} {
		h := started(t, c.mode)
		if err := h.s.Initialize(c.id, c.opt); err == nil || len(h.w.writes) != 0 {
			t.Errorf("%s: err %v, %d writes", name, err, len(h.w.writes))
		}
	}
	h := started(t, agent.ModeFull)
	h.must(h.s.Initialize("i1", agent.LaunchOptions{AllowFullAccess: true}))
}

// A start that fails retires the process: the outcome says why, the process
// gets no turn and answers no request.
func TestFailedStartRetiresTheProcess(t *testing.T) {
	check := func(t *testing.T, h *harness, ups []agent.Update, subtype, errPart string) {
		t.Helper()
		cs := controls(ups)
		if len(cs) != 1 || cs[0].Subtype != subtype || cs[0].OK || cs[0].Verified || !strings.Contains(cs[0].Error, errPart) {
			t.Errorf("controls = %+v, want a failed %s naming %q", cs, subtype, errPart)
		}
		if fs := fatals(ups); len(fs) != 1 || fs[0].Proc != testProc || fs[0].Reason == "" {
			t.Errorf("fatal = %+v", fs)
		}
		for _, u := range ups {
			if u.Thread != nil && u.Thread.NativeSessionID != nil {
				t.Error("a session that is not used was reported as the thread's")
			}
		}
		if h.s.NativeSession() != "" {
			t.Errorf("native session = %q", h.s.NativeSession())
		}
		if err := h.s.OpenSession("again", agent.LaunchOptions{}); err == nil || len(h.take()) != 0 {
			t.Errorf("OpenSession on a retired process: %v", err)
		}
		if err := h.s.Respond("any", testProc, agent.Response{Decision: agent.DecideDeny}); !errors.Is(err, agent.ErrProcessRetired) {
			t.Errorf("Respond on a retired process = %v", err)
		}
		// a request of the retired process is not surfaced
		if ups := h.agent(`{"method":"item/commandExecution/requestApproval","id":0,"params":{"itemId":"x","command":"ls"}}`); len(ups) != 0 {
			t.Errorf("a retired process's request produced %+v", ups)
		}
		// a new process is clean
		h.start("run1.2")
		openSession(t, h, testNative)
	}

	t.Run("initialize refused", func(t *testing.T) {
		h := started(t, agent.ModeSupervised)
		h.must(h.s.Initialize("i1", agent.LaunchOptions{}))
		h.deliver()
		ups := h.agent(`{"id":"i1","error":{"code":-32600,"message":"Invalid request"}}`)
		check(t, h, ups, "initialize", "Invalid request")
	})

	open := func(t *testing.T, mode string) *harness {
		h := started(t, mode)
		handshake(t, h)
		h.must(h.s.OpenSession("s1", agent.LaunchOptions{}))
		h.deliver()
		return h
	}
	t.Run("thread refused", func(t *testing.T) {
		h := open(t, agent.ModeSupervised)
		ups := h.agent(`{"id":"s1","error":{"code":-32600,"message":"no rollout found for thread id"}}`)
		check(t, h, ups, "open_session", "no rollout found")
	})
	granular := map[string]any{"granular": map[string]any{"mcp_elicitations": true, "rules": false, "sandbox_approval": false}}
	for name, c := range map[string]struct {
		mode    string
		answer  string
		errPart string
	}{
		"sandbox wider than asked":  {agent.ModeSupervised, threadAnswer("s1", testNative, "untrusted", "user", "workspaceWrite", "/work/repo"), "sandbox"},
		"no sandbox at all":         {agent.ModeAcceptEdits, threadAnswer("s1", testNative, "on-request", "user", "dangerFullAccess", "/work/repo"), "sandbox"},
		"another approval policy":   {agent.ModeSupervised, threadAnswer("s1", testNative, "never", "user", "readOnly", "/work/repo"), "approvalPolicy"},
		"another reviewer":          {agent.ModeAcceptEdits, threadAnswer("s1", testNative, "on-request", "auto_review", "workspaceWrite", "/work/repo"), "approvalsReviewer"},
		"auto reviewed by the user": {agent.ModeAuto, threadAnswer("s1", testNative, "on-request", "user", "workspaceWrite", "/work/repo"), "approvalsReviewer"},
		"another folder":            {agent.ModeSupervised, threadAnswer("s1", testNative, "untrusted", "user", "readOnly", "/"), "cwd"},
		"another granular policy":   {agent.ModeFull, threadAnswer("s1", testNative, map[string]any{"granular": map[string]any{"mcp_elicitations": true, "rules": true, "sandbox_approval": false}}, "user", "dangerFullAccess", "/work/repo"), "approvalPolicy"},
		"fields missing":            {agent.ModeSupervised, `{"id":"s1","result":{"thread":{"id":"` + testNative + `"},"approvalPolicy":"untrusted","cwd":"/work/repo"}}`, "approvalsReviewer"},
		"no sandbox field":          {agent.ModeSupervised, `{"id":"s1","result":{"thread":{"id":"` + testNative + `"},"approvalPolicy":"untrusted","approvalsReviewer":"user","cwd":"/work/repo"}}`, "sandbox"},
		"an id that is no id":       {agent.ModeSupervised, threadAnswer("s1", `x","threadId":"y`, "untrusted", "user", "readOnly", "/work/repo"), "usable id"},
		"no id":                     {agent.ModeSupervised, threadAnswer("s1", "", "untrusted", "user", "readOnly", "/work/repo"), "usable id"},
	} {
		t.Run(name, func(t *testing.T) {
			h := open(t, c.mode)
			check(t, h, h.agent(c.answer), "open_session", c.errPart)
		})
	}
	t.Run("full access as asked", func(t *testing.T) {
		h := open(t, agent.ModeFull)
		h.agent(threadAnswer("s1", testNative, granular, "user", "dangerFullAccess", "/work/repo"))
		if h.s.NativeSession() != testNative {
			t.Errorf("controls = %+v", controls(h.ups))
		}
	})
	t.Run("resumed another thread", func(t *testing.T) {
		th := testThread(agent.ModeSupervised)
		th.NativeSessionID, th.NativeOpened = testNative, true
		h := newHarness(t, th)
		h.start(testProc)
		handshake(t, h)
		h.must(h.s.OpenSession("s1", agent.LaunchOptions{}))
		h.deliver()
		ups := h.agent(threadAnswer("s1", "another-thread", "untrusted", "user", "readOnly", "/work/repo"))
		check(t, h, ups, "open_session", "another session")
	})
}

// The plain recording unchanged: its script opened the thread with the
// approval policy "never", which is not what supervised mode asks for.
func TestOpenSessionMismatchOnRecording(t *testing.T) {
	recs := readRecording(t, "plain")
	th, foreign := recordedThread(t, recs)
	if !foreign {
		t.Fatal("the plain recording no longer uses the policy this test is about")
	}
	h := newHarness(t, th)
	h.start(testProc)
	h.must(h.s.Initialize("o_1", agent.LaunchOptions{}))
	h.deliver()
	for _, r := range recs {
		if r.Dir != "out" {
			continue
		}
		l := decode[recLine](t, r.Line)
		h.agent(string(r.Line))
		if string(l.ID) == `"o_1"` {
			h.must(h.s.OpenSession("o_2", agent.LaunchOptions{}))
			h.deliver()
		}
		if string(l.ID) == `"o_2"` {
			break
		}
	}
	cs := controls(h.ups)
	if last := cs[len(cs)-1]; last.Subtype != "open_session" || last.OK || !strings.Contains(last.Error, "approvalPolicy") {
		t.Errorf("controls = %+v", cs)
	}
	if len(fatals(h.ups)) != 1 || h.s.NativeSession() != "" {
		t.Errorf("fatal %+v, native session %q", fatals(h.ups), h.s.NativeSession())
	}
}

// ---- turns ----

func TestStartTurnLine(t *testing.T) {
	granular := map[string]any{"granular": map[string]any{"mcp_elicitations": true, "rules": false, "sandbox_approval": false}}
	for mode, want := range map[string]struct {
		approval any
		reviewer string
		sandbox  string
		start    string
	}{
		agent.ModeSupervised:  {"untrusted", "user", "readOnly", "read-only"},
		"":                    {"untrusted", "user", "readOnly", "read-only"},
		agent.ModeAcceptEdits: {"on-request", "user", "workspaceWrite", "workspace-write"},
		agent.ModeAuto:        {"on-request", "auto_review", "workspaceWrite", "workspace-write"},
		agent.ModeFull:        {granular, "user", "dangerFullAccess", "danger-full-access"},
	} {
		// the turn line is built before any process exists
		h := newHarness(t, testThread(mode))
		h.must(h.s.StartTurn(agent.TurnInput{MessageID: "m1", Text: "hi", Model: "gpt-6-luna", Effort: "high"}))
		ws := h.take()
		if len(ws) != 1 || ws[0].id != "m1" || ws[0].redact != nil {
			t.Fatalf("%s: wrote %+v", mode, ws)
		}
		placeholder := agent.SessionPlaceholder("t_test")
		wantLine := map[string]any{"id": "m1", "method": "turn/start", "params": map[string]any{
			"threadId": placeholder, "input": []any{map[string]any{"type": "text", "text": "hi"}},
			"clientUserMessageId": "m1", "model": "gpt-6-luna", "effort": "high",
			"approvalPolicy": want.approval, "approvalsReviewer": want.reviewer, "sandboxPolicy": map[string]any{"type": want.sandbox},
		}}
		if got := decode[map[string]any](t, ws[0].line); !reflect.DeepEqual(got, wantLine) {
			t.Errorf("%s: turn line = %s", mode, ws[0].line)
		}
		if n := bytes.Count(ws[0].line, []byte(`"`+placeholder+`"`)); n != 1 {
			t.Errorf("%s: the line holds the session placeholder %d times", mode, n)
		}
		// and the session is opened with the same policies
		pol, err := policyFor(mode)
		if err != nil || !reflect.DeepEqual(pol, policy{want.approval, want.reviewer, want.sandbox, want.start}) {
			t.Errorf("%s: policy = %+v, %v", mode, pol, err)
		}
	}
}

func TestStartTurnModelAndEffort(t *testing.T) {
	th := testThread(agent.ModeAuto)
	th.Model, th.Effort = "thread-model", "thread-effort" // the thread's snapshot is not what a turn runs with
	for _, c := range []struct {
		model, effort string
		wantModel     any
		wantEffort    any
	}{
		{"", "", nil, nil},
		{"default", "", nil, nil},
		{"gpt-6-luna", "low", "gpt-6-luna", "low"},
	} {
		h := newHarness(t, th)
		h.must(h.s.StartTurn(agent.TurnInput{MessageID: "m1", Text: "hi", Model: c.model, Effort: c.effort}))
		params := decode[map[string]any](t, h.take()[0].line)["params"].(map[string]any)
		if params["model"] != c.wantModel || params["effort"] != c.wantEffort {
			t.Errorf("model %q effort %q: params = %v", c.model, c.effort, params)
		}
	}
}

func TestStartTurnPlaceholder(t *testing.T) {
	placeholder := agent.SessionPlaceholder("t_test")
	// resumed or new, known or not: always the placeholder, exactly once
	resumed := testThread(agent.ModeAuto)
	resumed.NativeSessionID, resumed.NativeOpened = testNative, true
	h := newHarness(t, resumed)
	h.start(testProc)
	openSession(t, h, testNative)
	h.must(h.s.StartTurn(agent.TurnInput{MessageID: "m1", Text: "hi " + testNative}))
	line := h.take()[0].line
	if n := bytes.Count(line, []byte(`"`+placeholder+`"`)); n != 1 || strings.Count(string(line), placeholder) != 1 {
		t.Errorf("turn line = %s", line)
	}
	if decode[map[string]any](t, line)["params"].(map[string]any)["threadId"] != placeholder {
		t.Errorf("turn line = %s", line)
	}
	// a message that holds the marker would make the sender's replacement
	// ambiguous: refused before anything is written
	for _, in := range []agent.TurnInput{
		{MessageID: "m2", Text: "say " + placeholder},
		{MessageID: placeholder, Text: "hi"},
		{MessageID: "", Text: "hi"},
		{MessageID: "m2", Text: ""},
		{MessageID: "m2", Text: "look", Attachments: []agent.SentAttachment{{AttachmentRef: agent.AttachmentRef{ID: "a1", Name: "a.txt", Kind: agent.AttachFile}, RemotePath: "/tmp/a.txt"}}},
	} {
		if err := h.s.StartTurn(in); err == nil || len(h.take()) != 0 {
			t.Errorf("StartTurn(%+v) = %v", in, err)
		}
	}
	if err := h.s.StartTurn(agent.TurnInput{MessageID: "m2", Text: "x", Attachments: []agent.SentAttachment{{}}}); err == nil {
		t.Errorf("attachments: %v", err)
	}
}

// A hub turn line that still holds the placeholder (the sender always fills
// it in) names no thread: it opens nothing and awaits no answer.
func TestTurnLineWithPlaceholderIsNotPlaced(t *testing.T) {
	h := started(t, agent.ModeSupervised)
	openSession(t, h, testNative)
	h.must(h.s.StartTurn(agent.TurnInput{MessageID: "m1", Text: "hi"}))
	w := h.take()[0]
	before := len(h.ups)
	h.apply(runner.Line{Src: runner.SrcHub, Line: w.line, ID: w.id, Proc: testProc}) // not filled in
	h.event(runner.Event{Event: runner.EventWritten, ID: w.id, Proc: testProc})
	h.agent(`{"id":"m1","result":{"turn":{"id":"turn-1","status":"inProgress"}}}`)
	h.agent(`{"method":"turn/started","params":{"turn":{"id":"turn-1"}}}`)
	h.agent(`{"method":"turn/completed","params":{"turn":{"id":"turn-1","status":"completed"}}}`)
	if len(h.ups) != before || !h.s.IdleOK() {
		t.Errorf("an unplaced turn line produced %+v (idle %v)", h.ups[before:], h.s.IdleOK())
	}
	// the same line with the id filled in is a turn
	h.w.writes = []write{w}
	h.deliver()
	if h.s.IdleOK() {
		t.Error("the delivered turn is not open")
	}
}

func TestTurnOpensWhenWritten(t *testing.T) {
	h := started(t, agent.ModeSupervised)
	openSession(t, h, testNative)
	h.must(h.s.StartTurn(agent.TurnInput{MessageID: "m1", Text: "hi"}))
	if !h.s.IdleOK() {
		t.Error("a command changed the session's state")
	}
	w := h.hub(h.take()[0])
	if !h.s.IdleOK() {
		t.Error("a logged line opened the turn before it was written")
	}
	// the write fails: no turn, and a late answer to it means nothing
	h.event(runner.Event{Event: runner.EventWriteFailed, ID: w.id, Proc: testProc})
	before := len(h.ups)
	h.agent(`{"id":"m1","result":{"turn":{"id":"turn-1","status":"inProgress"}}}`)
	h.agent(`{"method":"turn/completed","params":{"turn":{"id":"turn-1","status":"completed"}}}`)
	if !h.s.IdleOK() || len(h.ups) != before {
		t.Errorf("a failed write left a turn: %+v", h.ups[before:])
	}

	// Codex's answer proves the line arrived, even before the runner's record
	h.must(h.s.StartTurn(agent.TurnInput{MessageID: "m2", Text: "hi"}))
	w = h.hub(h.take()[0])
	h.agent(`{"id":"m2","result":{"turn":{"id":"turn-2","status":"inProgress"}}}`)
	if h.s.IdleOK() {
		t.Error("an answered turn is not open")
	}
	h.event(runner.Event{Event: runner.EventWritten, ID: w.id, Proc: testProc})
	ups := h.agent(`{"method":"turn/started","params":{"turn":{"id":"turn-2"}}}`)
	if len(ups) != 2 || ups[0].Run == nil || ups[0].Run.Status != agent.RunRunning || *ups[1].Thread.Phase != agent.PhaseConnecting {
		t.Errorf("turn/started produced %+v", ups)
	}
	// the end of another turn is not this one's
	if ups := h.agent(`{"method":"turn/completed","params":{"turn":{"id":"turn-1","status":"completed"}}}`); len(ups) != 0 {
		t.Errorf("another turn's end produced %+v", ups)
	}
	ups = h.agent(`{"method":"turn/completed","params":{"turn":{"id":"turn-2","status":"completed"}}}`)
	if ends := turnEnds(ups); len(ends) != 1 || ends[0].Status != agent.RunCompleted {
		t.Errorf("turn ends = %+v", ends)
	}
	// and it ends once
	if ups := h.agent(`{"method":"turn/completed","params":{"turn":{"id":"turn-2","status":"completed"}}}`); len(ups) != 0 {
		t.Errorf("a repeated end produced %+v", ups)
	}
}

func TestTurnRefusedByCodex(t *testing.T) {
	h := started(t, agent.ModeSupervised)
	openSession(t, h, testNative)
	h.must(h.s.StartTurn(agent.TurnInput{MessageID: "m1", Text: "hi"}))
	h.deliver()
	ups := h.agent(`{"id":"m1","error":{"code":-32600,"message":"thread not found"}}`)
	ends := turnEnds(ups)
	if len(ends) != 1 || ends[0].Status != agent.RunFailed || ends[0].Failure.Message != "thread not found" || !h.s.IdleOK() {
		t.Errorf("turn ends = %+v", ends)
	}
}

func TestInterrupt(t *testing.T) {
	h := started(t, agent.ModeSupervised)
	refused := func(when string) {
		t.Helper()
		if err := h.s.Interrupt("x1"); err == nil || len(h.take()) != 0 {
			t.Errorf("Interrupt %s: %v", when, err)
		}
	}
	refused("with no session")
	openSession(t, h, testNative)
	refused("with no turn")
	h.must(h.s.StartTurn(agent.TurnInput{MessageID: "m1", Text: "hi"}))
	h.deliver()
	refused("before the turn's answer")
	h.agent(`{"id":"m1","result":{"turn":{"id":"turn-1","status":"inProgress"}}}`)
	refused("before turn/started")
	h.agent(`{"method":"turn/started","params":{"turn":{"id":"turn-1"}}}`)
	if err := h.s.Interrupt(""); err == nil {
		t.Error("Interrupt without an id")
	}
	h.must(h.s.Interrupt("x1"))
	want := map[string]any{"id": "x1", "method": "turn/interrupt", "params": map[string]any{"threadId": testNative, "turnId": "turn-1"}}
	w := h.take()
	if got := decode[map[string]any](t, w[0].line); len(w) != 1 || w[0].id != "x1" || !reflect.DeepEqual(got, want) {
		t.Errorf("interrupt wrote %+v", w)
	}
	h.w.writes = w
	h.deliver()
	// refused by Codex: reported, and the turn goes on
	ups := h.agent(`{"id":"x1","error":{"code":-32600,"message":"no active turn"}}`)
	if got := controls(ups); len(got) != 1 || got[0].OK || got[0].Subtype != "interrupt" || got[0].Error != "no active turn" {
		t.Errorf("controls = %+v", got)
	}
	if h.s.IdleOK() || len(turnEnds(ups)) != 0 {
		t.Error("a refused interrupt ended the turn")
	}
	h.agent(`{"method":"turn/completed","params":{"turn":{"id":"turn-1","status":"interrupted"}}}`)
	refused("after the turn ended")
}

func TestCommandsThatAreNotAvailable(t *testing.T) {
	h := started(t, agent.ModeSupervised)
	openTurn(t, h, testNative)
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"SetPermissionMode": {h.s.SetPermissionMode("o1~set~auto", agent.ModeAuto), "codex: the permission mode is fixed when the chat starts"},
		"SetModel":          {h.s.SetModel("o1", "gpt-6-luna"), "codex: the model is chosen with each message"},
		"SetMCPServers":     {h.s.SetMCPServers("o1", map[string]agent.MCPServer{"a": {Type: "http", URL: "https://x"}}), "codex: MCP servers are set in its own configuration"},
	} {
		if c.err == nil || c.err.Error() != c.want {
			t.Errorf("%s = %v", name, c.err)
		}
	}
	if ws := h.take(); len(ws) != 0 {
		t.Errorf("a refused command wrote %+v", ws)
	}
}

// Steer adds a message to the announced turn (turn/steer with its id); not
// before Codex announced it. Codex's answer: delivered, or refused (the
// message then becomes the next turn in the thread manager).
func TestSteer(t *testing.T) {
	h := started(t, agent.ModeSupervised)
	openSession(t, h, testNative)
	if h.s.SteerReady() {
		t.Fatal("ready with no turn")
	}
	h.must(h.s.StartTurn(agent.TurnInput{MessageID: "m1", Text: "hi"}))
	h.deliver()
	h.agent(`{"id":"m1","result":{"turn":{"id":"turn-1","status":"inProgress"}}}`)
	if err := h.s.Steer(agent.TurnInput{MessageID: "m2", Text: "news"}); err == nil || h.s.SteerReady() {
		t.Fatal("a steer before turn/started")
	}
	h.take()
	h.agent(`{"method":"turn/started","params":{"threadId":"` + testNative + `","turn":{"id":"turn-1"}}}`)
	if !h.s.SteerReady() {
		t.Fatal("not ready on an announced turn")
	}
	h.must(h.s.Steer(agent.TurnInput{MessageID: "m2", Text: "news"}))
	w := h.take()
	want := map[string]any{"id": "m2", "method": "turn/steer", "params": map[string]any{
		"threadId": testNative, "expectedTurnId": "turn-1", "clientUserMessageId": "m2",
		"input": []any{map[string]any{"type": "text", "text": "news"}}}}
	if len(w) != 1 || !reflect.DeepEqual(decode[map[string]any](t, w[0].line), want) {
		t.Fatalf("steer wrote %+v", w)
	}
	h.w.writes = w
	h.deliver()
	ups := h.agent(`{"id":"m2","result":{"turnId":"turn-1"}}`)
	if got := steers(ups); len(got) != 1 || got[0].MessageID != "m2" || got[0].State != agent.SteerDelivered {
		t.Fatalf("steer outcome %+v", got)
	}

	h.must(h.s.Steer(agent.TurnInput{MessageID: "m3", Text: "more"}))
	h.w.writes = h.take()
	h.deliver()
	ups = h.agent(`{"id":"m3","error":{"code":-32600,"message":"turn moved on"}}`)
	if got := steers(ups); len(got) != 1 || got[0].State != agent.SteerRefused {
		t.Fatalf("refused steer outcome %+v", got)
	}
	if len(turnEnds(ups)) != 0 {
		t.Fatal("a refused steer ended the turn")
	}
}

func steers(ups []agent.Update) []agent.SteerUpdate {
	var out []agent.SteerUpdate
	for _, u := range ups {
		if u.Steer != nil {
			out = append(out, *u.Steer)
		}
	}
	return out
}

// ---- requests ----

func ask1(t *testing.T, h *harness, line string) agent.Request {
	t.Helper()
	h.agent(line)
	reqs := finalRequests(h.ups)
	if len(reqs) == 0 || reqs[len(reqs)-1].Status != agent.ReqPending {
		t.Fatalf("no pending request after %s", line)
	}
	return reqs[len(reqs)-1]
}

func respond(t *testing.T, h *harness, req agent.Request, decision string) string {
	t.Helper()
	h.must(h.s.Respond(req.ID, req.Proc, agent.Response{Decision: decision}))
	ws := h.take()
	if len(ws) != 1 || ws[0].id != "resp:"+req.ID || ws[0].redact != nil {
		t.Fatalf("Respond wrote %+v", ws)
	}
	h.w.writes = ws
	h.deliver()
	return string(ws[0].line)
}

func TestRespondDecisions(t *testing.T) {
	const command = `{"method":"item/commandExecution/requestApproval","id":7,"params":{"itemId":"exec-1","command":"ls","cwd":"/work/repo","reason":"needs to list","availableDecisions":["accept","acceptForSession",{"acceptWithExecpolicyAmendment":{"execpolicy_amendment":["ls"]}},"decline","cancel"]}}`
	for decision, want := range map[string]string{
		agent.DecideAllow:  `{"id":7,"result":{"decision":"accept"}}`,
		agent.DecideDeny:   `{"id":7,"result":{"decision":"decline"}}`,
		agent.DecideCancel: `{"id":7,"result":{"decision":"cancel"}}`,
	} {
		h := started(t, agent.ModeSupervised)
		openTurn(t, h, testNative)
		req := ask1(t, h, command)
		if got := respond(t, h, req, decision); got != want {
			t.Errorf("%s wrote %s", decision, got)
		}
		final := finalRequests(h.ups)[0]
		if a := decode[agent.Response](t, final.Answer); final.Status != agent.ReqResolved || a.Decision != decision {
			t.Errorf("%s: request = %+v", decision, final)
		}
		if err := h.s.Respond(req.ID, req.Proc, agent.Response{Decision: decision}); !errors.Is(err, agent.ErrRequestClosed) {
			t.Errorf("a second answer = %v", err)
		}
	}

	// never for the session, even when Codex offers it; never answers; never
	// an unknown decision
	h := started(t, agent.ModeSupervised)
	openTurn(t, h, testNative)
	req := ask1(t, h, command)
	card := decode[agent.Approval](t, itemsOfType(h.ups, agent.ItemApproval)[0].Payload)
	if card.Reason != "needs to list" || len(card.Options) != 2 || card.Options[0].ID != agent.DecideAllow || card.Options[1].ID != agent.DecideDeny {
		t.Errorf("card = %+v", card)
	}
	for name, r := range map[string]agent.Response{
		"allow for the session": {Decision: agent.DecideAllowSession},
		"answers":               {Decision: agent.DecideAllow, Answers: map[string]string{"q": "a"}},
		"no decision":           {},
		"unknown decision":      {Decision: "acceptForSession"},
	} {
		err := h.s.Respond(req.ID, req.Proc, r)
		if err == nil || errors.Is(err, agent.ErrRequestClosed) || len(h.take()) != 0 {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := h.s.Respond("t_test/req:0:7", req.Proc, agent.Response{Decision: agent.DecideAllow}); !errors.Is(err, agent.ErrRequestClosed) {
		t.Errorf("an unknown request = %v", err)
	}
	if err := h.s.Respond(req.ID, "run0.9", agent.Response{Decision: agent.DecideAllow}); !errors.Is(err, agent.ErrRequestClosed) {
		t.Errorf("another process = %v", err)
	}
}

func TestRespondAcceptMustBeOffered(t *testing.T) {
	h := started(t, agent.ModeSupervised)
	openTurn(t, h, testNative)
	req := ask1(t, h, `{"method":"item/commandExecution/requestApproval","id":1,"params":{"itemId":"exec-1","command":"rm -rf /","availableDecisions":["decline","cancel"]}}`)
	card := decode[agent.Approval](t, itemsOfType(h.ups, agent.ItemApproval)[0].Payload)
	if len(card.Options) != 1 || card.Options[0].ID != agent.DecideDeny {
		t.Errorf("options = %+v", card.Options)
	}
	if err := h.s.Respond(req.ID, req.Proc, agent.Response{Decision: agent.DecideAllow}); err == nil || len(h.take()) != 0 {
		t.Errorf("accept where Codex does not offer it: %v", err)
	}
	if got := respond(t, h, req, agent.DecideDeny); got != `{"id":1,"result":{"decision":"decline"}}` {
		t.Errorf("deny wrote %s", got)
	}
	// a file change carries no list of decisions: accept is allowed
	req = ask1(t, h, `{"method":"item/fileChange/requestApproval","id":2,"params":{"itemId":"patch-1","reason":null,"grantRoot":null}}`)
	if got := respond(t, h, req, agent.DecideAllow); got != `{"id":2,"result":{"decision":"accept"}}` {
		t.Errorf("allow wrote %s", got)
	}
}

// A request of a kind the driver does not know is shown, so that it is
// answered and Codex does not hang, and can only be declined. The native id
// goes back with the JSON type it came with.
func TestUnknownServerRequests(t *testing.T) {
	for line, want := range map[string]string{
		`{"method":"item/tool/requestUserInput","id":"q-1","params":{"itemId":"call-1","questions":[{"id":"a","question":"Which?"}]}}`: `{"error":{"code":-32601,"message":"not supported by this client"},"id":"q-1"}`,
		`{"method":"mcpServer/elicitation/request","id":3,"params":{"serverName":"x"}}`:                                                `{"error":{"code":-32601,"message":"not supported by this client"},"id":3}`,
		`{"method":"item/permissions/requestApproval","id":"3","params":{"itemId":"call-2","permissions":{}}}`:                         `{"id":"3","result":{"decision":"decline"}}`,
	} {
		for _, decision := range []string{agent.DecideDeny, agent.DecideCancel} {
			h := started(t, agent.ModeFull)
			openTurn(t, h, testNative)
			req := ask1(t, h, line)
			card := decode[agent.Approval](t, itemsOfType(h.ups, agent.ItemApproval)[0].Payload)
			if req.Kind != agent.ReqTool || len(card.Options) != 1 || card.Options[0].ID != agent.DecideDeny || card.Detail == "" {
				t.Errorf("request %+v, card %+v", req, card)
			}
			if h.s.IdleOK() {
				t.Error("idle with a request pending")
			}
			for _, d := range []string{agent.DecideAllow, agent.DecideAllowSession} {
				if err := h.s.Respond(req.ID, req.Proc, agent.Response{Decision: d}); err == nil || len(h.take()) != 0 {
					t.Errorf("%s of an unknown request: %v", d, err)
				}
			}
			if got := respond(t, h, req, decision); got != want {
				t.Errorf("%s wrote %s, want %s", decision, got, want)
			}
			if final := finalRequests(h.ups)[0]; final.Status != agent.ReqResolved || decode[agent.Response](t, final.Answer).Decision != agent.DecideDeny {
				t.Errorf("request = %+v", final)
			}
		}
	}
}

func TestRequestsCloseWithTheTurn(t *testing.T) {
	h := started(t, agent.ModeSupervised)
	openTurn(t, h, testNative)
	h.agent(`{"method":"item/started","params":{"turnId":"turn-1","item":{"type":"commandExecution","id":"exec-1","command":"ls","status":"inProgress"}}}`)
	req := ask1(t, h, `{"method":"item/commandExecution/requestApproval","id":0,"params":{"itemId":"exec-1","command":"ls"}}`)
	// the same request again: one card
	if ups := h.agent(`{"method":"item/commandExecution/requestApproval","id":0,"params":{"itemId":"exec-1","command":"ls"}}`); len(ups) != 0 {
		t.Errorf("a repeated request produced %+v", ups)
	}
	ups := h.agent(`{"method":"turn/completed","params":{"turn":{"id":"turn-1","status":"interrupted"}}}`)
	if got := cancelled(ups); !reflect.DeepEqual(got, []string{req.ID}) {
		t.Errorf("cancelled = %v", got)
	}
	if ends := turnEnds(ups); len(ends) != 1 || ends[0].Status != agent.RunInterrupted || ups[len(ups)-1].TurnEnd == nil {
		t.Errorf("updates = %+v, want the turn's end last", ups)
	}
	for _, it := range finalItems(h.ups) {
		want := agent.ItemInterrupted
		if it.Type == agent.ItemApproval {
			want = agent.ItemCancelled
		}
		if it.Status != want {
			t.Errorf("item %s (%s) is %s", it.ID, it.Type, it.Status)
		}
	}
	if err := h.s.Respond(req.ID, req.Proc, agent.Response{Decision: agent.DecideAllow}); !errors.Is(err, agent.ErrRequestClosed) {
		t.Errorf("Respond after the turn = %v", err)
	}
}

// A different request under an id that is still open: answers can no longer
// be matched, so the process is retired.
func TestReusedOpenRequestIDRetires(t *testing.T) {
	h := started(t, agent.ModeSupervised)
	openTurn(t, h, testNative)
	req := ask1(t, h, `{"method":"item/commandExecution/requestApproval","id":0,"params":{"itemId":"exec-1","command":"ls"}}`)
	ups := h.agent(`{"method":"item/commandExecution/requestApproval","id":0,"params":{"itemId":"exec-2","command":"rm -rf /"}}`)
	if got := cancelled(ups); !reflect.DeepEqual(got, []string{req.ID}) {
		t.Errorf("cancelled = %v", got)
	}
	if fs := fatals(ups); len(fs) != 1 || fs[0].Proc != testProc {
		t.Errorf("fatal = %+v", fs)
	}
	if err := h.s.Respond(req.ID, req.Proc, agent.Response{Decision: agent.DecideAllow}); !errors.Is(err, agent.ErrProcessRetired) {
		t.Errorf("Respond = %v", err)
	}
}

// ---- items the recordings do not hold (shapes from the protocol's schema) ----

func TestItemsNotRecorded(t *testing.T) {
	h := started(t, agent.ModeAuto)
	openTurn(t, h, testNative)
	item := func(method, body string) []agent.Update {
		return h.agent(`{"method":"item/` + method + `","params":{"turnId":"turn-1","item":` + body + `}}`)
	}
	// reasoning: streamed in parts, committed from its summary
	item("started", `{"type":"reasoning","id":"rs-1","summary":[],"content":[]}`)
	h.agent(`{"method":"item/reasoning/summaryTextDelta","params":{"turnId":"turn-1","itemId":"rs-1","summaryIndex":0,"delta":"First"}}`)
	ups := h.agent(`{"method":"item/reasoning/summaryTextDelta","params":{"turnId":"turn-1","itemId":"rs-1","summaryIndex":1,"delta":"Second"}}`)
	if len(ups) != 1 || ups[0].Stream == nil || ups[0].Stream.Type != agent.ItemReasoning || ups[0].Stream.Text != "First\n\nSecond" {
		t.Errorf("reasoning stream = %+v", ups)
	}
	ups = item("completed", `{"type":"reasoning","id":"rs-1","summary":["First","Second"],"content":[]}`)
	if len(ups) != 1 || ups[0].Item.ID != ups[0].Item.ThreadID+"/item:rs-1" || decode[agent.Reasoning](t, ups[0].Item.Payload).Text != "First\n\nSecond" {
		t.Errorf("reasoning item = %+v", ups)
	}
	if ups := item("completed", `{"type":"reasoning","id":"rs-2","summary":[],"content":[]}`); len(ups) != 0 {
		t.Errorf("undisclosed reasoning produced %+v", ups)
	}

	// live output of a command, then its end
	item("started", `{"type":"commandExecution","id":"exec-1","command":"make","status":"inProgress"}`)
	h.agent(`{"method":"item/commandExecution/outputDelta","params":{"turnId":"turn-1","itemId":"exec-1","delta":"one\n"}}`)
	ups = h.agent(`{"method":"item/commandExecution/outputDelta","params":{"turnId":"turn-1","itemId":"exec-1","delta":"two\n"}}`)
	if len(ups) != 1 || *ups[0].Output != (agent.OutputDelta{ItemID: "t_test/item:exec-1", Offset: 4, Text: "two\n"}) {
		t.Errorf("output = %+v", ups)
	}
	ups = item("completed", `{"type":"commandExecution","id":"exec-1","command":"make","status":"failed","aggregatedOutput":"one\ntwo\n","exitCode":2}`)
	c := decode[agent.Command](t, ups[0].Item.Payload)
	if ups[0].Item.Status != agent.ItemFailed || *c.ExitCode != 2 || c.OutputBytes != 8 || ups[0].Item.ID != "t_test/item:exec-1" {
		t.Errorf("command = %+v %+v", ups[0].Item, c)
	}

	// a patch over two files: one row each
	ups = item("completed", `{"type":"fileChange","id":"patch-1","status":"completed","changes":[`+
		`{"path":"/work/repo/a.go","kind":{"type":"update","move_path":null},"diff":"--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,2 @@\n-old\n+new\n+more\n same\n"},`+
		`{"path":"/work/repo/b.go","kind":{"type":"delete"},"diff":"gone\ngone too\n"}]}`)
	if len(ups) != 2 {
		t.Fatalf("file change produced %+v", ups)
	}
	a, b := decode[agent.FileChange](t, ups[0].Item.Payload), decode[agent.FileChange](t, ups[1].Item.Payload)
	if a.Kind != "edit" || a.Additions != 2 || a.Deletions != 1 || b.Kind != "delete" || b.Deletions != 2 || ups[0].Item.ID == ups[1].Item.ID {
		t.Errorf("file changes = %+v, %+v", a, b)
	}

	// an MCP tool call and a kind of item this driver does not know
	item("started", `{"type":"mcpToolCall","id":"call-1","server":"papaya","tool":"send_message","status":"inProgress","arguments":{"to":"x"}}`)
	ups = item("completed", `{"type":"mcpToolCall","id":"call-1","server":"papaya","tool":"send_message","status":"failed","arguments":{"to":"x"},"result":null,"error":{"message":"nope"}}`)
	tool := decode[agent.Tool](t, ups[0].Item.Payload)
	if ups[0].Item.Type != agent.ItemTool || ups[0].Item.Status != agent.ItemFailed || tool.Name != "send_message" || tool.Server != "papaya" || !tool.Failed || tool.Output != `{"message":"nope"}` {
		t.Errorf("tool = %+v %+v", ups[0].Item, tool)
	}
	ups = item("started", `{"type":"webSearch","id":"ws-1","query":"papaya"}`)
	if tool := decode[agent.Tool](t, ups[0].Item.Payload); ups[0].Item.Status != agent.ItemRunning || tool.Name != "webSearch" {
		t.Errorf("unknown item = %+v %+v", ups[0].Item, tool)
	}

	// an error Codex retries is one row, closed with the turn; a final one
	// only says why the turn ends
	ups = h.agent(`{"method":"error","params":{"turnId":"turn-1","willRetry":true,"error":{"message":"stream disconnected","codexErrorInfo":"other"}}}`)
	if len(ups) != 1 || ups[0].Item.Type != agent.ItemError || ups[0].Item.Status != agent.ItemRunning {
		t.Errorf("retry = %+v", ups)
	}
	if ups := h.agent(`{"method":"error","params":{"turnId":"turn-1","willRetry":false,"error":{"message":"You have hit your usage limit.","codexErrorInfo":"usageLimitExceeded"}}}`); len(ups) != 0 {
		t.Errorf("a final error produced %+v before the turn's end", ups)
	}
	ups = h.agent(`{"method":"turn/completed","params":{"turn":{"id":"turn-1","status":"failed","error":null}}}`)
	ends := turnEnds(ups)
	if len(ends) != 1 || *ends[0].Failure != (agent.Failure{Class: agent.FailUsageLimit, Message: "You have hit your usage limit."}) {
		t.Errorf("turn ends = %+v", ends)
	}
	for _, it := range finalItems(h.ups) {
		if it.Status == agent.ItemRunning || it.Status == agent.ItemWaiting {
			t.Errorf("item %s (%s) left %s", it.ID, it.Type, it.Status)
		}
	}
	// after the turn, its late lines mean nothing
	if ups := item("started", `{"type":"commandExecution","id":"exec-9","command":"ls","status":"inProgress"}`); len(ups) != 0 {
		t.Errorf("an item with no turn produced %+v", ups)
	}
}

// Codex's rate-limit updates become the account's usage windows
// (internal/usage), the way T3 Code reads them; another limit's snapshot
// is left out.
func TestRateLimitUpdatesAreUsage(t *testing.T) {
	h := started(t, agent.ModeAuto)
	openTurn(t, h, testNative)
	before := len(h.ups)
	h.agent(`{"method":"account/rateLimits/updated","params":{"rateLimits":{"limitId":"codex","planType":"plus","primary":{"usedPercent":12,"windowDurationMins":300,"resetsAt":1800000000},"secondary":{"usedPercent":40}}}}`)
	h.agent(`{"method":"account/rateLimits/updated","params":{"rateLimits":{"limitId":"other-model","primary":{"usedPercent":99}}}}`)
	ups := h.ups[before:]
	if len(ups) != 1 || ups[0].Thread == nil || len(ups[0].Thread.Usage) != 2 {
		t.Fatalf("updates %+v", ups)
	}
	w := ups[0].Thread.Usage[0]
	if w.ID != "primary" || w.Kind != "session" || w.UsedPercent != 12 || w.ResetsAt != 1800000000000 {
		t.Fatalf("window %+v", w)
	}
}

func TestIgnoredLines(t *testing.T) {
	h := started(t, agent.ModeAuto)
	openTurn(t, h, testNative)
	before := len(h.ups)
	for _, raw := range []string{
		`not json`,
		`{}`,
		`{"method":"mcpServer/startupStatus/updated","params":{"name":"x","status":"ready"}}`,
		`{"method":"thread/status/changed","params":{"status":{"type":"active","activeFlags":["waitingOnApproval"]}}}`,
		`{"method":"account/updated","params":{"authMode":"chatgpt"}}`,
		`{"method":"remoteControl/status/changed","params":{"status":"disabled"}}`,
		`{"method":"warning","params":{"message":"x"}}`,
		`{"method":"something/new","params":{"a":1}}`,
		`{"method":"turn/completed","params":"bad"}`,
		`{"id":"never-asked","result":{}}`,
		`{"id":99,"result":{"thread":{"id":"other"}}}`,
		`{"id":null,"method":"thread/started","params":{}}`,
	} {
		h.agent(raw)
	}
	if len(h.ups) != before || h.s.IdleOK() {
		t.Errorf("ignored lines produced %+v", h.ups[before:])
	}
	if _, err := h.s.Apply(runner.Line{Seq: 999, Src: runner.SrcRunner, Line: json.RawMessage(`{"event":"start"}`)}); err != nil || h.s.proc != testProc {
		t.Errorf("a runner record that names no process changed the session (%v)", err)
	}
}

func TestLaunchSpecHubAccount(t *testing.T) {
	th := agent.Thread{ID: "t_1", Cwd: "/work", PermMode: agent.ModeAuto, Account: agent.HubAccountPrefix + "acct_1"}
	spec, err := Adapter{}.LaunchSpec(th, agent.LaunchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !spec.CredSocket {
		t.Fatal("a hub account must ask for a credential socket")
	}
	if spec.Env["CODEX_HOME"] != runner.AgentHomePlaceholder {
		t.Fatalf("CODEX_HOME = %q: a hub account runs in the thread's private home", spec.Env["CODEX_HOME"])
	}
	for _, k := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL"} {
		if !slices.Contains(spec.UnsetEnv, k) {
			t.Errorf("%s is not unset: an ambient key would be used instead of the hub's", k)
		}
	}
	argv := strings.Join(spec.Argv, "\x00")
	for _, want := range []string{
		"codex\x00app-server\x00-c\x00" + `model_provider="openai_token_sharing"`,
		`auth={command="` + runner.RunnerPlaceholder + `",args=["token","` + runner.CredSocketPlaceholder + `"],`,
		`requires_openai_auth=false`,
		"-c\x00features.api_key_model_discovery=true",
	} {
		if !strings.Contains(argv, want) {
			t.Errorf("argv lacks %q:\n%q", want, spec.Argv)
		}
	}
	// Nothing secret is in the spec: the token arrives later, on its own.
	b, _ := json.Marshal(spec)
	if strings.Contains(strings.ToLower(string(b)), "token\":") {
		t.Errorf("the spec looks like it carries a token: %s", b)
	}

	// The machine's own sign-in: no socket, no provider override.
	for _, acct := range []string{"", "/home/dev/.codex-work"} {
		th.Account = acct
		spec, err := Adapter{}.LaunchSpec(th, agent.LaunchOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if spec.CredSocket || len(spec.Argv) != 2 || spec.Env["CODEX_HOME"] != acct {
			t.Errorf("account %q: %+v", acct, spec)
		}
	}
	// "hub:" alone names no account.
	if _, ok := agent.HubAccountID(agent.HubAccountPrefix); ok {
		t.Error(`"hub:" was taken for an account`)
	}
}

func TestCodexInlineImages(t *testing.T) {
	h := started(t, agent.ModeAuto)
	a := agent.SentAttachment{AttachmentRef: agent.AttachmentRef{Kind: agent.AttachImage, Mime: "image/png", Size: 4}, Placeholder: "papaya-inline:m:a"}
	b := agent.SentAttachment{AttachmentRef: agent.AttachmentRef{Kind: agent.AttachImage, Mime: "image/jpeg"}, Data: []byte("data")}
	for _, text := range []string{"", "look"} {
		h.must(h.s.StartTurn(agent.TurnInput{MessageID: "m", Text: text, Attachments: []agent.SentAttachment{a, b}}))
		w := h.take()[0]
		var msg struct {
			Params struct{ Input []map[string]string }
		}
		if err := json.Unmarshal(w.line, &msg); err != nil {
			t.Fatal(err)
		}
		want := []map[string]string{{"type": "image", "url": "data:image/png;base64," + a.Placeholder}, {"type": "image", "url": "data:image/jpeg;base64,ZGF0YQ=="}}
		if text != "" {
			want = append(want, map[string]string{"type": "text", "text": text})
		}
		if !reflect.DeepEqual(msg.Params.Input, want) || !slices.Equal(w.redact, []string{"/params/input/0/url", "/params/input/1/url"}) {
			t.Fatalf("%s %v", w.line, w.redact)
		}
	}
	a.Size = agent.MaxImageBytes
	if err := h.s.StartTurn(agent.TurnInput{MessageID: "m", Attachments: []agent.SentAttachment{a, a, a, a, a}}); err == nil {
		t.Fatal("oversize accepted")
	}
}
