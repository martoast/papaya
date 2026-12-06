package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sp(s string) *string { return &s }

func TestClientCommandValidate(t *testing.T) {
	ok := []ClientCommand{
		{Type: CmdShellSubscribe},
		{Type: CmdPing},
		{Type: CmdThreadSubscribe, ThreadID: "t"},
		{Type: CmdMessageSend, ClientID: "c", ThreadID: "t", Text: "hi"},
		{Type: CmdMessageSend, ClientID: "c", ThreadID: "t", Attachments: []string{"a"}, Mode: SendQueue},
		{Type: CmdRunInterrupt, ClientID: "c", ThreadID: "t", Force: true},
		{Type: CmdRequestRespond, ClientID: "c", RequestID: "q", Decision: DecideAllow},
		{Type: CmdRequestRespond, ClientID: "c", RequestID: "q", Answers: map[string]string{"q": "a"}},
		{Type: CmdThreadSet, ClientID: "c", ThreadID: "t", PermMode: sp(ModeAuto)},
		{Type: CmdQueueEdit, ClientID: "c", RunID: "r", Op: "cancel"},
		{Type: CmdOutputSubscribe, ItemID: "i"},
		{Type: CmdCommandStatus, ClientID: "c"},
		{Type: CmdThreadSettle, ClientID: "c", ThreadID: "t"},
		{Type: CmdThreadUnsettle, ClientID: "c", ThreadID: "t"},
	}
	for _, c := range ok {
		if err := c.Validate(); err != nil {
			t.Errorf("%+v rejected: %v", c, err)
		}
	}
	bad := map[string]ClientCommand{
		"unknown type":               {Type: "thread.delete", ClientID: "c"},
		"send without clientId":      {Type: CmdMessageSend, ThreadID: "t", Text: "hi"},
		"respond without clientId":   {Type: CmdRequestRespond, RequestID: "q", Decision: DecideAllow},
		"interrupt without clientId": {Type: CmdRunInterrupt, ThreadID: "t"},
		"set without clientId":       {Type: CmdThreadSet, ThreadID: "t", Model: sp("opus")},
		"send without thread":        {Type: CmdMessageSend, ClientID: "c", Text: "hi"},
		"empty send":                 {Type: CmdMessageSend, ClientID: "c", ThreadID: "t"},
		"unknown send mode":          {Type: CmdMessageSend, ClientID: "c", ThreadID: "t", Text: "x", Mode: "now"},
		"text too long":              {Type: CmdMessageSend, ClientID: "c", ThreadID: "t", Text: strings.Repeat("x", MaxPromptChars+1)},
		"too many attachments":       {Type: CmdMessageSend, ClientID: "c", ThreadID: "t", Attachments: make([]string, MaxAttachments+1)},
		"respond without request":    {Type: CmdRequestRespond, ClientID: "c", Decision: DecideAllow},
		"respond with nothing":       {Type: CmdRequestRespond, ClientID: "c", RequestID: "q"},
		"unknown decision":           {Type: CmdRequestRespond, ClientID: "c", RequestID: "q", Decision: "approve"},
		"decision and answers":       {Type: CmdRequestRespond, ClientID: "c", RequestID: "q", Decision: DecideAllow, Answers: map[string]string{"q": "a"}},
		"set nothing":                {Type: CmdThreadSet, ClientID: "c", ThreadID: "t"},
		"unknown permission mode":    {Type: CmdThreadSet, ClientID: "c", ThreadID: "t", PermMode: sp("root")},
		"queue edit unknown op":      {Type: CmdQueueEdit, ClientID: "c", RunID: "r", Op: "delete"},
		"queue edit without run":     {Type: CmdQueueEdit, ClientID: "c", Op: "cancel"},
		"output subscribe no item":   {Type: CmdOutputSubscribe},
		"subscribe without thread":   {Type: CmdThreadSubscribe},
		"status without a client id": {Type: CmdCommandStatus},
		"settle without clientId":    {Type: CmdThreadSettle, ThreadID: "t"},
		"settle without thread":      {Type: CmdThreadSettle, ClientID: "c"},
		"unsettle without thread":    {Type: CmdThreadUnsettle, ClientID: "c"},
	}
	for name, c := range bad {
		if err := c.Validate(); !errors.Is(err, ErrInvalidCommand) {
			t.Errorf("%s: accepted (err=%v)", name, err)
		}
	}
}

// The server decides what a response may be from the stored request kind.
func TestFitsRequest(t *testing.T) {
	allow := ClientCommand{Decision: DecideAllow}
	session := ClientCommand{Decision: DecideAllowSession}
	deny := ClientCommand{Decision: DecideDeny}
	answers := ClientCommand{Answers: map[string]string{"q": "a"}}
	cancel := ClientCommand{Decision: DecideCancel}
	cases := []struct {
		kind string
		cmd  ClientCommand
		ok   bool
	}{
		{ReqCommand, allow, true}, {ReqCommand, session, true}, {ReqCommand, deny, true}, {ReqCommand, answers, false},
		{ReqFileChange, allow, true}, {ReqTool, answers, false},
		{ReqPlan, allow, true}, {ReqPlan, deny, true}, {ReqPlan, session, false}, {ReqPlan, answers, false},
		{ReqQuestion, answers, true}, {ReqQuestion, cancel, true}, {ReqQuestion, allow, false}, {ReqQuestion, session, false}, {ReqQuestion, deny, false},
	}
	for _, c := range cases {
		err := c.cmd.FitsRequest(c.kind)
		if (err == nil) != c.ok {
			t.Errorf("%s with %+v: err=%v, want ok=%v", c.kind, c.cmd, err, c.ok)
		}
	}
}

func TestAuthority(t *testing.T) {
	for _, k := range []string{ReqCommand, ReqFileChange, ReqFileRead, ReqTool, ReqPlan, ReqMCPSignIn} {
		if !AuthorityBearing(k) {
			t.Errorf("%s must need a person", k)
		}
	}
	if AuthorityBearing(ReqQuestion) {
		t.Error("a question is not authority-bearing")
	}
	const now = int64(1_000_000)
	person := Caller{Login: "a", Node: "n1", NodeRole: NodePerson, SessionExpiresAt: now + 1}
	if !person.MayApprove(now) {
		t.Fatal("a person on an enrolled device with a live session cannot approve")
	}
	denied := map[string]func(c Caller) Caller{
		"login only, nothing else":        func(Caller) Caller { return Caller{Login: "a"} },
		"unknown device (no role)":        func(c Caller) Caller { c.NodeRole = ""; return c },
		"worker machine":                  func(c Caller) Caller { c.NodeRole = NodeWorker; return c },
		"admin on a worker machine":       func(c Caller) Caller { c.NodeRole, c.Admin = NodeWorker, true; return c },
		"mixed-use machine (a worker)":    func(c Caller) Caller { c.NodeRole = NodeWorker; c.SessionExpiresAt = now + 99999; return c },
		"enrolled device, no session":     func(c Caller) Caller { c.SessionExpiresAt = 0; return c },
		"enrolled device, expired":        func(c Caller) Caller { c.SessionExpiresAt = now; return c },
		"enrolled device, no node id":     func(c Caller) Caller { c.Node = ""; return c },
		"no login":                        func(c Caller) Caller { c.Login = ""; return c },
		"an agent of the same owner":      func(c Caller) Caller { c.AgentOf = "t1"; return c },
		"an agent claiming a person node": func(c Caller) Caller { c.AgentOf, c.Admin = "t1", true; return c },
		"an unrecognised role":            func(c Caller) Caller { c.NodeRole = "Person"; return c },
	}
	for name, mut := range denied {
		if c := mut(person); c.MayApprove(now) {
			t.Errorf("%s may approve: %+v", name, c)
		}
	}
}

// The strict decoder is the boundary: what it rejects never becomes a command.
func TestDecodeCommand(t *testing.T) {
	good := `{"type":"request.respond","clientId":"c1","requestId":"q1","decision":"allow"}`
	c, err := DecodeCommand([]byte(good))
	if err != nil || c.Type != CmdRequestRespond || c.RequestID != "q1" || c.Decision != DecideAllow {
		t.Fatalf("good command: %+v %v", c, err)
	}
	bad := map[string]string{
		"unknown field (the removed scope)": `{"type":"request.respond","clientId":"c1","requestId":"q1","decision":"allow","scope":"session"}`,
		"unknown field (a typo)":            `{"type":"message.send","clientId":"c1","threadId":"t","text":"hi","mod":"queue"}`,
		"no clientId":                       `{"type":"request.respond","requestId":"q1","decision":"allow"}`,
		"wrong type for a field":            `{"type":"message.send","clientId":"c1","threadId":"t","text":5}`,
		"trailing data":                     good + `{"type":"ping"}`,
		"not an object":                     `["message.send"]`,
		"empty":                             ``,
		"truncated":                         `{"type":"message.send","clientId":"c1"`,
		"valid JSON, invalid command":       `{"type":"message.send","clientId":"c1","threadId":"t"}`,
	}
	for name, raw := range bad {
		if _, err := DecodeCommand([]byte(raw)); !errors.Is(err, ErrInvalidCommand) {
			t.Errorf("%s: accepted (err=%v)", name, err)
		}
	}
}

func TestModeRank(t *testing.T) {
	order := []string{ModeSupervised, ModeAcceptEdits, ModeAuto, ModeFull}
	for i := 1; i < len(order); i++ {
		if ModeRank(order[i-1]) >= ModeRank(order[i]) {
			t.Errorf("%s must rank below %s", order[i-1], order[i])
		}
	}
	if ModeRank(ModePlan) != 0 || ModeRank("root") != 0 {
		t.Error("plan and unknown modes are unranked")
	}
}

// checkFixture validates one fixture file against the contract and returns
// what is wrong with it. Every frame must be a frame the hub can send, decoded
// strictly into the contract's own types with its required fields present; a
// frame of type "_expect" is a fixture-only marker whose "command" must be an
// exact browser command, clientId included, that the strict decoder accepts.
func checkFixture(raw []byte) []string {
	var problems []string
	bad := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }
	strict := func(data []byte, into any) error {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		return dec.Decode(into)
	}
	var fx struct {
		About  string `json:"about"`
		Note   string `json:"note"`
		Frames []struct {
			At    int64           `json:"at"`
			Frame json.RawMessage `json:"frame"`
		} `json:"frames"`
	}
	if err := strict(raw, &fx); err != nil {
		return []string{"not a fixture file: " + err.Error()}
	}
	if len(fx.Frames) == 0 {
		return []string{"no frames"}
	}
	itemTypes := map[string]bool{}
	for _, it := range []string{ItemUserMessage, ItemAssistantMessage, ItemReasoning, ItemCommand, ItemFileChange, ItemFileRead, ItemSearch, ItemWeb, ItemTool, ItemTodoList, ItemPlan, ItemSubagent, ItemApproval, ItemQuestion, ItemNotice, ItemError, ItemCompaction, ItemHandoff, ItemMedia, ItemCheckpoint, ItemInterrupt} {
		itemTypes[it] = true
	}
	checkItem := func(i int, it Item) {
		if it.Streaming {
			bad("frame %d: item %q is marked streaming: text still streaming travels in thread.stream frames, never as a committed item (12 R2)", i, it.ID)
		}
		if it.ID == "" || it.ThreadID == "" || !itemTypes[it.Type] || it.Status == "" || len(it.Payload) == 0 {
			bad("frame %d: item missing id, thread, a known type, status or payload (type %q, id %q)", i, it.Type, it.ID)
		}
	}
	checkThread := func(i int, th Thread) {
		if th.ID == "" || th.Owner == "" || th.Machine == "" || th.Agent == "" || th.Status == "" || th.PermMode == "" {
			bad("frame %d: thread missing id, owner, machine, agent, status or permMode", i)
		}
		// The sidebar's status slot is driven by these, so they must agree
		// with each other (they come from the same runs on the hub).
		if th.ActiveRunStartedAt != 0 && th.ActiveRunID == "" {
			bad("frame %d: thread %q has activeRunStartedAt without an active run", i, th.ID)
		}
		switch th.LastRunStatus {
		case "":
			if th.LastRunEndedAt != 0 {
				bad("frame %d: thread %q has lastRunEndedAt without lastRunStatus", i, th.ID)
			}
		case RunCompleted, RunInterrupted, RunFailed, RunCancelled:
			if th.LastRunEndedAt == 0 {
				bad("frame %d: thread %q has lastRunStatus without lastRunEndedAt", i, th.ID)
			}
		default:
			bad("frame %d: thread %q: lastRunStatus %q is not a finished run's status", i, th.ID, th.LastRunStatus)
		}
		switch th.Attention.Kind {
		case "":
			if th.Attention.Text != "" {
				bad("frame %d: thread %q has attention text without a kind", i, th.ID)
			}
		case AttentionQuarantined, AttentionNotReady, AttentionNotSent, AttentionDeleting:
			if th.Attention.Text == "" {
				bad("frame %d: thread %q has attention %q without a text", i, th.ID, th.Attention.Kind)
			}
		default:
			bad("frame %d: thread %q: attention kind %q is not in the contract", i, th.ID, th.Attention.Kind)
		}
	}
	var lastSeq, lastAt int64
	for i, fr := range fx.Frames {
		if fr.At < lastAt {
			bad("frame %d: time goes backwards", i)
		}
		lastAt = fr.At
		var head struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(fr.Frame, &head); err != nil {
			bad("frame %d: %v", i, err)
			continue
		}
		switch head.Type {
		case "_expect":
			var e struct {
				Type    string          `json:"type"`
				Command json.RawMessage `json:"command"`
			}
			if err := strict(fr.Frame, &e); err != nil {
				bad("frame %d: expectation: %v", i, err)
				continue
			}
			if _, err := DecodeCommand(e.Command); err != nil {
				bad("frame %d: expected command is not a valid browser command: %v", i, err)
			}
		case FrameThreadEvent:
			var f EventFrame
			if err := strict(fr.Frame, &f); err != nil {
				bad("frame %d: %v", i, err)
				continue
			}
			if f.ThreadID == "" || f.Seq <= lastSeq {
				bad("frame %d: event without a thread or with a sequence that does not rise (%d after %d)", i, f.Seq, lastSeq)
			}
			lastSeq = f.Seq
			switch f.Event.Kind {
			case EventItem:
				var it Item
				if err := strict(f.Event.Payload, &it); err != nil {
					bad("frame %d: item: %v", i, err)
				} else {
					checkItem(i, it)
				}
			case EventRun:
				var r Run
				if err := strict(f.Event.Payload, &r); err != nil || r.ID == "" || r.ThreadID == "" || r.Status == "" || r.UserItemID == "" || r.Origin == "" {
					bad("frame %d: run missing id, thread, status, user item or origin (%v)", i, err)
				}
			case EventRequest:
				var r Request
				if err := strict(f.Event.Payload, &r); err != nil || r.ID == "" || r.ThreadID == "" || r.Kind == "" || r.Status == "" || len(r.Payload) == 0 {
					bad("frame %d: request missing id, thread, kind, status or payload (%v)", i, err)
					break
				}
				// the payload has one shape per kind
				var perr error
				switch r.Kind {
				case ReqQuestion:
					var q Question
					if perr = strict(r.Payload, &q); perr == nil && (q.RequestID != r.ID || len(q.Questions) == 0) {
						perr = fmt.Errorf("a question payload needs requestId = the request id, and questions")
					}
				case ReqPlan:
					var p Plan
					if perr = strict(r.Payload, &p); perr == nil && (p.RequestID != r.ID || p.Markdown == "") {
						perr = fmt.Errorf("a plan payload needs requestId = the request id, and markdown")
					}
				default:
					var a Approval
					if perr = strict(r.Payload, &a); perr == nil && (a.RequestID != r.ID || a.Kind != r.Kind || a.Title == "" || len(a.Options) == 0) {
						perr = fmt.Errorf("an approval payload needs requestId = the request id, the same kind, a title and options")
					}
				}
				if perr != nil {
					bad("frame %d: request payload: %v", i, perr)
				}
			case EventThread:
				var th Thread
				if err := strict(f.Event.Payload, &th); err != nil {
					bad("frame %d: thread: %v", i, err)
				} else {
					checkThread(i, th)
				}
			default:
				bad("frame %d: event kind %q is not in the contract", i, f.Event.Kind)
			}
		case FrameThreadSnapshot:
			var f SnapshotFrame
			if err := strict(fr.Frame, &f); err != nil {
				bad("frame %d: %v", i, err)
				continue
			}
			if f.ThreadID == "" || f.Thread.ID != f.ThreadID || f.Runs == nil || f.Items == nil || f.Requests == nil {
				bad("frame %d: snapshot needs threadId, the same thread, and runs, items and requests arrays", i)
			}
			checkThread(i, f.Thread)
			for _, it := range f.Items {
				checkItem(i, it)
			}
			lastSeq = f.Seq
		case FrameThreadSynced:
			var f struct {
				Type     string `json:"type"`
				ThreadID string `json:"threadId"`
				Seq      *int64 `json:"seq"`
			}
			if err := strict(fr.Frame, &f); err != nil || f.ThreadID == "" || f.Seq == nil {
				bad("frame %d: synced needs threadId and seq (%v)", i, err)
			}
		case FrameShellSnapshot:
			var f ShellSnapshotFrame
			if err := strict(fr.Frame, &f); err != nil || f.Threads == nil || f.Machines == nil {
				bad("frame %d: shell snapshot needs seq, threads and machines (%v)", i, err)
				continue
			}
			for _, m := range f.Machines {
				if m.Name == "" {
					bad("frame %d: a machine without a name", i)
				}
				if m.Chat != "" && m.Chat != MachineChatAllowed && m.Chat != MachineChatNotAllowed {
					bad("frame %d: machine %s: chat %q is not in the contract", i, m.Name, m.Chat)
				}
			}
			for _, th := range f.Threads {
				checkThread(i, th)
			}
		case FrameShellThread:
			var f struct {
				Type   string `json:"type"`
				Seq    *int64 `json:"seq"`
				Thread Thread `json:"thread"`
			}
			if err := strict(fr.Frame, &f); err != nil || f.Seq == nil {
				bad("frame %d: shell thread needs seq (%v)", i, err)
				continue
			}
			checkThread(i, f.Thread)
		case FrameThreadStream:
			var f StreamFrame
			if err := strict(fr.Frame, &f); err != nil || f.ThreadID == "" || f.ItemID == "" || f.Rev < 1 || (f.ItemType != ItemAssistantMessage && f.ItemType != ItemReasoning) {
				bad("frame %d: stream frame needs thread, item, a rev from 1 and a text item type (%v)", i, err)
			}
		case FrameAck:
			var f Ack
			if err := strict(fr.Frame, &f); err != nil || f.ClientID == "" {
				bad("frame %d: ack needs clientId (%v)", i, err)
			}
		default:
			bad("frame %d: type %q is not in the contract", i, head.Type)
		}
	}
	return problems
}

const fixtureDir = "../../web/src/chat/fixtures"

// Every fixture the interface is built against must satisfy the contract.
// Missing or empty fixtures fail: the fixtures are part of the contract.
func TestFixturesMatchContract(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(fixtureDir, "*.json"))
	if len(files) < 6 {
		t.Fatalf("found %d fixture files in %s, want at least 6", len(files), fixtureDir)
	}
	expects := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range checkFixture(raw) {
			t.Errorf("%s: %s", filepath.Base(f), p)
		}
		expects += strings.Count(string(raw), `"_expect"`)
	}
	if expects == 0 {
		t.Error("no fixture expects a browser command: the command side of the contract is untested")
	}
}

// checkFixture must reject what the contract does not allow: one negative case
// per decoding boundary.
func TestFixtureCheckerRejects(t *testing.T) {
	th := `{"id":"t","owner":"o","machine":"m","sshUser":"u","cwd":"/w","agent":"claude","permMode":"auto","nativeOpened":false,"status":"idle","lastSeq":0,"createdAt":1,"updatedAt":1}`
	item := `{"id":"i","threadId":"t","pos":1,"type":"assistant_message","status":"completed","payload":{"text":"x"},"updatedAt":1}`
	wrap := func(frames ...string) []byte {
		var parts []string
		for _, f := range frames {
			parts = append(parts, `{"at":0,"frame":`+f+`}`)
		}
		return []byte(`{"about":"a","note":"n","frames":[` + strings.Join(parts, ",") + `]}`)
	}
	ev := func(seq int, kind, payload string) string {
		return fmt.Sprintf(`{"type":"thread.event","threadId":"t","seq":%d,"event":{"kind":%q,"payload":%s}}`, seq, kind, payload)
	}
	good := wrap(
		`{"type":"thread.snapshot","threadId":"t","seq":0,"thread":`+th+`,"runs":[],"items":[],"requests":[]}`,
		`{"type":"thread.synced","threadId":"t","seq":0}`,
		ev(1, "item", item),
		`{"type":"_expect","command":{"type":"request.respond","clientId":"c1","requestId":"q","decision":"allow"}}`,
	)
	if p := checkFixture(good); len(p) != 0 {
		t.Fatalf("the good fixture was rejected: %v", p)
	}
	bad := map[string][]byte{
		"empty file":                          []byte(``),
		"no frames":                           []byte(`{"about":"a","note":"n","frames":[]}`),
		"unknown top-level field":             []byte(`{"about":"a","note":"n","frames":[],"extra":1}`),
		"unknown frame type":                  wrap(`{"type":"thread.delta","threadId":"t"}`),
		"unknown field in an event frame":     wrap(`{"type":"thread.event","threadId":"t","seq":1,"cursor":"x","event":{"kind":"item","payload":` + item + `}}`),
		"unknown event kind":                  wrap(ev(1, "message", item)),
		"item with an unknown field":          wrap(ev(1, "item", `{"id":"i","threadId":"t","pos":1,"type":"assistant_message","status":"completed","payload":{},"updatedAt":1,"text":"x"}`)),
		"item of an unknown type":             wrap(ev(1, "item", `{"id":"i","threadId":"t","pos":1,"type":"agent_message","status":"completed","payload":{},"updatedAt":1}`)),
		"item without an id":                  wrap(ev(1, "item", `{"threadId":"t","pos":1,"type":"assistant_message","status":"completed","payload":{},"updatedAt":1}`)),
		"sequence that does not rise":         wrap(ev(2, "item", item), ev(2, "item", item)),
		"malformed snapshot (no arrays)":      wrap(`{"type":"thread.snapshot","threadId":"t","seq":0,"thread":` + th + `}`),
		"snapshot for another thread":         wrap(`{"type":"thread.snapshot","threadId":"other","seq":0,"thread":` + th + `,"runs":[],"items":[],"requests":[]}`),
		"thread without an owner":             wrap(ev(1, "thread", `{"id":"t","machine":"m","sshUser":"u","cwd":"/w","agent":"claude","permMode":"auto","nativeOpened":false,"status":"idle","lastSeq":0,"createdAt":1,"updatedAt":1}`)),
		"run without an origin":               wrap(ev(1, "run", `{"id":"r","threadId":"t","ordinal":1,"userItemId":"u","status":"running","hop":0,"requestedAt":1}`)),
		"request without a payload":           wrap(ev(1, "request", `{"id":"q","threadId":"t","kind":"command","status":"pending","createdAt":1}`)),
		"expected command without clientId":   wrap(`{"type":"_expect","command":{"type":"request.respond","requestId":"q","decision":"allow"}}`),
		"expected command with the old scope": wrap(`{"type":"_expect","command":{"type":"request.respond","clientId":"c","requestId":"q","decision":"allow","scope":"once"}}`),
		"stream frame without a rev":          wrap(`{"type":"thread.stream","threadId":"t","itemId":"i","itemType":"assistant_message","pos":1,"text":"x"}`),
		"synced without a sequence":           wrap(`{"type":"thread.synced","threadId":"t"}`),
		"working time without a run":          wrap(ev(1, "thread", strings.Replace(th, `"status":"idle"`, `"status":"idle","activeRunStartedAt":5`, 1))),
		"last run still running":              wrap(ev(1, "thread", strings.Replace(th, `"status":"idle"`, `"status":"idle","lastRunStatus":"running","lastRunEndedAt":5`, 1))),
		"last run without its end":            wrap(ev(1, "thread", strings.Replace(th, `"status":"idle"`, `"status":"idle","lastRunStatus":"completed"`, 1))),
		"run end without its status":          wrap(ev(1, "thread", strings.Replace(th, `"status":"idle"`, `"status":"idle","lastRunEndedAt":5`, 1))),
		"attention of an unknown kind":        wrap(ev(1, "thread", strings.Replace(th, `"status":"idle"`, `"status":"idle","attention":{"kind":"hot","text":"x"}`, 1))),
		"attention without a text":            wrap(ev(1, "thread", strings.Replace(th, `"status":"idle"`, `"status":"idle","attention":{"kind":"not_sent","text":""}`, 1))),
		"attention with an unknown field":     wrap(ev(1, "thread", strings.Replace(th, `"status":"idle"`, `"status":"idle","attention":{"kind":"not_sent","text":"x","level":1}`, 1))),
	}
	for name, raw := range bad {
		if p := checkFixture(raw); len(p) == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The hello frame is read by the browser field by field: its JSON names are
// part of the contract, and an empty model list is a list, never null.
func TestHelloFrameShape(t *testing.T) {
	b, err := json.Marshal(HelloFrame{Type: FrameHello, Capabilities: Capabilities{CommandStatus: true, Approval: ApprovalOtherDevice, Models: []string{}}})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"type":"hello","capabilities":{"commandStatus":true,"planMode":false,"steer":false,"queueEdit":false,"attachments":false,"linkedTerminal":false,"deleteThread":false,"approveHere":false,"approval":"other_device","models":[],"login":"","nodeRole":""}}`
	if string(b) != want {
		t.Fatalf("hello frame:\n got %s\nwant %s", b, want)
	}
}

// The caller's login and device role in the hello, as the page reads them.
func TestHelloFrameCallerShape(t *testing.T) {
	for role, want := range map[string]string{
		NodePerson: `"login":"a@example.com","nodeRole":"person"`,
		NodeWorker: `"login":"a@example.com","nodeRole":"worker"`,
	} {
		b, err := json.Marshal(HelloFrame{Type: FrameHello, Capabilities: Capabilities{Approval: ApprovalHere, ApproveHere: true,
			Models: []string{}, Login: "a@example.com", NodeRole: role}})
		if err != nil {
			t.Fatal(err)
		}
		full := `{"type":"hello","capabilities":{"commandStatus":false,"planMode":false,"steer":false,"queueEdit":false,"attachments":false,"linkedTerminal":false,"deleteThread":false,"approveHere":true,"approval":"here","models":[],` + want + `}}`
		if string(b) != full {
			t.Fatalf("hello frame (%s):\n got %s\nwant %s", role, b, full)
		}
	}
}

// A status answer is its own frame: a lookup that found nothing, or failed,
// carries no ack at all.
func TestCommandStatusFrameShape(t *testing.T) {
	cases := map[string]CommandStatusFrame{
		`{"type":"command.status","clientId":"c","state":"found","ack":{"type":"ack","clientId":"c","ok":true}}`: {Type: FrameCommandStatus, ClientID: "c", State: StatusFound, Ack: &Ack{Type: FrameAck, ClientID: "c", OK: true}},
		`{"type":"command.status","clientId":"c","state":"none"}`:                                                {Type: FrameCommandStatus, ClientID: "c", State: StatusNone},
		`{"type":"command.status","clientId":"c","state":"error","error":"try again"}`:                           {Type: FrameCommandStatus, ClientID: "c", State: StatusError, Error: "try again"},
	}
	for want, f := range cases {
		b, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != want {
			t.Errorf("status frame:\n got %s\nwant %s", b, want)
		}
	}
}

// The sidebar reads a thread's status slot by these JSON names: they are part
// of the contract. Each is left out when there is nothing to show, and the
// runner bookkeeping beside them never reaches the wire.
func TestThreadSidebarFieldsShape(t *testing.T) {
	th := Thread{ID: "t1", Machine: "node:n1", MachineName: "desk", Status: ThreadRunning, ActiveRunID: "r2",
		ActiveRunStartedAt: 1700, LastRunStatus: RunInterrupted, LastRunEndedAt: 1600, QueuedCount: 2,
		Attention: Attention{Kind: AttentionNotSent, Text: "Your message was not sent."}, RunnerProc: "secret-proc", RunnerLogID: "secret-log"}
	raw, err := json.Marshal(th)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"machine": "node:n1", "machineName": "desk", "activeRunStartedAt": float64(1700),
		"lastRunStatus": "interrupted", "lastRunEndedAt": float64(1600), "queuedCount": float64(2),
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v (in %s)", k, got[k], v, raw)
		}
	}
	if want := `"attention":{"kind":"not_sent","text":"Your message was not sent."}`; !bytes.Contains(raw, []byte(want)) {
		t.Errorf("attention is not %s: %s", want, raw)
	}
	for _, leak := range []string{"secret-proc", "secret-log", "RunnerProc", "runnerProc"} {
		if bytes.Contains(raw, []byte(leak)) {
			t.Errorf("the wire form of a thread carries %q: %s", leak, raw)
		}
	}
	empty, err := json.Marshal(Thread{ID: "t1", Status: ThreadIdle})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"machineName", "activeRunStartedAt", "lastRunStatus", "lastRunEndedAt", "queuedCount", "attention"} {
		if bytes.Contains(empty, []byte(`"`+k+`"`)) {
			t.Errorf("%s is sent with nothing to show: %s", k, empty)
		}
	}
}

// A run's decider is store only: marshalling a run for the wire (a
// thread.event, a snapshot) leaves it out, whatever it holds.
func TestRunDeciderIsNotOnTheWire(t *testing.T) {
	r := Run{ID: "r1", ThreadID: "t1", Ordinal: 1, Status: RunQueued,
		Decider: Decider{Authority: "person", Policy: 7, Login: "secret-login", Node: "secret-node", NotAfter: 987654321}}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"ecider", "uthority", "secret-login", "secret-node", "987654321", `"policy"`} {
		if bytes.Contains(raw, []byte(leak)) {
			t.Fatalf("the wire form of a run carries %q: %s", leak, raw)
		}
	}
	var back Run
	if err := json.Unmarshal([]byte(`{"id":"r1","Decider":{"Authority":"person"}}`), &back); err != nil {
		t.Fatal(err)
	}
	if back.Decider != (Decider{}) {
		t.Fatalf("a decider was read from the wire: %+v", back.Decider)
	}
}
