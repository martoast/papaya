package agent

import (
	"encoding/json"
	"errors"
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
	for name, c := range map[string]Caller{
		"worker machine":  {Login: "a", Worker: true},
		"an agent":        {Login: "a", AgentOf: "t1"},
		"agent on worker": {Login: "a", Worker: true, AgentOf: "t1"},
		"admin on worker": {Login: "a", Admin: true, Worker: true},
	} {
		if c.MayApprove() {
			t.Errorf("%s may approve", name)
		}
	}
	if !(Caller{Login: "a"}).MayApprove() {
		t.Error("a person on an enrolled device cannot approve")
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

// Every frame in the browser fixtures must be one the contract defines, and
// every command a fixture expects from the browser must validate once it
// carries a clientId.
func TestFixturesMatchContract(t *testing.T) {
	files, _ := filepath.Glob("../../web/src/chat/fixtures/*.json")
	if len(files) == 0 {
		t.Skip("no fixtures in this checkout")
	}
	known := map[string]bool{FrameShellSnapshot: true, FrameShellThread: true, FrameShellRemoved: true, FrameThreadSnapshot: true, FrameThreadEvent: true, FrameThreadStream: true, FrameThreadSynced: true, FrameOutputDelta: true, FrameAck: true, FramePong: true}
	kinds := map[string]bool{EventItem: true, EventRun: true, EventRequest: true, EventThread: true}
	itemTypes := map[string]bool{}
	for _, it := range []string{ItemUserMessage, ItemAssistantMessage, ItemReasoning, ItemCommand, ItemFileChange, ItemFileRead, ItemSearch, ItemWeb, ItemTool, ItemTodoList, ItemPlan, ItemSubagent, ItemApproval, ItemQuestion, ItemNotice, ItemError, ItemCompaction, ItemCheckpoint, ItemInterrupt} {
		itemTypes[it] = true
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var fx struct {
			Frames []struct {
				Frame json.RawMessage `json:"frame"`
			} `json:"frames"`
		}
		if err := json.Unmarshal(raw, &fx); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		var lastSeq int64
		for i, fr := range fx.Frames {
			var head struct {
				Type    string          `json:"type"`
				Seq     int64           `json:"seq"`
				Command json.RawMessage `json:"command"`
				Event   struct {
					Kind    string          `json:"kind"`
					Payload json.RawMessage `json:"payload"`
				} `json:"event"`
			}
			if err := json.Unmarshal(fr.Frame, &head); err != nil {
				t.Fatalf("%s frame %d: %v", f, i, err)
			}
			if head.Type == "_expect" {
				var c ClientCommand
				if err := json.Unmarshal(head.Command, &c); err != nil {
					t.Errorf("%s frame %d: %v", f, i, err)
					continue
				}
				c.ClientID = "c1"
				if err := c.Validate(); err != nil {
					t.Errorf("%s frame %d: expected command is invalid: %v", f, i, err)
				}
				continue
			}
			if !known[head.Type] {
				t.Errorf("%s frame %d: type %q is not in the contract", f, i, head.Type)
			}
			if head.Type != FrameThreadEvent {
				continue
			}
			if head.Seq <= lastSeq {
				t.Errorf("%s frame %d: seq %d does not rise", f, i, head.Seq)
			}
			lastSeq = head.Seq
			if !kinds[head.Event.Kind] {
				t.Errorf("%s frame %d: event kind %q", f, i, head.Event.Kind)
			}
			if head.Event.Kind == EventItem {
				var it Item
				if err := json.Unmarshal(head.Event.Payload, &it); err != nil || !itemTypes[it.Type] || it.ID == "" || it.ThreadID == "" {
					t.Errorf("%s frame %d: bad item (%v) type=%q id=%q", f, i, err, it.Type, it.ID)
				}
			}
		}
	}
}
