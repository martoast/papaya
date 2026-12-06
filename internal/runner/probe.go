package runner

// What a machine has (docs/chat/19-providers.md, 19.5): which agent CLIs
// ("drivers") are installed, and for the ones that can be asked cheaply, who
// is signed in and which models they offer.
//
// The question is answered by papaya-runner on the machine (`papaya-runner
// probe DRIVER`, cmd/papaya-runner/probe.go), so the executable is found by
// the same rule that will launch it. This file holds the answer's shape,
// shared by both sides, and the hub's side: running the command over a
// connection it already holds and accepting only an answer that is well
// formed and bounded. The machine is not trusted to keep its answer small.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"
)

// The drivers a machine can be asked about.
const (
	DriverClaude      = "claude"
	DriverCodex       = "codex"
	DriverAntigravity = "antigravity"
)

// DriverExecutable is the bare name of a driver's executable, or "" for a
// driver that does not exist.
func DriverExecutable(driver string) string {
	switch driver {
	case DriverClaude:
		return "claude"
	case DriverCodex:
		return "codex"
	case DriverGemini, DriverAntigravity:
		return "agy"
	}
	return ""
}

// The states a probe can report. (The page knows one more, "unreachable",
// which only the hub can say: internal/providers.)
const (
	ProbeReady        = "ready"
	ProbeSignIn       = "sign_in"
	ProbeNotInstalled = "not_installed"
	ProbeUpdateNeeded = "update_needed"
	ProbeUnknown      = "unknown"
)

// Bounds on a probe's answer. papaya-runner keeps its answer inside them (it
// cuts or leaves out what does not fit); the hub refuses an answer outside
// them.
const (
	ProbeMaxOutputBytes = 256 << 10
	ProbeMaxModels      = 200
	ProbeMaxEfforts     = 8
	ProbeMaxExeLen      = 4096
	ProbeMaxMessageLen  = 2048
	ProbeMaxVersionLen  = 64
	ProbeMaxIDLen       = 128 // a model's id and label
	ProbeMaxEmailLen    = 320
	ProbeMaxWordLen     = 64 // who.kind, who.plan, an effort
)

// ProbeResult is the one JSON object `papaya-runner probe DRIVER` prints.
type ProbeResult struct {
	Driver string `json:"driver"`
	State  string `json:"state"`
	// Exe is where the executable was found on the machine. It stays on the
	// hub: the page is never told.
	Exe     string `json:"exe,omitempty"`
	Version string `json:"version,omitempty"`
	// Message is one line a person can act on, when the state is not ready.
	Message string       `json:"message,omitempty"`
	Who     *ProbeWho    `json:"who,omitempty"`
	Models  []ProbeModel `json:"models,omitempty"`
	Limits  *ProbeLimits `json:"limits,omitempty"`
}

// ProbeWho is the account the driver is signed in with, as the driver
// reports it. Email is the full address; the hub masks it before it goes
// anywhere else.
type ProbeWho struct {
	Kind  string `json:"kind"`
	Email string `json:"email,omitempty"`
	Plan  string `json:"plan,omitempty"`
}

// ProbeModel is one model the driver offers.
type ProbeModel struct {
	ID            string   `json:"id"`
	Label         string   `json:"label,omitempty"`
	IsDefault     bool     `json:"isDefault"`
	Hidden        bool     `json:"hidden"`
	Efforts       []string `json:"efforts,omitempty"`
	DefaultEffort string   `json:"defaultEffort,omitempty"`
}

// ProbeLimits are the account's usage windows.
type ProbeLimits struct {
	Primary   *ProbeWindow `json:"primary,omitempty"`
	Secondary *ProbeWindow `json:"secondary,omitempty"`
}

// ProbeWindow is one usage window: how much of it is used, how long it is,
// and when it starts over (unix seconds).
type ProbeWindow struct {
	UsedPercent float64 `json:"usedPercent"`
	WindowMins  int64   `json:"windowMins,omitempty"`
	ResetsAt    int64   `json:"resetsAt,omitempty"`
}

// ErrProbeUnsupported is returned when the papaya-runner on the machine is
// too old to know the probe subcommand.
var ErrProbeUnsupported = errors.New("runner: papaya-runner on the machine does not know probe (it is older than this hub)")

// probeTimeout bounds the whole probe as the hub sees it. The runner's own
// deadline for the driver is 20 s (cmd/papaya-runner/probe.go), so the
// runner normally answers "unknown" itself before this fires.
const probeTimeout = 30 * time.Second

// ProbeOn asks the machine, on a connection the caller already holds and has
// checked, what it has for one driver. It runs `papaya-runner probe DRIVER`
// the way ReadyOn runs resolve and accepts only one well-formed, bounded
// answer about that driver (ParseProbeOutput).
//
// It installs nothing: when papaya-runner is not on the machine the error is
// ErrRunnerMissing, and when it is too old to know probe, ErrProbeUnsupported.
func (c *SSHClient) ProbeOn(ctx context.Context, sshClient *ssh.Client, driver string) (ProbeResult, error) {
	return c.ProbeOnWithToken(ctx, sshClient, driver, "", 0)
}

// ProbeOnWithToken is ProbeOn with an optional short-lived access token
// delivered over stdin (`--token-stdin`), never in argv, env, or logs.
func (c *SSHClient) ProbeOnWithToken(ctx context.Context, sshClient *ssh.Client, driver, token string, expiresAt int64) (ProbeResult, error) {
	if sshClient == nil {
		return ProbeResult{}, errors.New("runner: no connection to check the machine on")
	}
	if DriverExecutable(driver) == "" {
		return ProbeResult{}, fmt.Errorf("runner: unknown driver %q", driver)
	}
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cmd := c.runnerCmdPrefix() + " probe " + shellQuote(driver)
	var stdin []byte
	if token != "" {
		cmd = c.runnerCmdPrefix() + " probe --token-stdin " + shellQuote(driver)
		var err error
		stdin, err = json.Marshal(struct {
			Token     string `json:"token"`
			ExpiresAt int64  `json:"expiresAt"`
		}{Token: token, ExpiresAt: expiresAt})
		if err != nil {
			return ProbeResult{}, errors.New("runner: could not encode probe credential")
		}
		stdin = append(stdin, '\n')
		defer clear(stdin)
	}
	out, stderr, err := c.execCaptureOnClient(pctx, sshClient, cmd, stdin)
	if err != nil {
		if pctx.Err() != nil {
			return ProbeResult{}, fmt.Errorf("runner: the probe of %s did not answer: %w", driver, pctx.Err())
		}
		return ProbeResult{}, classifyProbeError(err, string(stderr))
	}
	return ParseProbeOutput(out, driver)
}

// classifyProbeError names a probe command that failed: the runner absent
// (ErrRunnerMissing), too old (ErrProbeUnsupported), or its own message.
func classifyProbeError(waitErr error, stderr string) error {
	if isMissingBinaryExit(waitErr) {
		return ErrRunnerMissing
	}
	if len(stderr) > 8<<10 {
		stderr = stderr[:8<<10]
	}
	why := strings.TrimSpace(stderr)
	if code, ok := extractSSHExitStatus(waitErr); ok && code != 0 && probeUnsupportedMessage(why) {
		return ErrProbeUnsupported
	}
	why = strings.TrimPrefix(why, cliPrefix)
	if why == "" {
		why = waitErr.Error()
	}
	return fmt.Errorf("runner: probe: %s", why)
}

// probeUnsupportedMessage tells whether stderr is an older papaya-runner
// refusing a subcommand it does not have.
func probeUnsupportedMessage(stderr string) bool {
	return strings.Contains(stderr, cliPrefix+`unknown subcommand "probe"`)
}

// ParseProbeOutput reads the output of `papaya-runner probe DRIVER`: exactly
// one JSON object about that driver, nothing after it, inside the bounds
// above. Anything else is an error; nothing is cut to fit, since an answer
// outside the bounds did not come from a working papaya-runner.
func ParseProbeOutput(out []byte, driver string) (ProbeResult, error) {
	if len(out) > ProbeMaxOutputBytes {
		return ProbeResult{}, fmt.Errorf("runner: probe output is %d bytes, over the %d allowed", len(out), ProbeMaxOutputBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	var r ProbeResult
	if err := dec.Decode(&r); err != nil {
		return ProbeResult{}, fmt.Errorf("runner: probe output is not a JSON object: %w", err)
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return ProbeResult{}, errors.New("runner: probe output has data after its JSON object")
	}
	if r.Driver != driver {
		return ProbeResult{}, fmt.Errorf("runner: probe answered about %q, not %q", clip(r.Driver, 32), driver)
	}
	if err := r.Validate(); err != nil {
		return ProbeResult{}, err
	}
	return r, nil
}

// Validate says why the result is not one a working papaya-runner prints,
// or nil.
func (r *ProbeResult) Validate() error {
	switch r.State {
	case ProbeReady, ProbeSignIn, ProbeNotInstalled, ProbeUpdateNeeded, ProbeUnknown:
	default:
		return fmt.Errorf("runner: probe state %q is not one this hub knows", clip(r.State, 32))
	}
	if err := firstErr(
		checkText("driver", r.Driver, ProbeMaxWordLen),
		checkText("exe", r.Exe, ProbeMaxExeLen),
		checkText("version", r.Version, ProbeMaxVersionLen),
		checkText("message", r.Message, ProbeMaxMessageLen),
	); err != nil {
		return err
	}
	if w := r.Who; w != nil {
		if err := firstErr(
			checkText("who.kind", w.Kind, ProbeMaxWordLen),
			checkText("who.email", w.Email, ProbeMaxEmailLen),
			checkText("who.plan", w.Plan, ProbeMaxWordLen),
		); err != nil {
			return err
		}
	}
	if len(r.Models) > ProbeMaxModels {
		return fmt.Errorf("runner: probe lists %d models, over the %d allowed", len(r.Models), ProbeMaxModels)
	}
	for i := range r.Models {
		m := &r.Models[i]
		if m.ID == "" {
			return fmt.Errorf("runner: probe model %d has no id", i)
		}
		if len(m.Efforts) > ProbeMaxEfforts {
			return fmt.Errorf("runner: probe model %d lists %d efforts, over the %d allowed", i, len(m.Efforts), ProbeMaxEfforts)
		}
		if err := firstErr(
			checkText("model id", m.ID, ProbeMaxIDLen),
			checkText("model label", m.Label, ProbeMaxIDLen),
			checkText("model defaultEffort", m.DefaultEffort, ProbeMaxWordLen),
		); err != nil {
			return err
		}
		for _, e := range m.Efforts {
			if e == "" {
				return fmt.Errorf("runner: probe model %d has an empty effort", i)
			}
			if err := checkText("model effort", e, ProbeMaxWordLen); err != nil {
				return err
			}
		}
	}
	if l := r.Limits; l != nil {
		for _, w := range []*ProbeWindow{l.Primary, l.Secondary} {
			if w == nil {
				continue
			}
			if math.IsNaN(w.UsedPercent) || w.UsedPercent < 0 || w.UsedPercent > 100 {
				return errors.New("runner: probe limit usedPercent is outside 0..100")
			}
			if w.WindowMins < 0 || w.ResetsAt < 0 {
				return errors.New("runner: probe limit has a negative window or reset time")
			}
		}
	}
	return nil
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// checkText accepts a string of at most max bytes with no control
// characters (they have no place in a path, a name or one line of message,
// and the hub shows these strings and writes them to its log).
func checkText(field, s string, max int) error {
	if len(s) > max {
		return fmt.Errorf("runner: probe %s is %d bytes, over the %d allowed", field, len(s), max)
	}
	if !utf8.ValidString(s) {
		return fmt.Errorf("runner: probe %s is not valid UTF-8", field)
	}
	for _, c := range s {
		if c < 0x20 || c == 0x7f {
			return fmt.Errorf("runner: probe %s has a control character", field)
		}
	}
	return nil
}

func clip(s string, max int) string {
	if len(s) > max {
		return strings.ToValidUTF8(s[:max], "") + "…"
	}
	return s
}

// ProbeText makes a string from a driver fit a field of at most max bytes:
// control characters become spaces, invalid UTF-8 is dropped, the ends are
// trimmed and what is over is cut at a character boundary. papaya-runner
// uses it for text that may be cut (a message, a label); an identifier that
// does not fit is left out instead (ProbeWord).
func ProbeText(s string, max int) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(c rune) rune {
		if c < 0x20 || c == 0x7f {
			return ' '
		}
		return c
	}, s)
	s = strings.TrimSpace(s)
	if len(s) > max {
		s = strings.TrimSpace(strings.ToValidUTF8(s[:max], ""))
	}
	return s
}

// ProbeWord returns s when it can stand in a field of at most max bytes as
// it is (checkText's rule), and "" when it cannot: an identifier is never
// cut, since a cut one names something else.
func ProbeWord(s string, max int) string {
	if s == "" || checkText("", s, max) != nil {
		return ""
	}
	return s
}
