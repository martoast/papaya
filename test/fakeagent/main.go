// Command fakeagent is a deterministic test agent that speaks Claude Code's
// stream-json protocol by replaying recordings from internal/agent/claude/testdata
// (or synthesizing valid turns when no fixture is given), answering control
// requests, and exposing fault-injection switches for end-to-end tests.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type config struct {
	fixture    string
	delay      time.Duration
	fast       bool
	slowBoot   time.Duration
	crashAfter int // >0: exit with crashCode after emitting this many out lines
	crashCode  int
	hangStop   bool
	sessionID  string
}

type recordedLine struct {
	Dir  string          `json:"dir"`  // "in" | "out"
	Line json.RawMessage `json:"line"` // raw JSON object
}

type scriptStep struct {
	inType    string // "control_request" | "control_response" | "user" | ""
	inSubtype string // for control_request: "initialize", "interrupt", etc.
	inRaw     json.RawMessage
	outs      []json.RawMessage
}

func main() {
	cfg := parseConfig(os.Args[1:])
	code, err := run(cfg, os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fakeagent: %v\n", err)
	}
	if code != 0 {
		os.Exit(code)
	}
}

func parseConfig(args []string) config {
	cfg := config{
		fixture:   os.Getenv("FAKEAGENT_FIXTURE"),
		fast:      os.Getenv("FAKEAGENT_FAST") == "1" || strings.EqualFold(os.Getenv("FAKEAGENT_FAST"), "true"),
		hangStop:  os.Getenv("FAKEAGENT_HANG_STOP") == "1" || strings.EqualFold(os.Getenv("FAKEAGENT_HANG_STOP"), "true"),
		crashCode: 1,
	}
	if d, err := time.ParseDuration(os.Getenv("FAKEAGENT_DELAY")); err == nil && d > 0 {
		cfg.delay = d
	}
	if d, err := time.ParseDuration(os.Getenv("FAKEAGENT_SLOW_BOOT")); err == nil && d > 0 {
		cfg.slowBoot = d
	}
	if n, err := strconv.Atoi(os.Getenv("FAKEAGENT_CRASH_AFTER")); err == nil && n > 0 {
		cfg.crashAfter = n
	}
	if c, err := strconv.Atoi(os.Getenv("FAKEAGENT_CRASH_CODE")); err == nil && c != 0 {
		cfg.crashCode = c
	}

	// Parse known fakeagent flags while tolerating standard Claude CLI flags
	// passed by internal/agent/claude/launch.go.
	for i := 0; i < len(args); i++ {
		a := args[i]
		nextVal := func() string {
			if idx := strings.IndexByte(a, '='); idx >= 0 {
				return a[idx+1:]
			}
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		key := a
		if idx := strings.IndexByte(a, '='); idx >= 0 {
			key = a[:idx]
		}
		switch key {
		case "--fixture":
			cfg.fixture = nextVal()
		case "--delay":
			if d, err := time.ParseDuration(nextVal()); err == nil {
				cfg.delay = d
			}
		case "--fast":
			cfg.fast = true
		case "--slow-boot":
			if d, err := time.ParseDuration(nextVal()); err == nil {
				cfg.slowBoot = d
			}
		case "--crash-after":
			if n, err := strconv.Atoi(nextVal()); err == nil {
				cfg.crashAfter = n
			}
		case "--crash-code":
			if c, err := strconv.Atoi(nextVal()); err == nil {
				cfg.crashCode = c
			}
		case "--hang-stop":
			cfg.hangStop = true
		case "--session-id", "--resume":
			cfg.sessionID = nextVal()
		// Tolerate Claude CLI flags with values.
		case "--output-format", "--input-format", "--permission-prompt-tool",
			"--permission-mode", "--model", "--effort", "--add-dir":
			_ = nextVal()
		// Tolerate boolean Claude CLI flags.
		case "--verbose", "--include-partial-messages", "--allow-dangerously-skip-permissions":
		}
	}
	if cfg.fast {
		cfg.delay = 0
	}
	return cfg
}

func loadScript(path string) ([]scriptStep, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var steps []scriptStep
	var cur *scriptStep

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 32<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec recordedLine
		if err := json.Unmarshal(line, &rec); err != nil {
			return nil, fmt.Errorf("parse fixture line: %w", err)
		}
		switch rec.Dir {
		case "in":
			typ, sub := classifyMessage(rec.Line)
			steps = append(steps, scriptStep{
				inType:    typ,
				inSubtype: sub,
				inRaw:     append(json.RawMessage(nil), rec.Line...),
			})
			cur = &steps[len(steps)-1]
		case "out":
			if cur == nil {
				steps = append(steps, scriptStep{})
				cur = &steps[len(steps)-1]
			}
			cur.outs = append(cur.outs, append(json.RawMessage(nil), rec.Line...))
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return steps, nil
}

func classifyMessage(raw json.RawMessage) (msgType, subtype string) {
	var env struct {
		Type    string `json:"type"`
		Request struct {
			Subtype string `json:"subtype"`
		} `json:"request"`
	}
	if json.Unmarshal(raw, &env) != nil {
		return "", ""
	}
	return env.Type, env.Request.Subtype
}

func extractRequestIDAndUUID(raw json.RawMessage) (reqID, uuid string) {
	var env struct {
		RequestID string `json:"request_id"`
		UUID      string `json:"uuid"`
	}
	_ = json.Unmarshal(raw, &env)
	return env.RequestID, env.UUID
}

func run(cfg config, stdin io.Reader, stdout, _ io.Writer) (int, error) {
	if cfg.hangStop {
		// Trap and ignore SIGINT/SIGTERM so the runner must escalate to SIGKILL.
		sigCh := make(chan os.Signal, 8)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		defer signal.Stop(sigCh)
	}

	steps, err := loadScript(cfg.fixture)
	if err != nil {
		return 1, err
	}

	if cfg.slowBoot > 0 {
		time.Sleep(cfg.slowBoot)
	}

	bw := bufio.NewWriterSize(stdout, 64*1024)
	emitted := 0
	emit := func(raw json.RawMessage) (crashed bool, err error) {
		if cfg.delay > 0 && !cfg.fast {
			time.Sleep(cfg.delay)
		}
		if _, err := bw.Write(bytes.TrimRight(raw, "\r\n")); err != nil {
			return false, err
		}
		if err := bw.WriteByte('\n'); err != nil {
			return false, err
		}
		if err := bw.Flush(); err != nil {
			return false, err
		}
		emitted++
		if cfg.crashAfter > 0 && emitted >= cfg.crashAfter {
			return true, nil
		}
		return false, nil
	}

	stepIdx := 0
	// Emit any leading unsolicited "out" step if present.
	if stepIdx < len(steps) && steps[stepIdx].inType == "" {
		for _, out := range steps[stepIdx].outs {
			crashed, err := emit(patchOutLine(out, "", "", cfg.sessionID))
			if err != nil {
				return 1, err
			}
			if crashed {
				return cfg.crashCode, nil
			}
		}
		stepIdx++
	}

	sessionID := cfg.sessionID
	if sessionID == "" {
		sessionID = "00000000-0000-4000-8000-000000000001"
	}

	sc := bufio.NewScanner(stdin)
	sc.Buffer(make([]byte, 64*1024), 32<<20)
	for sc.Scan() {
		raw := bytes.TrimSpace(sc.Bytes())
		if len(raw) == 0 {
			continue
		}
		msgType, subtype := classifyMessage(raw)
		reqID, userUUID := extractRequestIDAndUUID(raw)

		// Match current script step if compatible.
		if stepIdx < len(steps) && stepMatches(steps[stepIdx], msgType, subtype) {
			st := steps[stepIdx]
			stepIdx++
			for _, out := range st.outs {
				patched := patchOutLine(out, reqID, userUUID, cfg.sessionID)
				crashed, err := emit(patched)
				if err != nil {
					return 1, err
				}
				if crashed {
					return cfg.crashCode, nil
				}
			}
			continue
		}

		// Out-of-band control_request or synthetic fallback when no fixture
		// (or after fixture steps are exhausted).
		switch msgType {
		case "control_request":
			resp := synthesizeControlResponse(reqID, subtype)
			crashed, err := emit(resp)
			if err != nil {
				return 1, err
			}
			if crashed {
				return cfg.crashCode, nil
			}
		case "user":
			for _, out := range synthesizeTurn(raw, userUUID, sessionID) {
				crashed, err := emit(out)
				if err != nil {
					return 1, err
				}
				if crashed {
					return cfg.crashCode, nil
				}
			}
		case "control_response":
			// No pending script step; ignore.
		}
	}
	if err := sc.Err(); err != nil && !errors.Is(err, io.EOF) {
		return 1, err
	}
	return 0, nil
}

func stepMatches(st scriptStep, msgType, subtype string) bool {
	if st.inType != msgType {
		return false
	}
	if msgType == "control_request" && st.inSubtype != "" && subtype != "" && st.inSubtype != subtype {
		return false
	}
	return true
}

func patchOutLine(raw json.RawMessage, reqID, userUUID, overrideSessionID string) json.RawMessage {
	if reqID == "" && userUUID == "" && overrideSessionID == "" {
		return raw
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return raw
	}
	changed := false
	typ, _ := obj["type"].(string)
	if typ == "control_response" && reqID != "" {
		if resp, ok := obj["response"].(map[string]any); ok {
			if _, hasID := resp["request_id"]; hasID {
				resp["request_id"] = reqID
				changed = true
			}
		}
	}
	if typ == "command_lifecycle" && userUUID != "" {
		if _, hasCmd := obj["command_uuid"]; hasCmd {
			obj["command_uuid"] = userUUID
			changed = true
		}
	}
	if overrideSessionID != "" {
		if _, hasSess := obj["session_id"]; hasSess {
			obj["session_id"] = overrideSessionID
			changed = true
		}
	}
	if !changed {
		return raw
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return out
}

func synthesizeControlResponse(reqID, subtype string) json.RawMessage {
	inner := map[string]any{}
	switch subtype {
	case "initialize":
		inner = map[string]any{
			"commands":                    []any{},
			"agents":                      []any{},
			"models":                      []any{map[string]any{"value": "default", "displayName": "Default"}},
			"capabilities":                []any{},
			"current_permission_mode":     "default",
			"session_state":               "idle",
			"claude_code_version":         "2.1.334-fake",
			"output_style":                "default",
			"pid":                         os.Getpid(),
			"account":                     map[string]any{},
			"pending_permission_requests": []any{},
		}
	case "get_context_usage":
		inner = map[string]any{
			"used_tokens":  128,
			"total_tokens": 200000,
		}
	case "mcp_status":
		inner = map[string]any{"mcpServers": []any{}}
	}
	resp := map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": reqID,
			"response":   inner,
		},
	}
	raw, _ := json.Marshal(resp)
	return raw
}

func synthesizeTurn(userRaw json.RawMessage, userUUID, sessionID string) []json.RawMessage {
	var text string
	var u struct {
		Message struct {
			Content any `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(userRaw, &u) == nil {
		if s, ok := u.Message.Content.(string); ok {
			text = s
		}
	}
	if text == "" {
		text = "ok"
	}
	reply := "fakeagent: " + text

	mustMarshal := func(v any) json.RawMessage {
		b, _ := json.Marshal(v)
		return b
	}
	var out []json.RawMessage
	if userUUID != "" {
		out = append(out,
			mustMarshal(map[string]any{"type": "command_lifecycle", "command_uuid": userUUID, "state": "queued", "session_id": sessionID}),
			mustMarshal(map[string]any{"type": "command_lifecycle", "command_uuid": userUUID, "state": "started", "session_id": sessionID}),
		)
	}
	out = append(out,
		mustMarshal(map[string]any{
			"type":       "system",
			"subtype":    "init",
			"session_id": sessionID,
			"model":      "fake-model",
			"tools":      []string{"Bash"},
		}),
		mustMarshal(map[string]any{
			"type":       "assistant",
			"session_id": sessionID,
			"message": map[string]any{
				"id":      "msg_fake_1",
				"type":    "message",
				"role":    "assistant",
				"model":   "fake-model",
				"content": []any{map[string]any{"type": "text", "text": reply}},
			},
		}),
		mustMarshal(map[string]any{
			"type":       "result",
			"subtype":    "success",
			"is_error":   false,
			"result":     reply,
			"session_id": sessionID,
		}),
	)
	return out
}
