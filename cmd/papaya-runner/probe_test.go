package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/runner"
)

// fakeAppServer is a scripted `codex app-server`: it reads the client's
// lines and writes whatever answer returns for each.
type fakeAppServer struct {
	mu   sync.Mutex
	reqs []fakeReq
}

type fakeReq struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func (f *fakeAppServer) methods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.reqs {
		out = append(out, r.Method)
	}
	return out
}

func (f *fakeAppServer) requests(method string) []fakeReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeReq
	for _, r := range f.reqs {
		if r.Method == method {
			out = append(out, r)
		}
	}
	return out
}

// startFake runs a scripted server and returns the client's two ends. answer
// gets each line the client wrote and returns the lines to write back; a nil
// answer says nothing, ever.
func startFake(t *testing.T, answer func(r fakeReq) []string) (*fakeAppServer, io.Writer, io.Reader) {
	t.Helper()
	f := &fakeAppServer{}
	fromClient, clientW := io.Pipe()
	clientR, toClient := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer toClient.Close()
		sc := bufio.NewScanner(fromClient)
		for sc.Scan() {
			var r fakeReq
			if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
				t.Errorf("the client wrote a line that is not JSON: %q", sc.Text())
				continue
			}
			if bytes.Contains(sc.Bytes(), []byte(`"jsonrpc"`)) {
				t.Errorf("the client wrote a jsonrpc field: %q", sc.Text())
			}
			f.mu.Lock()
			f.reqs = append(f.reqs, r)
			f.mu.Unlock()
			if answer == nil {
				continue
			}
			for _, line := range answer(r) {
				if _, err := io.WriteString(toClient, line+"\n"); err != nil {
					return
				}
			}
		}
	}()
	t.Cleanup(func() {
		_ = clientW.Close()
		_ = clientR.Close()
		<-done
	})
	return f, clientW, clientR
}

// rpcOK is the answer to r with result, on one line (the results above are
// written over several).
func rpcOK(r fakeReq, result string) string {
	var one bytes.Buffer
	if err := json.Compact(&one, []byte(result)); err != nil {
		panic(err)
	}
	return `{"id":` + string(r.ID) + `,"result":` + one.String() + `}`
}

func rpcFail(r fakeReq, msg string) string {
	return `{"id":` + string(r.ID) + `,"error":{"code":-32600,"message":` + strconv.Quote(msg) + `}}`
}

const (
	helloResult    = `{"userAgent":"papaya/0.174.0 (Mac OS 15.5.0; arm64) vscode/1.0","codexHome":"/Users/a/.codex","platformOs":"macos"}`
	chatgptAccount = `{"account":{"type":"chatgpt","email":"alexander@example.com","planType":"plus"},"requiresOpenaiAuth":true}`
	modelsPage1    = `{"data":[
		{"id":"gpt-x","displayName":"GPT-X","isDefault":true,"hidden":false,"defaultReasoningEffort":"medium",
		 "supportedReasoningEfforts":[{"reasoningEffort":"low","description":"fast"},{"reasoningEffort":"medium"},{"reasoningEffort":"high"}]},
		{"id":"gpt-secret","displayName":"Secret","isDefault":false,"hidden":true,"defaultReasoningEffort":"low","supportedReasoningEfforts":[]}
	],"nextCursor":"p2"}`
	modelsPage2 = `{"data":[
		{"id":"gpt-y-mini","displayName":"GPT-Y mini","isDefault":false,"hidden":false,"defaultReasoningEffort":"low",
		 "supportedReasoningEfforts":[{"reasoningEffort":"low"}]}
	],"nextCursor":null}`
	limitsResult = `{"rateLimits":{"primary":{"usedPercent":12,"windowDurationMins":300,"resetsAt":1799091359},
		"secondary":{"usedPercent":40.5,"windowDurationMins":10080,"resetsAt":1799500000}}}`
)

// signedIn answers as a Codex with someone signed in, two pages of models
// and limits. noise is written before every answer.
func signedIn(noise ...string) func(fakeReq) []string {
	return func(r fakeReq) []string {
		var a string
		switch r.Method {
		case "initialize":
			a = rpcOK(r, helloResult)
		case "account/read":
			a = rpcOK(r, chatgptAccount)
		case "model/list":
			if bytes.Contains(r.Params, []byte(`"p2"`)) {
				a = rpcOK(r, modelsPage2)
			} else {
				a = rpcOK(r, modelsPage1)
			}
		case "account/rateLimits/read":
			a = rpcOK(r, limitsResult)
		default:
			return nil
		}
		return append(append([]string(nil), noise...), a)
	}
}

func probeCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

var wantModels = []runner.ProbeModel{
	{ID: "gpt-x", Label: "GPT-X", IsDefault: true, Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium"},
	{ID: "gpt-y-mini", Label: "GPT-Y mini", Efforts: []string{"low"}, DefaultEffort: "low"},
}

func TestCodexProbeSignedIn(t *testing.T) {
	f, w, r := startFake(t, signedIn())
	res := codexProbe(probeCtx(t), w, r, "1.2.3")

	if res.State != runner.ProbeReady || res.Message != "" || res.Version != "0.174.0" || res.Driver != "codex" {
		t.Fatalf("got %+v", res)
	}
	if res.Who == nil || *res.Who != (runner.ProbeWho{Kind: "chatgpt", Email: "alexander@example.com", Plan: "plus"}) {
		t.Fatalf("who = %+v", res.Who)
	}
	if !reflect.DeepEqual(res.Models, wantModels) {
		t.Fatalf("models = %+v", res.Models)
	}
	if res.Limits == nil || res.Limits.Primary == nil || res.Limits.Secondary == nil ||
		*res.Limits.Primary != (runner.ProbeWindow{UsedPercent: 12, WindowMins: 300, ResetsAt: 1799091359}) ||
		*res.Limits.Secondary != (runner.ProbeWindow{UsedPercent: 40.5, WindowMins: 10080, ResetsAt: 1799500000}) {
		t.Fatalf("limits = %+v", res.Limits)
	}
	if err := res.Validate(); err != nil {
		t.Fatalf("the hub would refuse it: %v", err)
	}

	// Exactly these lines, in this order: nothing that starts a session.
	want := []string{"initialize", "initialized", "account/read", "model/list", "model/list", "account/rateLimits/read"}
	if got := f.methods(); !reflect.DeepEqual(got, want) {
		t.Fatalf("the probe sent %v, want %v", got, want)
	}
	var init struct {
		ClientInfo map[string]string `json:"clientInfo"`
	}
	if err := json.Unmarshal(f.requests("initialize")[0].Params, &init); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(init.ClientInfo, map[string]string{"name": "papaya", "title": "Papaya", "version": "1.2.3"}) {
		t.Fatalf("clientInfo = %v", init.ClientInfo)
	}
	if n := f.requests("initialized")[0]; n.ID != nil {
		t.Fatalf("initialized is a notification, it carries no id: %s", n.ID)
	}
	if got := string(f.requests("account/read")[0].Params); got != `{"refreshToken":false}` {
		t.Fatalf("account/read params = %s", got)
	}
	lists := f.requests("model/list")
	if string(lists[0].Params) != `{}` || string(lists[1].Params) != `{"cursor":"p2"}` {
		t.Fatalf("model/list params = %s then %s", lists[0].Params, lists[1].Params)
	}
	if got := f.requests("account/rateLimits/read")[0].Params; got != nil {
		t.Fatalf("account/rateLimits/read carries no params, got %s", got)
	}
}

// Notifications, the server's own requests (even with an id the client is
// waiting on), answers to other ids and lines that are not JSON may come
// before any answer: all are passed over.
func TestCodexProbePassesOverOtherLines(t *testing.T) {
	_, w, r := startFake(t, signedIn(
		`{"method":"mcpServer/startupStatus/updated","params":{"name":"x","status":"starting"}}`,
		`{"id":1,"method":"item/tool/requestUserInput","params":{}}`,
		`{"id":2,"method":"account/chatgptAuthTokens/refresh","params":{}}`,
		`{"id":999,"result":{"userAgent":"other/9.9.9 x","account":null}}`,
		`{"id":"abc","error":{"code":1,"message":"not ours"}}`,
		`this is not json`,
		`{"id":`,
		`[1,2,3]`,
		`"a string"`,
		``,
		strings.Repeat("x", 70<<10),
	))
	res := codexProbe(probeCtx(t), w, r, "1.2.3")
	if res.State != runner.ProbeReady || res.Version != "0.174.0" || !reflect.DeepEqual(res.Models, wantModels) || res.Limits == nil {
		t.Fatalf("got %+v", res)
	}
}

// Ids may come back as strings (19.3).
func TestCodexProbeTakesAStringID(t *testing.T) {
	_, w, r := startFake(t, func(q fakeReq) []string {
		lines := signedIn()(q)
		for i, l := range lines {
			lines[i] = strings.Replace(l, `{"id":`+string(q.ID)+`,`, `{"id":"`+string(q.ID)+`",`, 1)
		}
		return lines
	})
	if res := codexProbe(probeCtx(t), w, r, "1.2.3"); res.State != runner.ProbeReady || len(res.Models) != 2 {
		t.Fatalf("got %+v", res)
	}
}

func TestCodexProbeNotSignedIn(t *testing.T) {
	f, w, r := startFake(t, func(q fakeReq) []string {
		switch q.Method {
		case "initialize":
			return []string{rpcOK(q, helloResult)}
		case "account/read":
			return []string{rpcOK(q, `{"account":null,"requiresOpenaiAuth":true}`)}
		}
		return nil
	})
	res := codexProbe(probeCtx(t), w, r, "1.2.3")
	if res.State != runner.ProbeSignIn || res.Message != "Codex is not signed in on this machine: run `codex login` there" {
		t.Fatalf("got %+v", res)
	}
	if res.Who != nil || res.Models != nil || res.Limits != nil || res.Version != "0.174.0" {
		t.Fatalf("got %+v", res)
	}
	// Nothing is asked after the account, least of all a login.
	if got, want := f.methods(), []string{"initialize", "initialized", "account/read"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the probe sent %v, want %v", got, want)
	}
}

func TestCodexProbeCustomProvider(t *testing.T) {
	_, w, r := startFake(t, func(q fakeReq) []string {
		if q.Method == "account/read" {
			return []string{rpcOK(q, `{"account":null,"requiresOpenaiAuth":false}`)}
		}
		return signedIn()(q)
	})
	res := codexProbe(probeCtx(t), w, r, "1.2.3")
	if res.State != runner.ProbeReady || res.Who == nil || *res.Who != (runner.ProbeWho{Kind: "custom"}) || len(res.Models) != 2 {
		t.Fatalf("got %+v who %+v", res, res.Who)
	}
}

func TestCodexProbeAPIKeyAccount(t *testing.T) {
	_, w, r := startFake(t, func(q fakeReq) []string {
		if q.Method == "account/read" {
			return []string{rpcOK(q, `{"account":{"type":"apiKey"},"requiresOpenaiAuth":true}`)}
		}
		return signedIn()(q)
	})
	res := codexProbe(probeCtx(t), w, r, "1.2.3")
	if res.State != runner.ProbeReady || res.Who == nil || *res.Who != (runner.ProbeWho{Kind: "apiKey"}) {
		t.Fatalf("got %+v who %+v", res, res.Who)
	}
}

func TestCodexProbeLimitsAreOptional(t *testing.T) {
	old := codexLimitsTimeout
	codexLimitsTimeout = 100 * time.Millisecond
	t.Cleanup(func() { codexLimitsTimeout = old })

	for name, limits := range map[string]func(fakeReq) []string{
		"an error answer": func(q fakeReq) []string { return []string{rpcFail(q, "not available for this account")} },
		"no answer":       func(fakeReq) []string { return nil },
		"null":            func(q fakeReq) []string { return []string{rpcOK(q, `{"rateLimits":null}`)} },
		"no windows": func(q fakeReq) []string {
			return []string{rpcOK(q, `{"rateLimits":{"primary":null,"secondary":null}}`)}
		},
		"not an object": func(q fakeReq) []string { return []string{rpcOK(q, `"soon"`)} },
	} {
		t.Run(name, func(t *testing.T) {
			_, w, r := startFake(t, func(q fakeReq) []string {
				if q.Method == "account/rateLimits/read" {
					return limits(q)
				}
				return signedIn()(q)
			})
			start := time.Now()
			res := codexProbe(probeCtx(t), w, r, "1.2.3")
			if res.State != runner.ProbeReady || res.Limits != nil || len(res.Models) != 2 || res.Who == nil || res.Message != "" {
				t.Fatalf("got %+v", res)
			}
			if d := time.Since(start); d > 5*time.Second {
				t.Fatalf("took %v", d)
			}
		})
	}
}

func TestCodexProbeLimitsAreKeptInRange(t *testing.T) {
	_, w, r := startFake(t, func(q fakeReq) []string {
		if q.Method == "account/rateLimits/read" {
			return []string{rpcOK(q, `{"rateLimits":{"primary":{"usedPercent":140,"windowDurationMins":null,"resetsAt":-5},"secondary":{"windowDurationMins":5}}}`)}
		}
		return signedIn()(q)
	})
	res := codexProbe(probeCtx(t), w, r, "1.2.3")
	if res.Limits == nil || res.Limits.Secondary != nil || *res.Limits.Primary != (runner.ProbeWindow{UsedPercent: 100}) {
		t.Fatalf("limits = %+v", res.Limits)
	}
	if err := res.Validate(); err != nil {
		t.Fatal(err)
	}
}

// A server that never answers: the deadline ends the probe, as "unknown".
func TestCodexProbeNoAnswerInTime(t *testing.T) {
	f, w, r := startFake(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	res := codexProbe(ctx, w, r, "1.2.3")
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v", d)
	}
	if res.State != runner.ProbeUnknown || !strings.Contains(res.Message, "no answer to initialize in time") {
		t.Fatalf("got %+v", res)
	}
	if got, want := f.methods(), []string{"initialize"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the probe sent %v, want %v", got, want)
	}
}

// The deadline can also fall later: what was learned of the account is not
// reported as a ready provider.
func TestCodexProbeStopsAnsweringMidway(t *testing.T) {
	_, w, r := startFake(t, func(q fakeReq) []string {
		if q.Method == "model/list" {
			return nil
		}
		return signedIn()(q)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	res := codexProbe(ctx, w, r, "1.2.3")
	if res.State != runner.ProbeUnknown || !strings.Contains(res.Message, "model/list") || res.Models != nil || res.Version != "0.174.0" {
		t.Fatalf("got %+v", res)
	}
}

func TestCodexProbeHandshakeFailures(t *testing.T) {
	t.Run("an error answer to initialize", func(t *testing.T) {
		_, w, r := startFake(t, func(q fakeReq) []string { return []string{rpcFail(q, "unsupported client")} })
		res := codexProbe(probeCtx(t), w, r, "1.2.3")
		if res.State != runner.ProbeUnknown || !strings.Contains(res.Message, "unsupported client") {
			t.Fatalf("got %+v", res)
		}
	})
	t.Run("it exits", func(t *testing.T) {
		pr, pw := io.Pipe()
		_ = pw.Close()
		res := codexProbe(probeCtx(t), io.Discard, pr, "1.2.3")
		if res.State != runner.ProbeUnknown || !strings.Contains(res.Message, "exited before answering initialize") {
			t.Fatalf("got %+v", res)
		}
	})
	t.Run("its stdin is gone", func(t *testing.T) {
		pr, pw := io.Pipe()
		_ = pr.Close()
		cr, cw := io.Pipe()
		defer cw.Close()
		res := codexProbe(probeCtx(t), pw, cr, "1.2.3")
		if res.State != runner.ProbeUnknown || !strings.Contains(res.Message, "write initialize") {
			t.Fatalf("got %+v", res)
		}
	})
	t.Run("an error answer to account/read", func(t *testing.T) {
		_, w, r := startFake(t, func(q fakeReq) []string {
			if q.Method == "account/read" {
				return []string{rpcFail(q, "auth store unreadable")}
			}
			return signedIn()(q)
		})
		res := codexProbe(probeCtx(t), w, r, "1.2.3")
		if res.State != runner.ProbeUnknown || !strings.Contains(res.Message, "auth store unreadable") || res.Who != nil {
			t.Fatalf("got %+v", res)
		}
	})
	t.Run("an error answer to model/list", func(t *testing.T) {
		f, w, r := startFake(t, func(q fakeReq) []string {
			if q.Method == "model/list" {
				return []string{rpcFail(q, "offline\nsecond line")}
			}
			return signedIn()(q)
		})
		res := codexProbe(probeCtx(t), w, r, "1.2.3")
		if res.State != runner.ProbeUnknown || res.Models != nil || res.Limits != nil {
			t.Fatalf("got %+v", res)
		}
		if res.Message != "Codex could not be asked which models it offers: offline second line" {
			t.Fatalf("message = %q", res.Message)
		}
		if err := res.Validate(); err != nil {
			t.Fatal(err)
		}
		if len(f.requests("account/rateLimits/read")) != 0 {
			t.Fatal("limits were asked after the models failed")
		}
	})
}

func TestCodexProbeUpdateNeeded(t *testing.T) {
	f, w, r := startFake(t, func(q fakeReq) []string {
		if q.Method == "initialize" {
			return []string{rpcOK(q, `{"userAgent":"papaya/0.155.9 (Linux 6; x86_64)"}`)}
		}
		return signedIn()(q)
	})
	res := codexProbe(probeCtx(t), w, r, "1.2.3")
	if res.State != runner.ProbeUpdateNeeded || res.Version != "0.155.9" || res.Models != nil || res.Who != nil {
		t.Fatalf("got %+v", res)
	}
	if !strings.Contains(res.Message, "0.155.9") || !strings.Contains(res.Message, "0.156.0") {
		t.Fatalf("the message names neither version: %q", res.Message)
	}
	if got, want := f.methods(), []string{"initialize"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the probe sent %v, want %v", got, want)
	}
}

// A userAgent with no version in it does not stop the probe.
func TestCodexProbeUnreadableVersion(t *testing.T) {
	_, w, r := startFake(t, func(q fakeReq) []string {
		if q.Method == "initialize" {
			return []string{rpcOK(q, `{"userAgent":"something else"}`)}
		}
		return signedIn()(q)
	})
	res := codexProbe(probeCtx(t), w, r, "1.2.3")
	if res.State != runner.ProbeReady || res.Version != "" || len(res.Models) != 2 {
		t.Fatalf("got %+v", res)
	}
}

func TestCodexProbeFollowsAtMostTenPages(t *testing.T) {
	n := 0
	f, w, r := startFake(t, func(q fakeReq) []string {
		if q.Method == "model/list" {
			n++
			return []string{rpcOK(q, fmt.Sprintf(`{"data":[{"id":"m%d","displayName":"M"}],"nextCursor":"c%d"}`, n, n))}
		}
		return signedIn()(q)
	})
	res := codexProbe(probeCtx(t), w, r, "1.2.3")
	if got := len(f.requests("model/list")); got != 10 {
		t.Fatalf("%d pages asked", got)
	}
	if res.State != runner.ProbeReady || len(res.Models) != 10 || res.Models[9].ID != "m10" {
		t.Fatalf("got %+v", res)
	}
}

// What does not fit the hub's bounds is left out or cut here, so the hub
// never has to refuse a real answer.
func TestCodexProbeKeepsItsAnswerInBounds(t *testing.T) {
	long := strings.Repeat("a", 500)
	var data []string
	for i := 0; i < 150; i++ {
		data = append(data, fmt.Sprintf(`{"id":"m%d","displayName":%q,"defaultReasoningEffort":%q,
			"supportedReasoningEfforts":["a","b","c","d","e","f","g","h","i","j",{"reasoningEffort":%q},{"reasoningEffort":7},{}]}`, i, long, long, long))
	}
	data = append(data, `{"id":"`+long+`"}`, `{"id":""}`, `{"id":"line\nbreak"}`)
	page := `{"data":[` + strings.Join(data, ",") + `],"nextCursor":"more"}`
	_, w, r := startFake(t, func(q fakeReq) []string {
		switch q.Method {
		case "account/read":
			return []string{rpcOK(q, `{"account":{"type":"`+long+`","email":"`+long+long+`@example.com","planType":"p\u0000"}}`)}
		case "model/list":
			if bytes.Contains(q.Params, []byte("more")) {
				return []string{rpcOK(q, page[:len(page)-len(`"more"}`)]+`null}`)}
			}
			return []string{rpcOK(q, page)}
		}
		return signedIn()(q)
	})
	res := codexProbe(probeCtx(t), w, r, "1.2.3")
	if res.State != runner.ProbeReady || len(res.Models) != runner.ProbeMaxModels {
		t.Fatalf("state %q, %d models", res.State, len(res.Models))
	}
	m := res.Models[0]
	if m.ID != "m0" || len(m.Label) != runner.ProbeMaxIDLen || m.DefaultEffort != "" ||
		!reflect.DeepEqual(m.Efforts, []string{"a", "b", "c", "d", "e", "f", "g", "h"}) {
		t.Fatalf("model = %+v", m)
	}
	if *res.Who != (runner.ProbeWho{Kind: "unknown"}) {
		t.Fatalf("who = %+v", res.Who)
	}
	if err := res.Validate(); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(res)
	if len(raw) > runner.ProbeMaxOutputBytes {
		t.Fatalf("%d bytes of answer", len(raw))
	}
}

func TestVersionFromUserAgent(t *testing.T) {
	for ua, want := range map[string]string{
		"papaya/0.160.1 (Mac OS 15.5.0; arm64) Apple_Terminal/455": "0.160.1",
		"Papaya/0.174.0 (Ubuntu 25.10; x86_64)":                    "0.174.0",
		"papaya/0.175.0-alpha.3 (Linux)":                           "0.175.0-alpha.3",
		"papaya/1.2.3":                                             "1.2.3",
		"a/b/1.2.3 x":                                              "",
		"papaya/ 1.2.3":                                            "",
		"papaya/latest (Linux)":                                    "",
		"papaya/1.2 (Linux)":                                       "",
		"papaya 0.160.1":                                           "",
		"":                                                         "",
		"papaya/1.2.3" + strings.Repeat("9", 80) + " x": "",
	} {
		if got := versionFromUserAgent(ua); got != want {
			t.Errorf("versionFromUserAgent(%q) = %q, want %q", ua, got, want)
		}
	}
}

func TestVersionBelow(t *testing.T) {
	for _, c := range []struct {
		v    string
		want bool
	}{
		{"0.155.9", true},
		{"0.9.0", true},
		{"0.155.0-alpha.1", true},
		{"0.156.0", false},
		{"0.156.0-alpha.1", false}, // the suffix is not looked at
		{"0.156.1", false},
		{"0.174.0", false},
		{"1.0.0", false},
		{"10.0.0", false},
		{"", false},
		{"nonsense", false},
		{"0.155", false},
	} {
		if got := versionBelow(c.v, codexMinVersion); got != c.want {
			t.Errorf("versionBelow(%q, %q) = %v, want %v", c.v, codexMinVersion, got, c.want)
		}
	}
	if _, ok := versionNumbers(codexMinVersion); !ok {
		t.Fatalf("codexMinVersion %q is not a version", codexMinVersion)
	}
}

func TestParseVersionOutput(t *testing.T) {
	for out, want := range map[string]string{
		"1.5.22\n":                     "1.5.22",
		"2.1.5 (Claude Code)\n":        "2.1.5",
		"codex-cli 0.174.0\n":          "0.174.0",
		"v3.4.5\n":                     "3.4.5",
		"agy version 1.6\n":            "1.6",
		"1.2.3-beta.1+build5\n":        "1.2.3-beta.1+build5",
		"":                             "",
		"no version here\n":            "",
		"error: unknown option 12\n":   "",
		"1.2.3;rm\n":                   "",
		strings.Repeat("1.", 60) + "1": "",
	} {
		if got := parseVersionOutput(out); got != want {
			t.Errorf("parseVersionOutput(%q) = %q, want %q", out, got, want)
		}
	}
}

// ---- the real subcommand, against executables made for the test ----

// TestHelperFakeCodex is not a test: it is the process a fake `codex`
// executable becomes (fakeCodexExe). PAPAYA_FAKE_CODEX says how to behave.
func TestHelperFakeCodex(t *testing.T) {
	mode := os.Getenv("PAPAYA_FAKE_CODEX")
	if mode == "" {
		return
	}
	args := os.Args
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	if len(args) != 1 || args[0] != "app-server" {
		os.Exit(3)
	}
	if mode == "hang" {
		// Says nothing, and has a child that holds its stdout open.
		child := exec.Command("sleep", "300")
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			os.Exit(4)
		}
		pids := fmt.Sprintf("%d %d\n", os.Getpid(), child.Process.Pid)
		if err := os.WriteFile(os.Getenv("PAPAYA_FAKE_CODEX_PIDS"), []byte(pids), 0o600); err != nil {
			os.Exit(4)
		}
		time.Sleep(5 * time.Minute)
		os.Exit(0)
	}
	// The email says what the process was started with.
	email := os.Getenv("CODEX_INTERNAL_ORIGINATOR_OVERRIDE") + "@example.com"
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var q fakeReq
		if json.Unmarshal(sc.Bytes(), &q) != nil {
			os.Exit(5)
		}
		switch q.Method {
		case "initialize":
			fmt.Println(`{"method":"some/notification","params":{}}`)
			fmt.Println(rpcOK(q, helloResult))
		case "initialized":
		case "account/read":
			fmt.Println(rpcOK(q, `{"account":{"type":"chatgpt","email":"`+email+`","planType":"plus"},"requiresOpenaiAuth":true}`))
		case "model/list":
			if bytes.Contains(q.Params, []byte(`"p2"`)) {
				fmt.Println(rpcOK(q, modelsPage2))
			} else {
				fmt.Println(rpcOK(q, modelsPage1))
			}
		case "account/rateLimits/read":
			fmt.Println(rpcOK(q, limitsResult))
		default:
			os.Exit(6) // the probe sent something it must not
		}
	}
	os.Exit(0)
}

// fakeCodexExe makes a trusted `codex` in a folder of its own and returns
// the folder: a script that becomes this test binary running
// TestHelperFakeCodex. (The binary itself lives under the system temp
// folder, where the trusted-executable rule lets nothing be started from.)
func fakeCodexExe(t *testing.T, mode string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(trustedTemp(t), "bin")
	script := "#!/bin/sh\nexec '" + self + "' -test.run='^TestHelperFakeCodex$' -- \"$@\"\n"
	writeScript(t, filepath.Join(dir, "codex"), script)
	t.Setenv("PAPAYA_FAKE_CODEX", mode)
	return dir
}

func writeScript(t *testing.T, path, script string) {
	t.Helper()
	writeExe(t, path, 0o755)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestProbeSubcommandCodex(t *testing.T) {
	dir := fakeCodexExe(t, "ok")
	t.Setenv("PATH", dir)
	t.Setenv("HOME", home(t))

	var out bytes.Buffer
	if err := runCLI([]string{"probe", "codex"}, strings.NewReader(""), &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	// The hub's own reading of it.
	res, err := runner.ParseProbeOutput(out.Bytes(), "codex")
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if res.State != runner.ProbeReady || res.Exe != filepath.Join(dir, "codex") || res.Version != "0.174.0" {
		t.Fatalf("got %+v", res)
	}
	// The process had the originator set, on top of the runner's own
	// environment (which is how PAPAYA_FAKE_CODEX reached it).
	if res.Who == nil || *res.Who != (runner.ProbeWho{Kind: "chatgpt", Email: "Papaya@example.com", Plan: "plus"}) {
		t.Fatalf("who = %+v", res.Who)
	}
	if !reflect.DeepEqual(res.Models, wantModels) || res.Limits == nil || res.Limits.Primary.ResetsAt != 1799091359 {
		t.Fatalf("got %+v", res)
	}
	if strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("more than one line of output: %q", out.String())
	}
}

// A Codex that never answers: the deadline ends the probe, and the process
// and its child (which holds the pipe open) are gone when it returns.
func TestProbeSubcommandCodexDeadlineKillsTheGroup(t *testing.T) {
	dir := fakeCodexExe(t, "hang")
	pidFile := filepath.Join(dir, "pids")
	t.Setenv("PAPAYA_FAKE_CODEX_PIDS", pidFile)
	t.Setenv("PATH", dir+":/usr/bin:/bin") // the helper starts sleep
	t.Setenv("HOME", home(t))

	start := time.Now()
	var out bytes.Buffer
	if err := runCLI([]string{"probe", "--timeout", "1500ms", "codex"}, strings.NewReader(""), &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("took %v", d)
	}
	res, err := runner.ParseProbeOutput(out.Bytes(), "codex")
	if err != nil {
		t.Fatal(err)
	}
	if res.State != runner.ProbeUnknown || !strings.Contains(res.Message, "no answer to initialize in time") || res.Exe == "" {
		t.Fatalf("got %+v", res)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the fake codex did not get as far as writing its pids: %v", err)
	}
	for _, f := range strings.Fields(string(raw)) {
		pid, err := strconv.Atoi(f)
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for !processGone(pid) {
			if time.Now().After(deadline) {
				t.Fatalf("process %d is still running after the probe returned", pid)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

// processGone tells whether pid is no longer running. An orphan that was
// killed can stay in the table as a zombie until its new parent reaps it;
// where /proc says so, that counts as gone.
func processGone(pid int) bool {
	if err := syscall.Kill(pid, 0); err == syscall.ESRCH {
		return true
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	// "pid (comm) S ...": the state follows the last ")".
	i := bytes.LastIndexByte(stat, ')')
	return i >= 0 && i+2 < len(stat) && (stat[i+2] == 'Z' || stat[i+2] == 'X')
}

func TestProbeSubcommandCodexThatCannotRun(t *testing.T) {
	dir := filepath.Join(trustedTemp(t), "bin")
	writeScript(t, filepath.Join(dir, "codex"), "#!/bin/sh\nexit 1\n")
	res := probeDriver("codex", dir, "", 5*time.Second)
	if res.State != runner.ProbeUnknown || !strings.Contains(res.Message, "exited before answering initialize") || res.Exe != filepath.Join(dir, "codex") {
		t.Fatalf("got %+v", res)
	}
}

func TestProbeSubcommandNotInstalled(t *testing.T) {
	h := home(t)
	for _, driver := range []string{"claude", "codex", "antigravity"} {
		res := probeDriver(driver, filepath.Join(h, "nowhere"), h, time.Second)
		exe := runner.DriverExecutable(driver)
		// The resolver's own message; cut to fit when a long home folder
		// makes it longer than a message may be.
		if res.State != runner.ProbeNotInstalled || res.Driver != driver || res.Exe != "" || !strings.HasPrefix(res.Message, exe+" was not found on this machine") {
			t.Fatalf("%s: got %+v", driver, res)
		}
		if err := res.Validate(); err != nil {
			t.Fatal(err)
		}
	}

	// Found, but not one the runner would start: the same answer, with the
	// resolver's reason.
	dir := filepath.Join(trustedTemp(t), "shared")
	writeExe(t, filepath.Join(dir, "codex"), 0o755)
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	res := probeDriver("codex", dir, "", time.Second)
	if res.State != runner.ProbeNotInstalled || !strings.Contains(res.Message, "cannot be started safely") {
		t.Fatalf("got %+v", res)
	}
}

func TestProbeSubcommandClaudeAndAntigravity(t *testing.T) {
	dir := filepath.Join(trustedTemp(t), "bin")
	argsFile := filepath.Join(dir, "args")
	record := "echo \"$0 $*\" >> '" + argsFile + "'\n"
	writeScript(t, filepath.Join(dir, "claude"), "#!/bin/sh\n"+record+"echo '2.1.5 (Claude Code)'\n")
	writeScript(t, filepath.Join(dir, "agy"), "#!/bin/sh\n"+record+"echo 1.5.22\n")

	res := probeDriver("claude", dir, "", time.Second)
	want := runner.ProbeResult{Driver: "claude", State: runner.ProbeReady, Exe: filepath.Join(dir, "claude"), Version: "2.1.5"}
	if !reflect.DeepEqual(res, want) {
		t.Fatalf("got %+v", res)
	}
	res = probeDriver("antigravity", dir, "", time.Second)
	want = runner.ProbeResult{Driver: "antigravity", State: runner.ProbeUnknown, Exe: filepath.Join(dir, "agy"), Version: "1.5.22",
		Message: "Sign-in is checked when a chat starts"}
	if !reflect.DeepEqual(res, want) {
		t.Fatalf("got %+v", res)
	}
	// Each was run once, with --version and nothing else: never `agy acp`.
	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	wantArgs := filepath.Join(dir, "claude") + " --version\n" + filepath.Join(dir, "agy") + " --version\n"
	if string(raw) != wantArgs {
		t.Fatalf("the executables were run as:\n%swant:\n%s", raw, wantArgs)
	}
}

func TestVersionOf(t *testing.T) {
	dir := filepath.Join(trustedTemp(t), "bin")
	t.Run("a failing --version gives no version", func(t *testing.T) {
		p := filepath.Join(dir, "fails")
		writeScript(t, p, "#!/bin/sh\necho 1.2.3\nexit 2\n")
		if got := versionOf(p, 5*time.Second); got != "" {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("one that hangs is killed at the deadline, with its child", func(t *testing.T) {
		p := filepath.Join(dir, "hangs")
		writeScript(t, p, "#!/bin/sh\nsleep 300 &\nsleep 300\n")
		start := time.Now()
		if got := versionOf(p, 200*time.Millisecond); got != "" {
			t.Fatalf("got %q", got)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Fatalf("took %v", d)
		}
	})
	t.Run("a flood of output is not kept", func(t *testing.T) {
		p := filepath.Join(dir, "floods")
		writeScript(t, p, "#!/bin/sh\necho 9.8.7\nhead -c 3000000 /dev/zero\n")
		if got := versionOf(p, 10*time.Second); got != "9.8.7" {
			t.Fatalf("got %q", got)
		}
	})
}

func TestProbeSubcommandUsage(t *testing.T) {
	for _, args := range [][]string{
		{"probe"},
		{"probe", "unknown_driver"},
		{"probe", ""},
		{"probe", "codex", "claude"},
		{"probe", "--timeout", "soon", "codex"},
		{"probe", "--driver", "codex"},
		{"probe", "/bin/sh"},
	} {
		var out bytes.Buffer
		err := runCLI(args, strings.NewReader(""), &out, io.Discard)
		if err == nil || !strings.HasPrefix(err.Error(), "usage: papaya-runner probe") {
			t.Errorf("%v: err = %v", args, err)
		}
		if out.Len() != 0 {
			t.Errorf("%v: printed %q", args, out.String())
		}
	}
}

func TestProbeCodexWithHubToken(t *testing.T) {
	dir := filepath.Join(trustedTemp(t), "bin")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(dir, "codex")
	script := `#!/bin/sh
case "$*" in
  *openai_token_sharing*) ;;
  *) echo "missing token provider args: $*" >&2; exit 2 ;;
esac
if [ -z "$CODEX_HOME" ]; then
  echo "missing CODEX_HOME" >&2
  exit 3
fi
while IFS= read -r line; do
  case "$line" in
    *'"initialize"'*)
      echo '{"id":1,"result":{"userAgent":"papaya/0.170.0 (Linux)"}}'
      ;;
    *'"account/read"'*)
      echo '{"id":2,"result":{"account":null,"requiresOpenaiAuth":true}}'
      ;;
    *'"model/list"'*)
      echo '{"id":3,"result":{"data":[{"id":"gpt-5.4","displayName":"GPT-5.4","isDefault":true,"defaultReasoningEffort":"medium","supportedReasoningEfforts":["none","minimal","low","medium","high","xhigh"]}]}}'
      ;;
    *'"account/rateLimits/read"'*)
      echo '{"id":4,"result":{}}'
      exit 0
      ;;
  esac
done
`
	writeScript(t, fake, script)
	res := probeCodexWithCred(fake, 5*time.Second, probeCred{token: []byte("hub-codex-tok"), expiresAt: time.Now().Add(time.Hour).UnixMilli()})
	if res.State != runner.ProbeReady {
		t.Fatalf("expected ready, got %+v", res)
	}
	if res.Who == nil || res.Who.Kind != "hub" {
		t.Fatalf("expected who.kind=hub, got %+v", res.Who)
	}
	if len(res.Models) != 1 || res.Models[0].ID != "gpt-5.4" {
		t.Fatalf("unexpected models: %+v", res.Models)
	}
	wantEfforts := []string{"none", "minimal", "low", "medium", "high", "xhigh"}
	if !reflect.DeepEqual(res.Models[0].Efforts, wantEfforts) {
		t.Fatalf("got efforts %v, want %v", res.Models[0].Efforts, wantEfforts)
	}
}
