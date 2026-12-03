// Command fakeagent is a deterministic test agent that speaks Claude Code's
// stream-json protocol by replaying recordings from internal/agent/claude/testdata
// in strict oracle mode (or running in explicit synthetic mode when no fixture
// is configured), answering control requests, and exposing fault-injection
// switches for end-to-end tests.
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type config struct {
	fixture    string
	synthetic  bool
	delay      time.Duration
	fast       bool
	slowBoot   time.Duration
	crashAfter int // >0: exit with crashCode after emitting this many out lines
	crashCode  int
	hangStop   bool
	descendant bool // start a child that lives on in the agent's process group
	sessionID  string
	permMode   string
	model      string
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

type controlRespEnv struct {
	Type     string `json:"type"`
	Response struct {
		Subtype   string         `json:"subtype"`
		RequestID string         `json:"request_id"`
		Error     string         `json:"error"`
		Response  map[string]any `json:"response"`
	} `json:"response"`
}

func main() {
	cfg := parseConfig(os.Args[1:])
	if cfg.descendant {
		// A child in the agent's process group that outlives nothing by
		// itself: it ends only when the group is signalled, as a tool an
		// agent started would.
		child := exec.Command("sleep", "3600")
		if err := child.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "fakeagent: start the descendant: %v\n", err)
			os.Exit(1)
		}
		go func() { _ = child.Wait() }()
	}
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
		synthetic: os.Getenv("FAKEAGENT_SYNTHETIC") == "1" || strings.EqualFold(os.Getenv("FAKEAGENT_SYNTHETIC"), "true"),
		fast:      os.Getenv("FAKEAGENT_FAST") == "1" || strings.EqualFold(os.Getenv("FAKEAGENT_FAST"), "true"),
		hangStop:  os.Getenv("FAKEAGENT_HANG_STOP") == "1" || strings.EqualFold(os.Getenv("FAKEAGENT_HANG_STOP"), "true"),
		crashCode: 1,
		permMode:  "default",
		model:     "fake-model",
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
		case "--synthetic":
			cfg.synthetic = true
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
		case "--descendant":
			cfg.descendant = true
		case "--session-id", "--resume":
			cfg.sessionID = nextVal()
		case "--permission-mode":
			if v := nextVal(); v != "" {
				cfg.permMode = v
			}
		case "--model":
			if v := nextVal(); v != "" {
				cfg.model = v
			}
		// Tolerate remaining Claude CLI flags with values.
		case "--output-format", "--input-format", "--permission-prompt-tool",
			"--effort", "--add-dir":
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
	lineNum := 0
	for sc.Scan() {
		lineNum++
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec recordedLine
		if err := json.Unmarshal(line, &rec); err != nil {
			return nil, fmt.Errorf("fixture line %d: parse error: %w", lineNum, err)
		}
		switch rec.Dir {
		case "in":
			typ, sub := classifyMessage(rec.Line)
			if typ == "" {
				return nil, fmt.Errorf("fixture line %d: input record missing type", lineNum)
			}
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
		default:
			return nil, fmt.Errorf("fixture line %d: invalid dir %q (must be \"in\" or \"out\")", lineNum, rec.Dir)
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

// isAllowedOutOfBandControl returns true for read-only/settings control
// requests that may legitimately arrive out-of-band while not awaiting a
// scripted control_response.
func isAllowedOutOfBandControl(subtype string) bool {
	switch subtype {
	case "get_context_usage", "mcp_status", "set_model", "set_permission_mode", "mcp_set_servers":
		return true
	default:
		return false
	}
}

// optionalUpdatedInputMetadata lists updatedInput keys that carry display or
// prompt-echo metadata rather than the user's decision or approved arguments,
// and therefore may differ or be omitted in live adapter replies.
// Top-level response.toolUseID is also treated as optional metadata.
var optionalUpdatedInputMetadata = map[string]bool{
	"description": true, // human-readable command description on Bash approvals
	"questions":   true, // echoed question definitions on AskUserQuestion
}

// validateControlResponse enforces strict oracle matching for a scripted
// control_response step:
//   - Always required: valid JSON, type=="control_response", exact request_id,
//     exact response.subtype, and exact response.behavior when recorded.
//   - For behavior=="deny": when the recording includes a non-empty message,
//     the live reply must also include a non-empty message string.
//   - For updatedInput: every outcome-relevant field recorded in updatedInput
//     (e.g. "command" for Bash, "file_path"/"path" for file tools, "answers"
//     keyed by exact question text and choice for AskUserQuestion) must match
//     the recorded value. Only keys in optionalUpdatedInputMetadata (plus
//     top-level toolUseID) may differ or be omitted.
func validateControlResponse(expectedRaw, actualRaw json.RawMessage) error {
	var exp, act controlRespEnv
	if err := json.Unmarshal(expectedRaw, &exp); err != nil {
		return fmt.Errorf("malformed expected control_response in fixture: %w", err)
	}
	if err := json.Unmarshal(actualRaw, &act); err != nil {
		return fmt.Errorf("malformed control_response: %w", err)
	}
	if act.Type != "control_response" {
		return fmt.Errorf("expected control_response, got type %q", act.Type)
	}
	if act.Response.RequestID == "" || act.Response.RequestID != exp.Response.RequestID {
		return fmt.Errorf("control_response request_id %q != expected %q", act.Response.RequestID, exp.Response.RequestID)
	}
	if act.Response.Subtype != exp.Response.Subtype {
		return fmt.Errorf("control_response subtype %q != expected %q", act.Response.Subtype, exp.Response.Subtype)
	}
	if expBeh, ok := exp.Response.Response["behavior"].(string); ok && expBeh != "" {
		actBeh, _ := act.Response.Response["behavior"].(string)
		if actBeh != expBeh {
			return fmt.Errorf("control_response behavior %q != expected %q", actBeh, expBeh)
		}
		if expBeh == "deny" {
			if expMsg, ok := exp.Response.Response["message"].(string); ok && strings.TrimSpace(expMsg) != "" {
				actMsg, _ := act.Response.Response["message"].(string)
				if strings.TrimSpace(actMsg) == "" {
					return errors.New("control_response deny missing required non-empty message")
				}
			}
		}
	}
	if expUpd, ok := exp.Response.Response["updatedInput"].(map[string]any); ok && len(expUpd) > 0 {
		actUpd, ok := act.Response.Response["updatedInput"].(map[string]any)
		if !ok || len(actUpd) == 0 {
			return errors.New("control_response missing required updatedInput object")
		}
		for k, expVal := range expUpd {
			if optionalUpdatedInputMetadata[k] {
				continue
			}
			actVal, exists := actUpd[k]
			if !exists {
				return fmt.Errorf("control_response updatedInput missing required field %q", k)
			}
			if !reflect.DeepEqual(expVal, actVal) {
				return fmt.Errorf("control_response updatedInput[%q] = %v, want %v", k, actVal, expVal)
			}
		}
		for k := range actUpd {
			if _, inExp := expUpd[k]; inExp || optionalUpdatedInputMetadata[k] {
				continue
			}
			return fmt.Errorf("control_response updatedInput has unexpected key %q", k)
		}
	}
	return nil
}

type synthState struct {
	sessionID    string
	currentMode  string
	currentModel string
	turnNum      int
	initEmitted  bool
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
	// Scripted oracle mode whenever a fixture is provided (unless --synthetic is
	// explicitly set alongside empty fixture).
	scripted := cfg.fixture != ""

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
	synth := &synthState{
		sessionID:    sessionID,
		currentMode:  cfg.permMode,
		currentModel: cfg.model,
	}

	sc := bufio.NewScanner(stdin)
	sc.Buffer(make([]byte, 64*1024), 32<<20)
	for sc.Scan() {
		raw := bytes.TrimSpace(sc.Bytes())
		if len(raw) == 0 {
			continue
		}
		msgType, subtype := classifyMessage(raw)
		if msgType == "" {
			return 1, fmt.Errorf("malformed input JSON at step %d", stepIdx+1)
		}
		reqID, userUUID := extractRequestIDAndUUID(raw)

		if scripted {
			if stepIdx >= len(steps) {
				if msgType == "control_request" && isAllowedOutOfBandControl(subtype) {
					crashed, err := emit(synth.controlResponse(reqID, subtype, raw))
					if err != nil {
						return 1, err
					}
					if crashed {
						return cfg.crashCode, nil
					}
					continue
				}
				return 1, fmt.Errorf("unexpected %s(%s) after final fixture step %d", msgType, subtype, len(steps))
			}

			st := steps[stepIdx]
			if st.inType == "control_response" {
				// While a scripted approval/question response is pending, enforce
				// strict oracle validation: wrong ID, wrong decision, malformed
				// body, or an unexpected user turn MUST fail without releasing
				// the scripted success output.
				if err := validateControlResponse(st.inRaw, raw); err != nil {
					return 1, fmt.Errorf("step %d: %w", stepIdx+1, err)
				}
				stepIdx++
				for _, out := range st.outs {
					crashed, err := emit(patchOutLine(out, reqID, userUUID, cfg.sessionID))
					if err != nil {
						return 1, err
					}
					if crashed {
						return cfg.crashCode, nil
					}
				}
				continue
			}

			if stepMatches(st, msgType, subtype) {
				stepIdx++
				for _, out := range st.outs {
					crashed, err := emit(patchOutLine(out, reqID, userUUID, cfg.sessionID))
					if err != nil {
						return 1, err
					}
					if crashed {
						return cfg.crashCode, nil
					}
				}
				continue
			}

			// Deliberate exception: supported out-of-band controls when not
			// awaiting a scripted control_response.
			if msgType == "control_request" && isAllowedOutOfBandControl(subtype) {
				crashed, err := emit(synth.controlResponse(reqID, subtype, raw))
				if err != nil {
					return 1, err
				}
				if crashed {
					return cfg.crashCode, nil
				}
				continue
			}

			return 1, fmt.Errorf("step %d: expected %s(%s), got %s(%s)", stepIdx+1, st.inType, st.inSubtype, msgType, subtype)
		}

		// Explicit synthetic mode (no --fixture).
		switch msgType {
		case "control_request":
			crashed, err := emit(synth.controlResponse(reqID, subtype, raw))
			if err != nil {
				return 1, err
			}
			if crashed {
				return cfg.crashCode, nil
			}
		case "user":
			for _, out := range synth.turn(raw, userUUID) {
				crashed, err := emit(out)
				if err != nil {
					return 1, err
				}
				if crashed {
					return cfg.crashCode, nil
				}
			}
		case "control_response":
			// No scripted approval pending in synthetic mode.
		}
	}
	if err := sc.Err(); err != nil && !errors.Is(err, io.EOF) {
		return 1, err
	}

	if cfg.hangStop {
		// B3 BLOCKING 2: stay alive across stdin EOF and SIGINT/SIGTERM until
		// terminated by SIGKILL.
		select {}
	}

	if scripted && stepIdx < len(steps) {
		return 1, fmt.Errorf("incomplete fixture replay at EOF: stopped before step %d/%d (expected %s)",
			stepIdx+1, len(steps), steps[stepIdx].inType)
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

func (s *synthState) controlResponse(reqID, subtype string, raw json.RawMessage) json.RawMessage {
	var env struct {
		Request map[string]any `json:"request"`
	}
	_ = json.Unmarshal(raw, &env)

	inner := map[string]any{}
	switch subtype {
	case "initialize":
		inner = map[string]any{
			"commands":                    []any{},
			"agents":                      []any{},
			"models":                      []any{map[string]any{"value": "default", "displayName": "Default"}},
			"capabilities":                []any{},
			"current_permission_mode":     s.currentMode,
			"session_state":               "idle",
			"claude_code_version":         "2.1.334-fake",
			"output_style":                "default",
			"pid":                         os.Getpid(),
			"account":                     map[string]any{},
			"pending_permission_requests": []any{},
		}
	case "set_permission_mode":
		if m, ok := env.Request["mode"].(string); ok && m != "" {
			s.currentMode = m
		}
		inner = map[string]any{
			"mode":                    s.currentMode,
			"current_permission_mode": s.currentMode,
		}
	case "set_model":
		if m, ok := env.Request["model"].(string); ok && m != "" {
			s.currentModel = m
		}
		inner = map[string]any{
			"model": s.currentModel,
		}
	case "get_context_usage":
		inner = map[string]any{
			"used_tokens":  128,
			"total_tokens": 200000,
		}
	case "mcp_status":
		inner = map[string]any{"mcpServers": []any{}}
	case "mcp_set_servers":
		inner = map[string]any{"added": []any{}, "removed": []any{}, "errors": map[string]any{}}
	}
	resp := map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": reqID,
			"response":   inner,
		},
	}
	b, _ := json.Marshal(resp)
	return b
}

func (s *synthState) turn(userRaw json.RawMessage, userUUID string) []json.RawMessage {
	s.turnNum++
	var text string
	var u struct {
		Message struct {
			Content any `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(userRaw, &u) == nil {
		switch c := u.Message.Content.(type) {
		case string:
			text = c
		case []any:
			// Content blocks: the text, and a note for each image naming its
			// media type, decoded size and hash, so a test can tell the
			// agent received the very bytes (they never reach the logs).
			var images []string
			for _, b := range c {
				m, _ := b.(map[string]any)
				switch m["type"] {
				case "text":
					t, _ := m["text"].(string)
					text += t
				case "image", "document":
					src, _ := m["source"].(map[string]any)
					mt, _ := src["media_type"].(string)
					data, _ := src["data"].(string)
					raw, err := base64.StdEncoding.DecodeString(data)
					if err != nil {
						images = append(images, fmt.Sprintf("[%s %s undecodable]", m["type"], mt))
						continue
					}
					sum := sha256.Sum256(raw)
					images = append(images, fmt.Sprintf("[%s %s %d bytes sha256:%s]", m["type"], mt, len(raw), hex.EncodeToString(sum[:])))
				}
			}
			if len(images) > 0 {
				text = strings.Join(images, " ") + " " + text
			}
		}
	}
	if text == "" {
		text = "ok"
	}
	reply := "fakeagent: " + text
	cmdUUID := userUUID
	if cmdUUID == "" {
		cmdUUID = fmt.Sprintf("cmd-fake-%d", s.turnNum)
	}
	msgID := fmt.Sprintf("msg_fake_%d", s.turnNum)

	mustMarshal := func(v any) json.RawMessage {
		b, _ := json.Marshal(v)
		return b
	}
	out := []json.RawMessage{
		mustMarshal(map[string]any{
			"type":         "command_lifecycle",
			"command_uuid": cmdUUID,
			"state":        "queued",
			"uuid":         fmt.Sprintf("lc-q-%d", s.turnNum),
			"session_id":   s.sessionID,
		}),
		mustMarshal(map[string]any{
			"type":         "command_lifecycle",
			"command_uuid": cmdUUID,
			"state":        "started",
			"uuid":         fmt.Sprintf("lc-s-%d", s.turnNum),
			"session_id":   s.sessionID,
		}),
	}
	if !s.initEmitted {
		s.initEmitted = true
		out = append(out, mustMarshal(map[string]any{
			"type":           "system",
			"subtype":        "init",
			"session_id":     s.sessionID,
			"model":          s.currentModel,
			"permissionMode": s.currentMode,
			"tools":          []string{"Bash"},
			"uuid":           "sys-init-1",
		}))
	}
	out = append(out,
		mustMarshal(map[string]any{
			"type":       "assistant",
			"session_id": s.sessionID,
			"uuid":       fmt.Sprintf("asst-%d", s.turnNum),
			"message": map[string]any{
				"id":      msgID,
				"type":    "message",
				"role":    "assistant",
				"model":   s.currentModel,
				"content": []any{map[string]any{"type": "text", "text": reply}},
			},
		}),
		mustMarshal(map[string]any{
			"type":       "result",
			"subtype":    "success",
			"is_error":   false,
			"result":     reply,
			"session_id": s.sessionID,
			"uuid":       fmt.Sprintf("res-%d", s.turnNum),
		}),
		mustMarshal(map[string]any{
			"type":         "command_lifecycle",
			"command_uuid": cmdUUID,
			"state":        "completed",
			"uuid":         fmt.Sprintf("lc-c-%d", s.turnNum),
			"session_id":   s.sessionID,
		}),
	)
	return out
}
