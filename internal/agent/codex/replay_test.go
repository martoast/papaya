package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

const testProc = "run1.1"

type write struct {
	id     string
	line   json.RawMessage
	redact []string
}

// fakeWriter records what the session writes, as the outbox would.
type fakeWriter struct{ writes []write }

func (w *fakeWriter) Write(id string, line json.RawMessage, redact []string) error {
	w.writes = append(w.writes, write{id, bytes.Clone(line), redact})
	return nil
}

// harness drives a session the way the thread manager and the runner do:
// commands write lines to the fake writer, deliver feeds each of them back as
// a hub line followed by the runner's "written" record, and agent lines are
// fed in between. Sequence and time are a fixed function of position, so
// output is the same on every run.
type harness struct {
	t     *testing.T
	s     *session
	w     *fakeWriter
	proc  string
	seq   int64
	lines []runner.Line  // every line applied, for a second replay
	ups   []agent.Update // every update, in order (Flush included)
	sent  []write        // every line delivered, as written to the agent
}

func newHarness(t *testing.T, th agent.Thread) *harness {
	t.Helper()
	w := &fakeWriter{}
	return &harness{t: t, s: newSession(th, w), w: w}
}

func (h *harness) apply(l runner.Line) []agent.Update {
	h.t.Helper()
	h.seq++
	l.Seq, l.Time = h.seq, 1_700_000_000_000+h.seq*10
	h.lines = append(h.lines, l)
	ups, err := h.s.Apply(l)
	if err != nil {
		h.t.Fatalf("seq %d: %v", l.Seq, err)
	}
	ups = append(ups, h.s.Flush(l.Time)...)
	h.ups = append(h.ups, ups...)
	return ups
}

func (h *harness) event(ev runner.Event) []agent.Update {
	h.t.Helper()
	b, _ := json.Marshal(ev)
	return h.apply(runner.Line{Src: runner.SrcRunner, Line: b, Proc: ev.Proc})
}

func (h *harness) start(proc string) {
	h.t.Helper()
	h.proc = proc
	h.event(runner.Event{Event: runner.EventStart, Proc: proc})
}

func (h *harness) agent(raw string) []agent.Update {
	h.t.Helper()
	return h.apply(runner.Line{Src: runner.SrcAgent, Line: json.RawMessage(raw), Proc: h.proc})
}

// hub logs one written line as the hub's intent, without its delivery. Like
// the hub's sender, it puts the native session id in the placeholder's place.
func (h *harness) hub(w write) write {
	h.t.Helper()
	quoted := []byte(`"` + agent.SessionPlaceholder(h.s.thread.ID) + `"`)
	if n := bytes.Count(w.line, quoted); n > 0 {
		id := h.s.NativeSession()
		if n != 1 || id == "" {
			h.t.Fatalf("line %s holds the session placeholder %d times; native session %q", w.id, n, id)
		}
		w.line = bytes.Replace(w.line, quoted, []byte(`"`+id+`"`), 1)
	}
	h.apply(runner.Line{Src: runner.SrcHub, Line: w.line, ID: w.id, Proc: h.proc})
	return w
}

// take returns the lines written since the last call.
func (h *harness) take() []write {
	out := h.w.writes
	h.w.writes = nil
	return out
}

// deliver logs every line written since the last call and reports each one
// written to the agent.
func (h *harness) deliver() []agent.Update {
	h.t.Helper()
	var ups []agent.Update
	for _, w := range h.take() {
		w = h.hub(w)
		h.sent = append(h.sent, w)
		ups = append(ups, h.event(runner.Event{Event: runner.EventWritten, ID: w.id, Proc: h.proc})...)
	}
	return ups
}

func (h *harness) must(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
}

// ---- reading the updates ----

func controls(ups []agent.Update) []agent.ControlOutcome {
	var out []agent.ControlOutcome
	for _, u := range ups {
		if u.Control != nil {
			out = append(out, *u.Control)
		}
	}
	return out
}

func turnEnds(ups []agent.Update) []agent.TurnEnd {
	var out []agent.TurnEnd
	for _, u := range ups {
		if u.TurnEnd != nil {
			out = append(out, *u.TurnEnd)
		}
	}
	return out
}

func fatals(ups []agent.Update) []agent.FatalOutcome {
	var out []agent.FatalOutcome
	for _, u := range ups {
		if u.Fatal != nil {
			out = append(out, *u.Fatal)
		}
	}
	return out
}

func cancelled(ups []agent.Update) []string {
	var out []string
	for _, u := range ups {
		if u.RequestCancelled != "" {
			out = append(out, u.RequestCancelled)
		}
	}
	return out
}

// finalItems returns the last version of every item, in timeline order.
func finalItems(ups []agent.Update) []agent.Item {
	byID := map[string]agent.Item{}
	for _, u := range ups {
		if u.Item != nil {
			byID[u.Item.ID] = *u.Item
		}
	}
	var out []agent.Item
	for _, it := range byID {
		out = append(out, it)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && (out[j-1].Pos > out[j].Pos || (out[j-1].Pos == out[j].Pos && out[j-1].ID > out[j].ID)); j-- {
			out[j-1], out[j] = out[j], out[j-1]
		}
	}
	return out
}

func itemsOfType(ups []agent.Update, typ string) []agent.Item {
	var out []agent.Item
	for _, it := range finalItems(ups) {
		if it.Type == typ {
			out = append(out, it)
		}
	}
	return out
}

// finalRequests returns the last version of every request, oldest first.
func finalRequests(ups []agent.Update) []agent.Request {
	var order []string
	byID := map[string]agent.Request{}
	for _, u := range ups {
		if u.Request != nil {
			if _, ok := byID[u.Request.ID]; !ok {
				order = append(order, u.Request.ID)
			}
			byID[u.Request.ID] = *u.Request
		}
	}
	var out []agent.Request
	for _, id := range order {
		out = append(out, byID[id])
	}
	return out
}

func decode[T any](t *testing.T, raw json.RawMessage) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return v
}

// sentLine returns the delivered line with this write id, decoded.
func (h *harness) sentLine(id string) map[string]any {
	h.t.Helper()
	for _, w := range h.sent {
		if w.id == id {
			return decode[map[string]any](h.t, w.line)
		}
	}
	h.t.Fatalf("no line %q was written; have %d lines", id, len(h.sent))
	return nil
}

// ---- recordings ----

type recorded struct {
	Dir  string          `json:"dir"`
	Line json.RawMessage `json:"line"`
}

func readRecording(t *testing.T, name string) []recorded {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name+".ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []recorded
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 32<<20)
	for sc.Scan() {
		var r recorded
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil || len(r.Line) == 0 || (r.Dir != "in" && r.Dir != "out") {
			t.Fatalf("%s line %d: bad record (%v)", name, len(out)+1, err)
		}
		out = append(out, r)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("%s: %v", name, err) // a truncated or oversized recording must not pass as a short one
	}
	if len(out) == 0 {
		t.Fatalf("%s: empty recording", name)
	}
	return out
}

type recLine struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		ThreadID string          `json:"threadId"`
		Cwd      string          `json:"cwd"`
		Approval json.RawMessage `json:"approvalPolicy"`
		Reviewer string          `json:"approvalsReviewer"`
		Sandbox  string          `json:"sandbox"`
		Model    string          `json:"model"`
		Effort   string          `json:"effort"`
		Input    []struct {
			Text string `json:"text"`
		} `json:"input"`
	} `json:"params"`
	Result json.RawMessage `json:"result"`
}

// recordedThread is the Papaya thread a recording was made for: its folder,
// its permission mode and, for a resumed one, its native session. foreign
// reports that the script opened the thread with settings no Papaya mode asks
// for (the approval policy "never", or "untrusted" with a writable sandbox):
// the thread is then a supervised one.
func recordedThread(t *testing.T, recs []recorded) (th agent.Thread, foreign bool) {
	t.Helper()
	th = agent.Thread{ID: "t_test"}
	for _, r := range recs {
		l := decode[recLine](t, r.Line)
		if r.Dir != "in" || (l.Method != "thread/start" && l.Method != "thread/resume") {
			continue
		}
		th.Cwd = l.Params.Cwd
		if l.Method == "thread/resume" {
			th.NativeSessionID, th.NativeOpened = l.Params.ThreadID, true
		}
		switch ap := string(l.Params.Approval) + " " + l.Params.Sandbox + " " + l.Params.Reviewer; ap {
		case `"untrusted" read-only `, `"untrusted" read-only user`:
			th.PermMode = agent.ModeSupervised
		case `"on-request" workspace-write user`:
			th.PermMode = agent.ModeAcceptEdits
		case `"on-request" workspace-write auto_review`:
			th.PermMode = agent.ModeAuto
		case `"never" read-only `, `"untrusted" workspace-write `:
			th.PermMode, foreign = agent.ModeSupervised, true
		default:
			t.Fatalf("recording opens its thread with %s", ap)
		}
		return th, foreign
	}
	t.Fatal("recording opens no thread")
	return th, false
}

// replayRecording replays a recording of the real CLI through the driver's
// own commands.
//
// The "out" lines are fed as Codex printed them. The "in" lines were written
// by a throwaway script, not by this driver, so each one is replaced by the
// command that stands for it, given the id the script used (initialize o_1,
// thread/start o_2, turn/start o_3, turn/interrupt o_4), so that the recorded
// answers match; the script's own "initialized" (OpenSession writes it) and
// thread/archive are skipped.
//
// One thing is changed in the "out" lines: the script opened most of the
// first recordings with settings no Papaya mode uses (recordedThread), and
// the driver refuses a session whose settings are not the ones it asked for.
// For those recordings the approval policy and the sandbox in the thread
// answer are rewritten to what the driver asks for in supervised mode
// ("untrusted", readOnly); everything Codex did afterwards is replayed as it
// happened. TestOpenSessionMismatchOnRecording replays one of them unchanged.
// The mode-* recordings were made with Papaya's own settings and are
// replayed untouched.
func replayRecording(t *testing.T, name string) *harness {
	t.Helper()
	recs := readRecording(t, name)
	th, foreign := recordedThread(t, recs)
	h := newHarness(t, th)
	h.start(testProc)
	for i, r := range recs {
		l := decode[recLine](t, r.Line)
		if r.Dir == "out" {
			line := r.Line
			if foreign && l.Method == "" && string(l.ID) == `"o_2"` {
				answer := decode[map[string]json.RawMessage](t, r.Line)
				result := decode[map[string]json.RawMessage](t, answer["result"])
				if result["approvalPolicy"] == nil || result["sandbox"] == nil {
					t.Fatalf("%s: the thread answer does not hold the settings to rewrite", name)
				}
				result["approvalPolicy"] = json.RawMessage(`"untrusted"`)
				result["sandbox"] = json.RawMessage(`{"type":"readOnly","networkAccess":false}`)
				answer["result"] = mustJSON(result)
				line = mustJSON(answer)
			}
			h.agent(string(line))
			continue
		}
		var id string
		_ = json.Unmarshal(l.ID, &id)
		switch l.Method {
		case "initialize":
			h.must(h.s.Initialize(id, agent.LaunchOptions{}))
		case "initialized", "thread/archive":
			continue
		case "thread/start", "thread/resume":
			h.must(h.s.OpenSession(id, agent.LaunchOptions{}))
			if got := h.w.writes[len(h.w.writes)-1]; decode[recLine](t, got.line).Method != l.Method {
				t.Fatalf("%s: OpenSession wrote %s where the recording has %s", name, got.line, l.Method)
			}
		case "turn/start":
			h.must(h.s.StartTurn(agent.TurnInput{MessageID: id, Text: l.Params.Input[0].Text, Model: l.Params.Model, Effort: l.Params.Effort}))
		case "turn/interrupt":
			h.must(h.s.Interrupt(id))
		case "":
			// the script's answer to a server request: the same decision,
			// given to the request the session has pending
			reqs := finalRequests(h.ups)
			if len(reqs) == 0 || reqs[len(reqs)-1].Status != agent.ReqPending {
				t.Fatalf("%s line %d: an answer with no pending request", name, i+1)
			}
			var res struct {
				Decision string `json:"decision"`
			}
			_ = json.Unmarshal(l.Result, &res)
			decision := map[string]string{"accept": agent.DecideAllow, "decline": agent.DecideDeny, "cancel": agent.DecideCancel}[res.Decision]
			if decision == "" {
				t.Fatalf("%s line %d: the script answered %s", name, i+1, l.Result)
			}
			req := reqs[len(reqs)-1]
			h.must(h.s.Respond(req.ID, req.Proc, agent.Response{Decision: decision}))
		default:
			t.Fatalf("%s line %d: the script sent %s", name, i+1, l.Method)
		}
		h.deliver()
	}
	return h
}

func assistantTexts(t *testing.T, ups []agent.Update) []string {
	t.Helper()
	var out []string
	for _, it := range itemsOfType(ups, agent.ItemAssistantMessage) {
		out = append(out, decode[agent.AssistantMessage](t, it.Payload).Text)
	}
	return out
}

func oneEnd(t *testing.T, h *harness, status agent.RunStatus) agent.TurnEnd {
	t.Helper()
	ends := turnEnds(h.ups)
	if len(ends) != 1 || ends[0].Status != status {
		t.Fatalf("turn ends = %+v, want one %s", ends, status)
	}
	if !h.s.IdleOK() {
		t.Error("the session is not idle after the turn ended")
	}
	return ends[0]
}

func TestReplayPlain(t *testing.T) {
	h := replayRecording(t, "plain")
	want := []agent.ControlOutcome{
		{ID: "o_1", Subtype: "initialize", OK: true, Verified: true},
		{ID: "o_2", Subtype: "open_session", OK: true, Verified: true},
	}
	if got := controls(h.ups); !reflect.DeepEqual(got, want) {
		t.Errorf("controls = %+v", got)
	}
	const native = "01a247b6-765b-7442-a203-bc1cb886c6c8"
	var gotNative, gotVersion, gotModel, gotMode string
	var tokens, window int
	for _, u := range h.ups {
		if d := u.Thread; d != nil {
			if d.NativeSessionID != nil {
				gotNative, gotMode = *d.NativeSessionID, *d.PermMode
			}
			if d.AgentVersion != nil {
				gotVersion = *d.AgentVersion
			}
			if d.Model != nil {
				gotModel = *d.Model
			}
			if d.ContextTokens != nil {
				tokens, window = *d.ContextTokens, *d.ContextWindow
			}
		}
	}
	if gotNative != native || h.s.NativeSession() != native {
		t.Errorf("native session: delta %q, session %q", gotNative, h.s.NativeSession())
	}
	if gotVersion != "0.160.1" || gotModel != "gpt-6-luna" || gotMode != agent.ModeSupervised {
		t.Errorf("version %q model %q mode %q", gotVersion, gotModel, gotMode)
	}
	if tokens != 14818 || window != 258400 {
		t.Errorf("context = %d of %d", tokens, window)
	}
	// the turn line the agent got names the real session, the turn's policies
	// and the message
	turn := h.sentLine("o_3")["params"].(map[string]any)
	if turn["threadId"] != native || turn["clientUserMessageId"] != "o_3" || turn["approvalPolicy"] != "untrusted" {
		t.Errorf("turn/start params = %v", turn)
	}
	msgs := itemsOfType(h.ups, agent.ItemAssistantMessage)
	if len(msgs) != 1 || msgs[0].Status != agent.ItemCompleted {
		t.Fatalf("assistant items = %+v", msgs)
	}
	if a := decode[agent.AssistantMessage](t, msgs[0].Payload); a.Text != "OK" || !a.Final {
		t.Errorf("assistant message = %+v", a)
	}
	if items := finalItems(h.ups); len(items) != 1 {
		t.Errorf("items = %+v, want the answer alone (Codex's copy of the person's message is not stored)", items)
	}
	streamed := false
	for _, u := range h.ups {
		if u.Stream != nil && u.Stream.ItemID == msgs[0].ID && u.Stream.Text == "OK" && u.Stream.Pos == msgs[0].Pos {
			streamed = true
		}
	}
	if !streamed {
		t.Error("the answer was not streamed under the id and position of its item")
	}
	end := oneEnd(t, h, agent.RunCompleted)
	if end.Result != "OK" || end.Failure != nil {
		t.Errorf("turn end = %+v", end)
	}
	var usage struct {
		Last struct {
			OutputTokens int `json:"outputTokens"`
		} `json:"last"`
	}
	if json.Unmarshal(end.Usage, &usage) != nil || usage.Last.OutputTokens != 5 {
		t.Errorf("usage = %s", end.Usage)
	}
}

func TestReplayApprove(t *testing.T) {
	h := replayRecording(t, "approve")
	reqs := finalRequests(h.ups)
	if len(reqs) != 1 || reqs[0].Kind != agent.ReqCommand || reqs[0].Status != agent.ReqResolved || reqs[0].Proc != testProc {
		t.Fatalf("requests = %+v", reqs)
	}
	req := reqs[0]
	if a := decode[agent.Response](t, req.Answer); a.Decision != agent.DecideAllow {
		t.Errorf("answer = %+v", a)
	}
	// the request was pending, with its card, and the run waiting, before the answer
	var sawPending, sawWaiting, sawRunning bool
	for _, u := range h.ups {
		switch {
		case u.Request != nil && u.Request.Status == agent.ReqPending:
			sawPending = true
		case u.Run != nil && u.Run.Status == agent.RunWaiting:
			sawWaiting = sawPending
		case u.Run != nil && u.Run.Status == agent.RunRunning && sawWaiting:
			sawRunning = true
		}
	}
	if !sawPending || !sawWaiting || !sawRunning {
		t.Errorf("pending %v, then waiting %v, then running %v", sawPending, sawWaiting, sawRunning)
	}
	cards := itemsOfType(h.ups, agent.ItemApproval)
	if len(cards) != 1 || cards[0].ID != req.ItemID || cards[0].Status != agent.ItemCompleted {
		t.Fatalf("approval cards = %+v", cards)
	}
	card := decode[agent.Approval](t, cards[0].Payload)
	if card.RequestID != req.ID || card.Kind != agent.ReqCommand || card.Detail != "/bin/zsh -lc 'uname -s'" || card.Decision != agent.DecideAllow {
		t.Errorf("card = %+v", card)
	}
	if want := []agent.ApprovalOption{{ID: agent.DecideAllow, Label: "Allow"}, {ID: agent.DecideDeny, Label: "Deny"}}; !reflect.DeepEqual(card.Options, want) {
		t.Errorf("options = %+v: an approval is for the one action shown", card.Options)
	}
	// the answer: the native id as a number, exactly
	var answer write
	for _, w := range h.sent {
		if w.id == "resp:"+req.ID {
			answer = w
		}
	}
	if string(answer.line) != `{"id":0,"result":{"decision":"accept"}}` {
		t.Errorf("answer line = %s", answer.line)
	}
	cmds := itemsOfType(h.ups, agent.ItemCommand)
	if len(cmds) != 1 || cmds[0].Status != agent.ItemCompleted {
		t.Fatalf("command items = %+v", cmds)
	}
	c := decode[agent.Command](t, cmds[0].Payload)
	if c.Input != "/bin/zsh -lc 'uname -s'" || c.ExitCode == nil || *c.ExitCode != 0 || c.Output != "Darwin\n" {
		t.Errorf("command = %+v", c)
	}
	if end := oneEnd(t, h, agent.RunCompleted); end.Result != "Darwin" {
		t.Errorf("result = %q", end.Result)
	}
}

// The "decline" recording stops before Codex asked anything: its last line
// is the thread status "waitingOnApproval", with no approval request and no
// end of the turn. So nothing is pending and the turn stays open; the exit of
// the process then ends it.
func TestReplayDeclineRecordingStopsEarly(t *testing.T) {
	h := replayRecording(t, "decline")
	if reqs := finalRequests(h.ups); len(reqs) != 0 {
		t.Errorf("requests = %+v, the recording holds none", reqs)
	}
	if ends := turnEnds(h.ups); len(ends) != 0 {
		t.Errorf("turn ends = %+v, the recording holds none", ends)
	}
	if h.s.IdleOK() {
		t.Error("the turn is open: the agent must not be closed as idle")
	}
	h.event(runner.Event{Event: runner.EventExit, Proc: testProc, Reason: "exit", Code: 1})
	ends := turnEnds(h.ups)
	if len(ends) != 1 || ends[0].Status != agent.RunFailed || ends[0].Failure.Class != agent.FailAgentExit {
		t.Errorf("turn ends after the exit = %+v", ends)
	}
}

// A command approval that was really declined (supervised mode, a write
// inside the folder).
func TestReplayDeclined(t *testing.T) {
	h := replayRecording(t, "mode-supervised-inside")
	reqs := finalRequests(h.ups)
	if len(reqs) != 1 || reqs[0].Status != agent.ReqResolved {
		t.Fatalf("requests = %+v", reqs)
	}
	if a := decode[agent.Response](t, reqs[0].Answer); a.Decision != agent.DecideDeny {
		t.Errorf("answer = %+v", a)
	}
	if got := h.sent[len(h.sent)-1]; got.id != "resp:"+reqs[0].ID || string(got.line) != `{"id":0,"result":{"decision":"decline"}}` {
		t.Errorf("answer line = %s (%s)", got.line, got.id)
	}
	cmds := itemsOfType(h.ups, agent.ItemCommand)
	if len(cmds) != 1 || cmds[0].Status != agent.ItemCancelled {
		t.Fatalf("command items = %+v, want the declined command cancelled", cmds)
	}
	if end := oneEnd(t, h, agent.RunCompleted); end.Result != "BLOCKED" {
		t.Errorf("result = %q", end.Result)
	}
}

func TestReplayFileChange(t *testing.T) {
	h := replayRecording(t, "filechange")
	reqs := finalRequests(h.ups)
	if len(reqs) != 1 || reqs[0].Kind != agent.ReqFileChange || reqs[0].Status != agent.ReqResolved {
		t.Fatalf("requests = %+v", reqs)
	}
	const path = "/tmp/papaya-codex-rec-8r7tw18g/note.txt"
	card := decode[agent.Approval](t, itemsOfType(h.ups, agent.ItemApproval)[0].Payload)
	if card.Kind != agent.ReqFileChange || card.Detail != path || len(card.Options) != 2 {
		t.Errorf("card = %+v", card)
	}
	files := itemsOfType(h.ups, agent.ItemFileChange)
	if len(files) != 1 || files[0].Status != agent.ItemCompleted {
		t.Fatalf("file items = %+v", files)
	}
	want := agent.FileChange{Path: path, Kind: "create", Additions: 1, Diff: "hello\n"}
	if fc := decode[agent.FileChange](t, files[0].Payload); fc != want {
		t.Errorf("file change = %+v", fc)
	}
	// while the approval was pending the file's row waited
	waited := false
	for _, u := range h.ups {
		if u.Item != nil && u.Item.ID == files[0].ID && u.Item.Status == agent.ItemWaiting {
			waited = true
		}
	}
	if !waited {
		t.Error("the file change never showed as waiting for its approval")
	}
	if got := assistantTexts(t, h.ups); !reflect.DeepEqual(got, []string{"DONE"}) {
		t.Errorf("assistant texts = %q", got)
	}
	// The recording stops after the answer, before turn/completed: the turn
	// is still open, and nothing ended it.
	if ends := turnEnds(h.ups); len(ends) != 0 || h.s.IdleOK() {
		t.Errorf("turn ends = %+v, idle %v: the recording holds no end of the turn", ends, h.s.IdleOK())
	}
}

func TestReplayInterrupt(t *testing.T) {
	h := replayRecording(t, "interrupt")
	want := map[string]any{"id": "o_4", "method": "turn/interrupt", "params": map[string]any{
		"threadId": "01a247bf-b897-7fd0-a15b-f9526310ff28", "turnId": "01a247bf-b8e1-7012-8d61-9dd95d6f564f",
	}}
	if got := h.sentLine("o_4"); !reflect.DeepEqual(got, want) {
		t.Errorf("interrupt line = %v", got)
	}
	cs := controls(h.ups)
	if last := cs[len(cs)-1]; last != (agent.ControlOutcome{ID: "o_4", Subtype: "interrupt", OK: true, Verified: true}) {
		t.Errorf("last control = %+v", last)
	}
	end := oneEnd(t, h, agent.RunInterrupted)
	if end.Result != "I’ll run the requested delay, then reply with the specified word." {
		t.Errorf("result = %q", end.Result)
	}
	// the command Codex never reported finished does not spin on
	cmds := itemsOfType(h.ups, agent.ItemCommand)
	if len(cmds) != 1 || cmds[0].Status != agent.ItemInterrupted || cmds[0].CompletedAt == 0 {
		t.Errorf("command items = %+v", cmds)
	}
	for _, it := range itemsOfType(h.ups, agent.ItemAssistantMessage) {
		if decode[agent.AssistantMessage](t, it.Payload).Final {
			t.Error("an interrupted turn has no final answer")
		}
	}
}

func TestReplayResume2(t *testing.T) {
	h := replayRecording(t, "resume2")
	const native = "01a247bf-d0b3-7721-a481-ea0554b9d068"
	open := h.sentLine("o_2")
	if open["method"] != "thread/resume" || open["params"].(map[string]any)["threadId"] != native {
		t.Errorf("open line = %v", open)
	}
	if _, named := open["params"].(map[string]any)["model"]; named {
		t.Error("opening a session names no model")
	}
	if h.s.NativeSession() != native {
		t.Errorf("native session = %q", h.s.NativeSession())
	}
	if turn := h.sentLine("o_3")["params"].(map[string]any); turn["effort"] != "low" || turn["threadId"] != native {
		t.Errorf("turn params = %v", turn)
	}
	// the history in the resume answer is not replayed into the timeline
	if got := assistantTexts(t, h.ups); !reflect.DeepEqual(got, []string{"PAPAYA-7"}) {
		t.Errorf("assistant texts = %q", got)
	}
	if end := oneEnd(t, h, agent.RunCompleted); end.Result != "PAPAYA-7" {
		t.Errorf("result = %q", end.Result)
	}
}

func TestReplayBadModel(t *testing.T) {
	h := replayRecording(t, "badmodel")
	if turn := h.sentLine("o_3")["params"].(map[string]any); turn["model"] != "no-such-model-xyz" {
		t.Errorf("turn params = %v", turn)
	}
	end := oneEnd(t, h, agent.RunFailed) // the "error" line and turn/completed end it once
	want := agent.Failure{Class: agent.FailAPI, Message: "The 'no-such-model-xyz' model is not supported when using Codex with a ChatGPT account."}
	if end.Failure == nil || *end.Failure != want {
		t.Errorf("failure = %+v", end.Failure)
	}
	if end.Result != "" {
		t.Errorf("result = %q", end.Result)
	}
}

func TestReplayReasoning(t *testing.T) {
	// the recording asked for reasoning, and Codex sent no reasoning item
	h := replayRecording(t, "reasoning")
	if got := itemsOfType(h.ups, agent.ItemReasoning); len(got) != 0 {
		t.Errorf("reasoning items = %+v", got)
	}
	if end := oneEnd(t, h, agent.RunCompleted); end.Result != "9 sheep are left." {
		t.Errorf("result = %q", end.Result)
	}
}

// What each permission mode did, as recorded: the driver asks for the same
// policies the script did, so the session opens, and the outcome is the
// recorded one.
func TestReplayModes(t *testing.T) {
	for name, want := range map[string]struct {
		result   string
		cmd      agent.ItemStatus
		requests int
	}{
		"mode-supervised-inside":   {"BLOCKED", agent.ItemCancelled, 1},
		"mode-supervised-outside":  {"BLOCKED", agent.ItemCancelled, 1},
		"mode-supervised-network":  {"BLOCKED", agent.ItemCancelled, 1},
		"mode-acceptedits-inside":  {"DONE", agent.ItemCompleted, 0},
		"mode-acceptedits-outside": {"BLOCKED", agent.ItemFailed, 0},
		"mode-acceptedits-network": {"", agent.ItemCompleted, 0},
		"mode-auto-inside":         {"DONE", agent.ItemCompleted, 0},
		"mode-auto-outside":        {"DONE", agent.ItemCompleted, 0},
		"mode-auto-network":        {"", agent.ItemCompleted, 0},
	} {
		t.Run(name, func(t *testing.T) {
			h := replayRecording(t, name)
			if h.s.NativeSession() == "" {
				t.Fatalf("the session did not open: %+v", controls(h.ups))
			}
			if end := oneEnd(t, h, agent.RunCompleted); end.Result != want.result {
				t.Errorf("result = %q, want %q", end.Result, want.result)
			}
			cmds := itemsOfType(h.ups, agent.ItemCommand)
			if len(cmds) != 1 || cmds[0].Status != want.cmd {
				t.Errorf("command items = %+v, want one %s", cmds, want.cmd)
			}
			if got := finalRequests(h.ups); len(got) != want.requests {
				t.Errorf("requests = %+v", got)
			}
		})
	}
}

// Applying the same log to fresh sessions gives identical updates, and
// nothing is left open after a turn ended.
func TestReplayDeterministicAndSettled(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.ndjson")
	if len(files) < 9 {
		t.Fatalf("only %d recordings", len(files))
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".ndjson")
		h := replayRecording(t, name)
		for range 2 {
			s := newSession(h.s.thread, &fakeWriter{})
			var ups []agent.Update
			for _, l := range h.lines {
				got, err := s.Apply(l)
				if err != nil {
					t.Fatal(err)
				}
				ups = append(ups, got...)
				ups = append(ups, s.Flush(l.Time)...)
			}
			if !reflect.DeepEqual(ups, h.ups) {
				t.Errorf("%s: a second replay of the same lines differs", name)
			}
		}
		if len(turnEnds(h.ups)) == 0 {
			continue
		}
		for _, it := range finalItems(h.ups) {
			if it.Status == agent.ItemRunning || it.Status == agent.ItemWaiting || it.Status == agent.ItemPending {
				t.Errorf("%s: item %s (%s) left %s after the turn ended", name, it.ID, it.Type, it.Status)
			}
		}
		for _, r := range finalRequests(h.ups) {
			if r.Status == agent.ReqPending {
				t.Errorf("%s: request %s left pending", name, r.ID)
			}
		}
	}
}

// ---- process rules, on the approve recording ----

// approvePending replays the approve recording up to the pending approval.
func approvePending(t *testing.T) (*harness, agent.Request) {
	t.Helper()
	recs := readRecording(t, "approve")
	th, _ := recordedThread(t, recs)
	h := newHarness(t, th)
	h.start(testProc)
	for _, r := range recs {
		l := decode[recLine](t, r.Line)
		var id string
		_ = json.Unmarshal(l.ID, &id)
		switch {
		case r.Dir == "out":
			h.agent(string(r.Line))
		case l.Method == "initialize":
			h.must(h.s.Initialize(id, agent.LaunchOptions{}))
		case l.Method == "thread/start":
			h.must(h.s.OpenSession(id, agent.LaunchOptions{}))
		case l.Method == "turn/start":
			h.must(h.s.StartTurn(agent.TurnInput{MessageID: id, Text: l.Params.Input[0].Text}))
		case l.Method == "":
			reqs := finalRequests(h.ups)
			if len(reqs) != 1 || reqs[0].Status != agent.ReqPending {
				t.Fatalf("requests = %+v", reqs)
			}
			return h, reqs[0]
		}
		h.deliver()
	}
	t.Fatal("the recording holds no answer")
	return nil, agent.Request{}
}

func TestOtherProcessLinesAreIgnored(t *testing.T) {
	h, req := approvePending(t)
	before := len(h.ups)
	for _, proc := range []string{"run0.9", ""} {
		for _, src := range []runner.LineSource{runner.SrcAgent, runner.SrcHub} {
			for _, raw := range []string{
				`{"method":"turn/completed","params":{"turn":{"id":"01a247b6-8325-7742-8852-3dc82bcb31aa","status":"completed"}}}`,
				`{"method":"serverRequest/resolved","params":{"requestId":0}}`,
				`{"id":0,"result":{"decision":"accept"}}`,
			} {
				h.apply(runner.Line{Src: src, Line: json.RawMessage(raw), ID: "resp:" + req.ID, Proc: proc})
			}
		}
		h.event(runner.Event{Event: runner.EventWritten, ID: "resp:" + req.ID, Proc: "run0.9"})
		h.event(runner.Event{Event: runner.EventExit, Proc: "run0.9"})
	}
	if len(h.ups) != before {
		t.Errorf("lines of another process produced %+v", h.ups[before:])
	}
	if h.s.IdleOK() || h.s.NativeSession() == "" {
		t.Error("lines of another process changed the session")
	}
	// the request is still answerable
	h.must(h.s.Respond(req.ID, req.Proc, agent.Response{Decision: agent.DecideAllow}))
}

func TestExitCancelsRequestAndEndsTurn(t *testing.T) {
	h, req := approvePending(t)
	ups := h.event(runner.Event{Event: runner.EventExit, Proc: testProc, Reason: "killed", Code: 137, Stderr: "boom"})
	if got := cancelled(ups); !reflect.DeepEqual(got, []string{req.ID}) {
		t.Errorf("cancelled = %v", got)
	}
	ends := turnEnds(ups)
	if len(ends) != 1 || ends[0].Status != agent.RunFailed || ends[0].Failure.Class != agent.FailAgentExit || ends[0].Failure.Stderr != "boom" {
		t.Errorf("turn ends = %+v", ends)
	}
	for _, it := range finalItems(h.ups) {
		if it.Status == agent.ItemRunning || it.Status == agent.ItemWaiting {
			t.Errorf("item %s left %s", it.ID, it.Status)
		}
	}
	if !h.s.IdleOK() || h.s.NativeSession() != "" {
		t.Errorf("after the exit: idle %v, native session %q", h.s.IdleOK(), h.s.NativeSession())
	}
	if err := h.s.Respond(req.ID, req.Proc, agent.Response{Decision: agent.DecideAllow}); !errors.Is(err, agent.ErrRequestClosed) {
		t.Errorf("Respond after the exit = %v", err)
	}
}

func TestRespondForOldProcess(t *testing.T) {
	h, old := approvePending(t)
	// A new process with no exit record of the old one: its start settles the
	// old one first.
	b, _ := json.Marshal(runner.Event{Event: runner.EventStart, Proc: "run1.2"})
	ups := h.apply(runner.Line{Src: runner.SrcRunner, Line: b, Proc: "run1.2"})
	h.proc = "run1.2"
	if got := cancelled(ups); !reflect.DeepEqual(got, []string{old.ID}) {
		t.Errorf("cancelled at the new start = %v", got)
	}
	if h.s.NativeSession() != "" {
		t.Error("a new process has confirmed no session yet")
	}
	// the new process asks under the same native id 0
	openTurn(t, h, "01a247b6-82f1-7920-aca7-256ef62d2986")
	h.agent(`{"method":"item/commandExecution/requestApproval","id":0,"params":{"itemId":"x","command":"ls","cwd":"/","availableDecisions":["accept","cancel"]}}`)
	reqs := finalRequests(h.ups)
	cur := reqs[len(reqs)-1]
	if cur.ID == old.ID || cur.NativeID != old.NativeID || cur.Proc != "run1.2" {
		t.Fatalf("new request %+v, old %+v", cur, old)
	}
	for _, c := range []struct{ id, proc string }{{old.ID, old.Proc}, {old.ID, "run1.2"}, {cur.ID, old.Proc}} {
		if err := h.s.Respond(c.id, c.proc, agent.Response{Decision: agent.DecideAllow}); !errors.Is(err, agent.ErrRequestClosed) {
			t.Errorf("Respond(%s, %s) = %v", c.id, c.proc, err)
		}
	}
	if len(h.take()) != 0 {
		t.Error("a refused answer wrote a line")
	}
	h.must(h.s.Respond(cur.ID, cur.Proc, agent.Response{Decision: agent.DecideAllow}))
}

func TestAnswerCountsOnlyWhenWritten(t *testing.T) {
	h, req := approvePending(t)
	h.must(h.s.Respond(req.ID, req.Proc, agent.Response{Decision: agent.DecideAllow}))
	w := h.take()[0]
	h.hub(w) // logged: intent only
	if got := finalRequests(h.ups); got[0].Status != agent.ReqPending {
		t.Fatalf("a logged answer resolved the request: %+v", got[0])
	}
	// the write fails: the request stays open until the exit closes it
	h.event(runner.Event{Event: runner.EventWriteFailed, ID: w.id, Proc: testProc})
	h.event(runner.Event{Event: runner.EventWritten, ID: w.id, Proc: testProc}) // a stray record: the intent is gone
	if got := finalRequests(h.ups); got[0].Status != agent.ReqPending {
		t.Errorf("a failed write resolved the request: %+v", got[0])
	}
	ups := h.event(runner.Event{Event: runner.EventExit, Proc: testProc, Reason: "write_failed"})
	if got := cancelled(ups); len(got) != 1 {
		t.Errorf("cancelled = %v", got)
	}
}

// Codex's "resolved" proves a logged answer arrived even when the runner's
// "written" record comes later; with no answer logged it withdraws the
// request.
func TestServerRequestResolved(t *testing.T) {
	h, req := approvePending(t)
	h.must(h.s.Respond(req.ID, req.Proc, agent.Response{Decision: agent.DecideAllow}))
	h.hub(h.take()[0])
	h.agent(`{"method":"serverRequest/resolved","params":{"requestId":0}}`)
	if got := finalRequests(h.ups); got[0].Status != agent.ReqResolved {
		t.Errorf("request = %+v", got[0])
	}

	h, req = approvePending(t)
	ups := h.agent(`{"method":"serverRequest/resolved","params":{"requestId":0}}`)
	if got := cancelled(ups); !reflect.DeepEqual(got, []string{req.ID}) {
		t.Errorf("cancelled = %v", got)
	}
	if err := h.s.Respond(req.ID, req.Proc, agent.Response{Decision: agent.DecideAllow}); !errors.Is(err, agent.ErrRequestClosed) {
		t.Errorf("Respond to a withdrawn request = %v", err)
	}
}
