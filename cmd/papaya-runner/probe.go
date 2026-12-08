package main

// `papaya-runner probe DRIVER`: what this machine has for one agent CLI
// (docs/chat/19-providers.md, 19.5). It prints one runner.ProbeResult.
//
// The executable is found by resolveAgent, the rule a start applies, so
// "installed" here and "can be launched" cannot disagree. What is asked of
// it depends on the driver:
//
//   - codex: `codex app-server` is started and asked, over its JSON-RPC
//     pipe, who is signed in, which models it offers and what the account's
//     limits are. Nothing else is sent: no thread is started, so no MCP
//     server, hook or login flow runs.
//   - claude: only `claude --version`. Sign-in is the readiness path's
//     matter (11.3).
//   - antigravity: only `agy --version`. `agy acp` is never started here:
//     a session unpacks about 1 GB per launch (19.4).
//
// Whatever the probe starts runs in its own process group, which is killed
// before the probe returns.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/martoast/papaya/internal/runner"
)

const (
	probeUsage = "usage: papaya-runner probe [--timeout D] [--token-stdin] <claude|codex|gemini|antigravity>"

	// probeMaxCredLineBytes bounds the optional JSON credential line on stdin.
	probeMaxCredLineBytes = 16 << 10

	// probeDefaultTimeout bounds everything asked of the driver. The hub
	// waits 30 s for the whole command (runner.ProbeOn).
	probeDefaultTimeout = 20 * time.Second
	// probeVersionTimeout bounds `EXE --version`.
	probeVersionTimeout = 5 * time.Second
	// codexExitGrace is how long app-server gets to leave by itself once its
	// stdin is closed, before its group is killed.
	codexExitGrace = 500 * time.Millisecond
	// codexMaxLineBytes bounds one line read from app-server; a longer one
	// is skipped.
	codexMaxLineBytes = 1 << 20
	// codexMaxModelPages bounds the pages of model/list followed.
	codexMaxModelPages = 10
	// codexMinVersion is the oldest Codex whose app-server speaks what the
	// Codex driver needs.
	codexMinVersion = "0.156.0"

	codexSignInMessage  = "Codex is not signed in on this machine: run `codex login` there"
	antigravityNoSignIn = "Sign-in is checked when a chat starts"
)

// codexLimitsTimeout bounds the last question, the account's limits, which
// Codex answers from the network: when it is slow the rest of the answer is
// still given. A variable so that a test need not wait for it.
var codexLimitsTimeout = 6 * time.Second

// probeCred is an optional short-lived hub credential delivered over stdin
// (--token-stdin). Never written to logs, argv, or error messages.
type probeCred struct {
	token     []byte
	expiresAt int64
}

// cmdProbe is `papaya-runner probe [--timeout D] [--token-stdin] DRIVER`. It
// fails only for a usage error, an invalid stdin credential, or when the
// answer cannot be written: "not installed" and "could not tell" are answers.
func cmdProbe(args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	timeout := fs.Duration("timeout", probeDefaultTimeout, "deadline for what is asked of the driver")
	tokenStdin := fs.Bool("token-stdin", false, "read one JSON credential line from stdin")
	if err := fs.Parse(args); err != nil {
		return errors.New(probeUsage)
	}
	if fs.NArg() != 1 || runner.DriverExecutable(fs.Arg(0)) == "" {
		return errors.New(probeUsage)
	}
	if *timeout <= 0 {
		*timeout = probeDefaultTimeout
	}
	var cred probeCred
	if *tokenStdin {
		c, err := readProbeCred(stdin)
		if err != nil {
			return err
		}
		cred = c
		defer wipe(cred.token)
	}
	home, _ := os.UserHomeDir()
	return writeFrame(stdout, probeDriverWithCred(fs.Arg(0), os.Getenv("PATH"), home, *timeout, cred))
}

func readProbeCred(r io.Reader) (probeCred, error) {
	if r == nil {
		return probeCred{}, errors.New("probe: invalid credential on stdin")
	}
	raw, oversize, err := readLineLimited(bufio.NewReaderSize(r, 4096), probeMaxCredLineBytes)
	defer wipe(raw)
	if (err != nil && !errors.Is(err, io.EOF)) || oversize || len(raw) == 0 {
		return probeCred{}, errors.New("probe: invalid credential on stdin")
	}
	var p credWire
	if err := json.Unmarshal(raw, &p); err != nil {
		wipe(p.Token)
		return probeCred{}, errors.New("probe: invalid credential on stdin")
	}
	tok := []byte(p.Token)
	if p.ExpiresAt < 0 || len(tok) == 0 || !runner.CredTokenValid(tok) {
		wipe(tok)
		return probeCred{}, errors.New("probe: invalid credential on stdin")
	}
	return probeCred{token: tok, expiresAt: p.ExpiresAt}, nil
}

// probeDriver answers for one driver (a name runner.DriverExecutable knows).
// The answer always passes runner's own check of it, so the hub accepts it.
func probeDriver(driver, pathEnv, home string, timeout time.Duration) runner.ProbeResult {
	return probeDriverWithCred(driver, pathEnv, home, timeout, probeCred{})
}

func probeDriverWithCred(driver, pathEnv, home string, timeout time.Duration, cred probeCred) runner.ProbeResult {
	res := runner.ProbeResult{Driver: driver}
	exe, err := resolveAgent(runner.DriverExecutable(driver), pathEnv, home)
	if err != nil {
		res.State = runner.ProbeNotInstalled
		res.Message = err.Error()
		return sealProbe(res)
	}
	switch driver {
	case runner.DriverCodex:
		res = probeCodexWithCred(exe, timeout, cred)
	case runner.DriverClaude:
		res.State = runner.ProbeReady
		res.Version = versionOf(exe, probeVersionTimeout)
	case runner.DriverGemini:
		res = probeGeminiWithCred(exe, timeout, cred)
	case runner.DriverAntigravity:
		res.State = runner.ProbeUnknown
		res.Message = antigravityNoSignIn
		res.Version = versionOf(exe, probeVersionTimeout)
	}
	res.Driver = driver
	res.Exe = exe
	return sealProbe(res)
}

// sealProbe makes the result fit the bounds the hub enforces. Should it
// still not pass (a bug here), the answer becomes "unknown" rather than one
// the hub would refuse.
func sealProbe(res runner.ProbeResult) runner.ProbeResult {
	res.Message = runner.ProbeText(res.Message, runner.ProbeMaxMessageLen)
	res.Version = runner.ProbeWord(res.Version, runner.ProbeMaxVersionLen)
	res.Exe = runner.ProbeWord(res.Exe, runner.ProbeMaxExeLen)
	if err := res.Validate(); err != nil {
		return runner.ProbeResult{
			Driver:  res.Driver,
			State:   runner.ProbeUnknown,
			Message: runner.ProbeText("the probe's own answer was not valid: "+err.Error(), runner.ProbeMaxMessageLen),
		}
	}
	return res
}

// versionRe is what a version looks like in the output of `EXE --version`.
var versionRe = regexp.MustCompile(`^v?(\d+\.\d+(?:\.\d+)?[0-9A-Za-z.+-]*)$`)

// parseVersionOutput returns the first token of out that looks like a
// version ("2.1.5 (Claude Code)" gives "2.1.5"), or "".
func parseVersionOutput(out string) string {
	for _, tok := range strings.Fields(out) {
		if m := versionRe.FindStringSubmatch(tok); m != nil {
			return runner.ProbeWord(m[1], runner.ProbeMaxVersionLen)
		}
	}
	return ""
}

// capWriter keeps the first max bytes written to it and drops the rest.
type capWriter struct {
	buf []byte
	max int
}

func (w *capWriter) Write(p []byte) (int, error) {
	if room := w.max - len(w.buf); room > 0 {
		w.buf = append(w.buf, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

// versionOf runs `exe --version` and returns the version it prints, or ""
// when it fails, prints none, or does not finish in time. The process has no
// stdin and its own process group, which is killed at the deadline.
func versionOf(exe string, timeout time.Duration) string {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out := &capWriter{max: 4096}
	cmd := exec.CommandContext(ctx, exe, "--version")
	cmd.Stdout = out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	// A descendant that keeps stdout open must not hold Wait.
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return ""
	}
	return parseVersionOutput(string(out.buf))
}

// probeCodexWithCred starts `exe app-server`, asks it (codexExchange), and
// stops it: stdin closed, a moment to leave, then its whole process group
// killed and the child reaped. Exe is filled in by the caller.

func probeCodexWithCred(exe string, timeout time.Duration, cred probeCred) runner.ProbeResult {
	unknown := func(format string, a ...any) runner.ProbeResult {
		return runner.ProbeResult{Driver: runner.DriverCodex, State: runner.ProbeUnknown, Message: fmt.Sprintf(format, a...)}
	}
	args := []string{"app-server"}
	env := filteredEnv(os.Environ(), "OPENAI_API_KEY", "OPENAI_BASE_URL")
	env = append(env, "CODEX_INTERNAL_ORIGINATOR_OVERRIDE=Papaya")
	withHubToken := len(cred.token) > 0
	if withHubToken {
		tmpHome, err := os.MkdirTemp("", "papaya-probe-codex-*")
		if err != nil {
			return unknown("Codex probe directory could not be created: %v", err)
		}
		_ = os.Chmod(tmpHome, 0o700)
		defer os.RemoveAll(tmpHome)

		credSrv, err := startCredServer(tmpHome, realClock{}, 0)
		if err != nil {
			return unknown("Codex credential socket could not be started: %v", err)
		}
		defer credSrv.close()
		tokCopy := append([]byte(nil), cred.token...)
		if !credSrv.store.set(tokCopy, cred.expiresAt) {
			return unknown("Codex credential could not be loaded")
		}
		runnerExe, err := runnerExecutable()
		if err != nil {
			return unknown("Codex runner executable could not be resolved: %v", err)
		}
		cmdJSON, _ := json.Marshal(runnerExe)
		argJSON, _ := json.Marshal([]string{"token", credSrv.path})
		args = append(args,
			"-c", `model_provider="openai_token_sharing"`,
			"-c", `model_providers.openai_token_sharing={name="OpenAI Token Sharing",base_url="https://api.openai.com/v1",`+
				`model_catalog_url="https://api.openai.com/v1/models",wire_api="responses",requires_openai_auth=false,`+
				`supports_websockets=false,auth={command=`+string(cmdJSON)+`,args=`+string(argJSON)+`,timeout_ms=80000,refresh_interval_ms=30000}}`,
			"-c", "features.api_key_model_discovery=true",
		)
		env = filteredEnv(env, "CODEX_HOME")
		env = append(env, "CODEX_HOME="+tmpHome)
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Stderr stays nil: the child gets /dev/null.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return unknown("Codex could not be started: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return unknown("Codex could not be started: %v", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return unknown("Codex could not be started: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	src := readLines(stdout)
	res := codexExchangeWithHub(ctx, stdin, src, clientVersion(), withHubToken)
	cancel()

	_ = stdin.Close()
	grace := time.After(codexExitGrace)
wait:
	for {
		select {
		case <-src.lines: // whatever it still says is not wanted
		case <-src.eof:
			break wait
		case <-grace:
			break wait
		}
	}
	// The child has not been reaped yet, so its pid, and with it the group's
	// id, cannot have been given to anything else: the signal reaches this
	// group or nothing.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Wait() // also closes stdout, which ends the line reader
	src.stop()
	return res
}

func filteredEnv(env []string, drop ...string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		skip := false
		for _, d := range drop {
			if k == d {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, kv)
		}
	}
	return out
}

func clientVersion() string {
	if runnerVersion == "" {
		return "0.0.0"
	}
	return runnerVersion
}

// lineSource hands over the lines of a reader, one at a time, from a
// goroutine, so that waiting for one can be given up at a deadline. The
// goroutine ends when the reader does; stop lets it go when nobody will take
// its next line.
type lineSource struct {
	lines   chan []byte
	eof     chan struct{} // closed when the reader ended
	stopped chan struct{}
}

func readLines(r io.Reader) *lineSource {
	s := &lineSource{lines: make(chan []byte), eof: make(chan struct{}), stopped: make(chan struct{})}
	go func() {
		defer close(s.eof)
		br := bufio.NewReaderSize(r, 64<<10)
		for {
			line, oversize, err := readLineLimited(br, codexMaxLineBytes)
			if err != nil {
				return
			}
			if oversize || len(line) == 0 {
				continue
			}
			select {
			case s.lines <- line:
			case <-s.stopped:
				return
			}
		}
	}()
	return s
}

func (s *lineSource) stop() {
	select {
	case <-s.stopped:
	default:
		close(s.stopped)
	}
}

// codexProbe is the probe's conversation with `codex app-server` over w (its
// stdin) and r (its stdout). It returns when the answer is complete, the
// conversation failed, or ctx is done. It never blocks on r past ctx; the
// goroutine reading r ends when r does, so the caller closes r afterwards.
func codexProbe(ctx context.Context, w io.Writer, r io.Reader, version string) runner.ProbeResult {
	src := readLines(r)
	defer src.stop()
	return codexExchange(ctx, w, src, version)
}

// rpcError is a JSON-RPC error answer.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string {
	if e.Message == "" {
		return "error " + strconv.Itoa(e.Code)
	}
	return e.Message
}

// codexRPC is the client's end of app-server's pipe: JSON-RPC frames without
// the "jsonrpc" field, one per line.
type codexRPC struct {
	w      io.Writer
	src    *lineSource
	nextID int
}

func (c *codexRPC) send(v any) error {
	return writeFrame(c.w, v)
}

// call sends one request and returns the result of its answer. Every other
// line that arrives meanwhile is passed over: a notification, a request of
// the server's own (both carry "method"), an answer to another id, a line
// that is not a JSON object.
func (c *codexRPC) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.nextID++
	id := strconv.Itoa(c.nextID)
	req := map[string]any{"id": c.nextID, "method": method}
	if params != nil {
		req["params"] = params
	}
	if err := c.send(req); err != nil {
		// A write to a process that already exited fails (broken pipe)
		// before its end is read: that is the same exit, said the same way.
		select {
		case <-c.src.eof:
			return nil, fmt.Errorf("it exited before answering %s", method)
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
		}
		return nil, fmt.Errorf("write %s: %w", method, err)
	}
	for {
		var line []byte
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("no answer to %s in time", method)
		case <-c.src.eof:
			// Every line read before the end has been taken already: the
			// reader hands each one over before it reads on.
			return nil, fmt.Errorf("it exited before answering %s", method)
		case line = <-c.src.lines:
		}
		var f struct {
			ID     json.RawMessage `json:"id"`
			Method *string         `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  *rpcError       `json:"error"`
		}
		if json.Unmarshal(line, &f) != nil || f.Method != nil {
			continue
		}
		if got := strings.TrimSpace(string(f.ID)); got != id && got != `"`+id+`"` {
			continue
		}
		if f.Error != nil {
			return nil, f.Error
		}
		return f.Result, nil
	}
}

// codexExchange asks app-server the probe's questions, in order:
// initialize (then the initialized notification), account/read, model/list
// (every page) and account/rateLimits/read. It sends nothing else.
//
// It stops early when the version is below codexMinVersion (an older server
// may not know the rest) and when nobody is signed in (there is nothing to
// offer until someone is). The limits are optional: an error, a late or a
// missing answer to that last question leaves the rest standing.
func codexExchange(ctx context.Context, w io.Writer, src *lineSource, version string) runner.ProbeResult {
	return codexExchangeWithHub(ctx, w, src, version, false)
}

func codexExchangeWithHub(ctx context.Context, w io.Writer, src *lineSource, version string, withHubToken bool) runner.ProbeResult {
	res := runner.ProbeResult{Driver: runner.DriverCodex}
	rpc := &codexRPC{w: w, src: src}
	unknown := func(what string, err error) runner.ProbeResult {
		res.State = runner.ProbeUnknown
		res.Models, res.Limits = nil, nil
		res.Message = runner.ProbeText("Codex could not be asked "+what+": "+err.Error(), runner.ProbeMaxMessageLen)
		return res
	}

	raw, err := rpc.call(ctx, "initialize", map[string]any{
		"clientInfo": map[string]string{"name": "papaya", "title": "Papaya", "version": version},
	})
	if err != nil {
		return unknown("to start", err)
	}
	var hello struct {
		UserAgent string `json:"userAgent"`
	}
	_ = json.Unmarshal(raw, &hello)
	res.Version = versionFromUserAgent(hello.UserAgent)
	if res.Version != "" && versionBelow(res.Version, codexMinVersion) {
		res.State = runner.ProbeUpdateNeeded
		res.Message = "Codex " + res.Version + " is installed on this machine and Papaya needs " + codexMinVersion + " or newer: update Codex there"
		return res
	}
	if err := rpc.send(map[string]string{"method": "initialized"}); err != nil {
		return unknown("to start", err)
	}

	raw, err = rpc.call(ctx, "account/read", map[string]any{"refreshToken": false})
	if err != nil {
		if !withHubToken {
			return unknown("who is signed in", err)
		}
		res.Who = &runner.ProbeWho{Kind: "hub"}
	} else {
		var acct struct {
			Account *struct {
				Type     string `json:"type"`
				Email    string `json:"email"`
				PlanType string `json:"planType"`
			} `json:"account"`
			RequiresOpenaiAuth bool `json:"requiresOpenaiAuth"`
		}
		if err := json.Unmarshal(raw, &acct); err != nil {
			if !withHubToken {
				return unknown("who is signed in", errors.New("its answer was not understood"))
			}
			res.Who = &runner.ProbeWho{Kind: "hub"}
		} else {
			switch {
			case acct.Account != nil:
				kind := runner.ProbeWord(acct.Account.Type, runner.ProbeMaxWordLen)
				if kind == "" {
					kind = "unknown"
				}
				res.Who = &runner.ProbeWho{
					Kind:  kind,
					Email: runner.ProbeWord(acct.Account.Email, runner.ProbeMaxEmailLen),
					Plan:  runner.ProbeWord(acct.Account.PlanType, runner.ProbeMaxWordLen),
				}
			case acct.RequiresOpenaiAuth && !withHubToken:
				res.State = runner.ProbeSignIn
				res.Message = codexSignInMessage
				return res
			case withHubToken:
				res.Who = &runner.ProbeWho{Kind: "hub"}
			default:
				// No OpenAI account and none needed: a provider of the person's own.
				res.Who = &runner.ProbeWho{Kind: "custom"}
			}
		}
	}

	var cursor any
	for page := 0; page < codexMaxModelPages; page++ {
		params := map[string]any{}
		if cursor != nil {
			params["cursor"] = cursor
		}
		raw, err = rpc.call(ctx, "model/list", params)
		if err != nil {
			return unknown("which models it offers", err)
		}
		var list struct {
			Data       []codexModel    `json:"data"`
			NextCursor json.RawMessage `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &list); err != nil {
			return unknown("which models it offers", errors.New("its answer was not understood"))
		}
		for _, m := range list.Data {
			if pm, ok := m.probeModel(); ok && len(res.Models) < runner.ProbeMaxModels {
				res.Models = append(res.Models, pm)
			}
		}
		cursor = nil
		if next := strings.TrimSpace(string(list.NextCursor)); next != "" && next != "null" && next != `""` {
			// Sent back as it came, whatever its type.
			cursor = list.NextCursor
		}
		if cursor == nil {
			break
		}
	}
	res.State = runner.ProbeReady

	lctx, cancel := context.WithTimeout(ctx, codexLimitsTimeout)
	defer cancel()
	if raw, err = rpc.call(lctx, "account/rateLimits/read", nil); err == nil {
		res.Limits = codexLimits(raw)
	}
	return res
}

// codexModel is one entry of model/list.
type codexModel struct {
	ID                        string            `json:"id"`
	DisplayName               string            `json:"displayName"`
	IsDefault                 bool              `json:"isDefault"`
	Hidden                    bool              `json:"hidden"`
	DefaultReasoningEffort    string            `json:"defaultReasoningEffort"`
	SupportedReasoningEfforts []json.RawMessage `json:"supportedReasoningEfforts"`
}

// probeModel is the model as the probe reports it; false for one that is
// hidden or whose id cannot be reported as it is.
func (m codexModel) probeModel() (runner.ProbeModel, bool) {
	id := runner.ProbeWord(m.ID, runner.ProbeMaxIDLen)
	if m.Hidden || id == "" {
		return runner.ProbeModel{}, false
	}
	pm := runner.ProbeModel{
		ID:            id,
		Label:         runner.ProbeText(m.DisplayName, runner.ProbeMaxIDLen),
		IsDefault:     m.IsDefault,
		DefaultEffort: runner.ProbeWord(m.DefaultReasoningEffort, runner.ProbeMaxWordLen),
	}
	if pm.Label == "" {
		pm.Label = id
	}
	for _, raw := range m.SupportedReasoningEfforts {
		// {"reasoningEffort": "low", ...}; a bare string is taken too.
		var obj struct {
			ReasoningEffort string `json:"reasoningEffort"`
		}
		var s string
		if json.Unmarshal(raw, &obj) != nil {
			if json.Unmarshal(raw, &s) != nil {
				continue
			}
			obj.ReasoningEffort = s
		}
		if e := runner.ProbeWord(obj.ReasoningEffort, runner.ProbeMaxWordLen); e != "" && len(pm.Efforts) < runner.ProbeMaxEfforts {
			pm.Efforts = append(pm.Efforts, e)
		}
	}
	return pm, true
}

// codexLimits reads the result of account/rateLimits/read; nil when it
// names no window.
func codexLimits(raw json.RawMessage) *runner.ProbeLimits {
	type window struct {
		UsedPercent        *float64 `json:"usedPercent"`
		WindowDurationMins *float64 `json:"windowDurationMins"`
		ResetsAt           *float64 `json:"resetsAt"`
	}
	var got struct {
		RateLimits *struct {
			Primary   *window `json:"primary"`
			Secondary *window `json:"secondary"`
		} `json:"rateLimits"`
	}
	if json.Unmarshal(raw, &got) != nil || got.RateLimits == nil {
		return nil
	}
	conv := func(w *window) *runner.ProbeWindow {
		if w == nil || w.UsedPercent == nil {
			return nil
		}
		whole := func(f *float64) int64 {
			if f == nil || *f < 0 || *f > 1e15 {
				return 0
			}
			return int64(*f)
		}
		return &runner.ProbeWindow{
			UsedPercent: min(max(*w.UsedPercent, 0), 100),
			WindowMins:  whole(w.WindowDurationMins),
			ResetsAt:    whole(w.ResetsAt),
		}
	}
	l := &runner.ProbeLimits{Primary: conv(got.RateLimits.Primary), Secondary: conv(got.RateLimits.Secondary)}
	if l.Primary == nil && l.Secondary == nil {
		return nil
	}
	return l
}

// versionFromUserAgent takes Codex's version from the userAgent of its
// initialize answer, "papaya/0.160.1 (Mac OS 15.5; arm64) ...": the token
// between the first "/" and the next space. "" when that is not a version.
func versionFromUserAgent(ua string) string {
	_, rest, ok := strings.Cut(ua, "/")
	if !ok {
		return ""
	}
	tok, _, _ := strings.Cut(rest, " ")
	if _, ok := versionNumbers(tok); !ok {
		return ""
	}
	return runner.ProbeWord(tok, runner.ProbeMaxVersionLen)
}

var versionNumbersRe = regexp.MustCompile(`^(\d{1,9})\.(\d{1,9})\.(\d{1,9})(?:[-+.][0-9A-Za-z.+-]*)?$`)

// versionNumbers reads the major, minor and patch numbers of "1.2.3" or
// "1.2.3-alpha.4".
func versionNumbers(v string) ([3]int, bool) {
	var n [3]int
	m := versionNumbersRe.FindStringSubmatch(v)
	if m == nil {
		return n, false
	}
	for i := range n {
		n[i], _ = strconv.Atoi(m[i+1])
	}
	return n, true
}

// versionBelow tells whether version v is older than minimum, by their
// major, minor and patch numbers (a pre-release suffix is not looked at). A
// version that cannot be read is not called older.
func versionBelow(v, minimum string) bool {
	a, ok1 := versionNumbers(v)
	b, ok2 := versionNumbers(minimum)
	if !ok1 || !ok2 {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}
