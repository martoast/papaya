package runner_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/sshx"
	"github.com/martoast/papaya/test/harness"
)

const goodProbe = `{"driver":"codex","state":"ready","exe":"/home/a/.local/bin/codex","version":"0.174.0",
 "who":{"kind":"chatgpt","email":"alexander@example.com","plan":"plus"},
 "models":[{"id":"gpt-x","label":"GPT-X","isDefault":true,"hidden":false,"efforts":["low","medium","high"],"defaultEffort":"medium"}],
 "limits":{"primary":{"usedPercent":12,"windowMins":300,"resetsAt":1799091359},"secondary":{"usedPercent":40.5}}}`

func TestParseProbeOutputAccepts(t *testing.T) {
	r, err := runner.ParseProbeOutput([]byte(goodProbe+"\n"), "codex")
	require.NoError(t, err)
	require.Equal(t, runner.ProbeResult{
		Driver: "codex", State: runner.ProbeReady, Exe: "/home/a/.local/bin/codex", Version: "0.174.0",
		Who: &runner.ProbeWho{Kind: "chatgpt", Email: "alexander@example.com", Plan: "plus"},
		Models: []runner.ProbeModel{{
			ID: "gpt-x", Label: "GPT-X", IsDefault: true, Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium",
		}},
		Limits: &runner.ProbeLimits{
			Primary:   &runner.ProbeWindow{UsedPercent: 12, WindowMins: 300, ResetsAt: 1799091359},
			Secondary: &runner.ProbeWindow{UsedPercent: 40.5},
		},
	}, r)

	for _, state := range []string{"ready", "sign_in", "not_installed", "update_needed", "unknown"} {
		r, err := runner.ParseProbeOutput([]byte(`  {"driver":"claude","state":"`+state+`"}`+" \n\n"), "claude")
		require.NoError(t, err, state)
		require.Equal(t, runner.ProbeResult{Driver: "claude", State: state}, r)
	}

	// A field this hub does not know (a newer runner's) is passed over.
	_, err = runner.ParseProbeOutput([]byte(`{"driver":"codex","state":"ready","somethingNew":{"a":[1,2]}}`), "codex")
	require.NoError(t, err)

	// Text at the bounds is accepted.
	atBounds := runner.ProbeResult{
		Driver: "codex", State: runner.ProbeNotInstalled,
		Exe:     "/" + strings.Repeat("e", runner.ProbeMaxExeLen-1),
		Version: strings.Repeat("1", runner.ProbeMaxVersionLen),
		Message: strings.Repeat("m", runner.ProbeMaxMessageLen),
	}
	raw, err := json.Marshal(atBounds)
	require.NoError(t, err)
	got, err := runner.ParseProbeOutput(raw, "codex")
	require.NoError(t, err)
	require.Equal(t, atBounds, got)
}

func TestParseProbeOutputRefuses(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	models := func(n int) string {
		var b strings.Builder
		for i := 0; i < n; i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `{"id":"m%d"}`, i)
		}
		return b.String()
	}
	efforts := strings.TrimSuffix(strings.Repeat(`"e",`, runner.ProbeMaxEfforts+1), ",")
	for name, c := range map[string]struct{ out, why string }{
		"nothing":               {``, "not a JSON object"},
		"not json":              {`papaya-runner: something went wrong`, "not a JSON object"},
		"an array":              {`[{"driver":"codex","state":"ready"}]`, "not a JSON object"},
		"a string":              {`"ready"`, "not a JSON object"},
		"cut short":             {`{"driver":"codex","state":"rea`, "not a JSON object"},
		"a wrong type":          {`{"driver":"codex","state":"ready","models":"all"}`, "not a JSON object"},
		"two objects":           {goodProbe + "\n" + goodProbe, "data after its JSON object"},
		"trailing text":         {goodProbe + "\nbye", "data after its JSON object"},
		"a trailing brace":      {goodProbe + "}", "data after its JSON object"},
		"null":                  {`null`, `answered about ""`},
		"another driver":        {`{"driver":"claude","state":"ready"}`, `answered about "claude", not "codex"`},
		"no driver":             {`{"state":"ready"}`, `answered about ""`},
		"an unknown state":      {`{"driver":"codex","state":"unreachable"}`, `state "unreachable" is not one this hub knows`},
		"no state":              {`{"driver":"codex"}`, `state "" is not one this hub knows`},
		"a state in other case": {`{"driver":"codex","state":"Ready"}`, "is not one this hub knows"},
		"too many models":       {`{"driver":"codex","state":"ready","models":[` + models(runner.ProbeMaxModels+1) + `]}`, "lists 201 models"},
		"a model with no id":    {`{"driver":"codex","state":"ready","models":[{"label":"x"}]}`, "model 0 has no id"},
		"a long model id":       {`{"driver":"codex","state":"ready","models":[{"id":"` + long(runner.ProbeMaxIDLen+1) + `"}]}`, "model id is 129 bytes"},
		"a long model label":    {`{"driver":"codex","state":"ready","models":[{"id":"m","label":"` + long(runner.ProbeMaxIDLen+1) + `"}]}`, "model label is 129 bytes"},
		"too many efforts":      {`{"driver":"codex","state":"ready","models":[{"id":"m","efforts":[` + efforts + `]}]}`, "lists 9 efforts"},
		"a long effort":         {`{"driver":"codex","state":"ready","models":[{"id":"m","efforts":["` + long(65) + `"]}]}`, "model effort is 65 bytes"},
		"an empty effort":       {`{"driver":"codex","state":"ready","models":[{"id":"m","efforts":[""]}]}`, "empty effort"},
		"a long default effort": {`{"driver":"codex","state":"ready","models":[{"id":"m","defaultEffort":"` + long(65) + `"}]}`, "model defaultEffort is 65 bytes"},
		"a long exe":            {`{"driver":"codex","state":"ready","exe":"/` + long(runner.ProbeMaxExeLen) + `"}`, "exe is 4097 bytes"},
		"a long version":        {`{"driver":"codex","state":"ready","version":"` + long(65) + `"}`, "version is 65 bytes"},
		"a long message":        {`{"driver":"codex","state":"unknown","message":"` + long(runner.ProbeMaxMessageLen+1) + `"}`, "message is 2049 bytes"},
		"a long email":          {`{"driver":"codex","state":"ready","who":{"kind":"chatgpt","email":"` + long(321) + `"}}`, "who.email is 321 bytes"},
		"a long kind":           {`{"driver":"codex","state":"ready","who":{"kind":"` + long(65) + `"}}`, "who.kind is 65 bytes"},
		"a long plan":           {`{"driver":"codex","state":"ready","who":{"kind":"k","plan":"` + long(65) + `"}}`, "who.plan is 65 bytes"},
		"a line break":          {`{"driver":"codex","state":"unknown","message":"one\ntwo"}`, "message has a control character"},
		"an escape sequence":    {`{"driver":"codex","state":"ready","models":[{"id":"m","label":"\u001b[31mred"}]}`, "model label has a control character"},
		"a nul in the email":    {`{"driver":"codex","state":"ready","who":{"kind":"k","email":"a\u0000@b"}}`, "who.email has a control character"},
		"over 100 percent":      {`{"driver":"codex","state":"ready","limits":{"primary":{"usedPercent":101}}}`, "outside 0..100"},
		"a negative percent":    {`{"driver":"codex","state":"ready","limits":{"secondary":{"usedPercent":-1}}}`, "outside 0..100"},
		"a negative reset":      {`{"driver":"codex","state":"ready","limits":{"primary":{"usedPercent":1,"resetsAt":-1}}}`, "negative window or reset"},
		"a huge number":         {`{"driver":"codex","state":"ready","limits":{"primary":{"usedPercent":1e999}}}`, "not a JSON object"},
	} {
		t.Run(name, func(t *testing.T) {
			r, err := runner.ParseProbeOutput([]byte(c.out), "codex")
			require.ErrorContains(t, err, c.why)
			require.Equal(t, runner.ProbeResult{}, r, "nothing of a refused answer is returned")
			require.Less(t, len(err.Error()), 300, "the error does not carry the machine's text along")
		})
	}

	t.Run("more output than allowed", func(t *testing.T) {
		pad := strings.Repeat(" ", runner.ProbeMaxOutputBytes)
		_, err := runner.ParseProbeOutput([]byte(`{"driver":"codex","state":"ready"}`+pad), "codex")
		require.ErrorContains(t, err, "over the 262144 allowed")
		// One byte less is read.
		ok := `{"driver":"codex","state":"ready"}`
		_, err = runner.ParseProbeOutput([]byte(ok+pad[:runner.ProbeMaxOutputBytes-len(ok)]), "codex")
		require.NoError(t, err)
	})
}

func TestDriverExecutable(t *testing.T) {
	require.Equal(t, "claude", runner.DriverExecutable("claude"))
	require.Equal(t, "codex", runner.DriverExecutable("codex"))
	require.Equal(t, "agy", runner.DriverExecutable("gemini"))
	require.Equal(t, "agy", runner.DriverExecutable("antigravity"))
	for _, d := range []string{"", "other", "agy", "Codex", "codex ", "/bin/sh"} {
		require.Equal(t, "", runner.DriverExecutable(d), d)
	}
}

func TestProbeTextAndWord(t *testing.T) {
	require.Equal(t, "one two  three", runner.ProbeText("  one\ntwo\t\x00three\x7f ", 100))
	require.Equal(t, "abc", runner.ProbeText("abcdef", 3))
	require.Equal(t, "é", runner.ProbeText("éé", 3), "cut at a character boundary")
	require.Equal(t, "ab", runner.ProbeText("a\xffb", 10))
	require.Equal(t, "", runner.ProbeText(" \n ", 10))

	require.Equal(t, "gpt-x", runner.ProbeWord("gpt-x", 5))
	require.Equal(t, "", runner.ProbeWord("gpt-x1", 5), "an identifier is never cut")
	require.Equal(t, "", runner.ProbeWord("a\nb", 10))
	require.Equal(t, "", runner.ProbeWord("a\xffb", 10))
	require.Equal(t, "", runner.ProbeWord("", 10))
}

// probeMachine is a machine whose papaya-runner answers probe as told.
type probeMachine struct {
	mu     sync.Mutex
	execs  []string
	stdins []string
	stdout string
	stderr string
	exit   uint32
	hang   bool
}

func (m *probeMachine) handle(_ string, cmd string, ch ssh.Channel, req *ssh.Request) {
	_ = req.Reply(true, nil)
	m.mu.Lock()
	m.execs = append(m.execs, cmd)
	stdout, stderr, exit, hang := m.stdout, m.stderr, m.exit, m.hang
	m.mu.Unlock()
	if hang {
		return
	}
	inBytes, _ := io.ReadAll(ch)
	m.mu.Lock()
	m.stdins = append(m.stdins, string(inBytes))
	m.mu.Unlock()
	_, _ = io.WriteString(ch, stdout)
	_, _ = io.WriteString(ch.Stderr(), stderr)
	sendExitStatus(ch, exit)
}

func (m *probeMachine) commands() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.execs...)
}

func (m *probeMachine) stdinLines() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.stdins...)
}

func probeConn(t *testing.T, m *probeMachine) (*runner.SSHClient, *ssh.Client) {
	t.Helper()
	srv := newFaultSSHServer(t, m.handle)
	pool := sshx.NewPool(harness.NewCountingDialer(map[string]string{"devbox-1": srv.addr}), sshx.Config{
		UseTailscaleSSH: true,
		KnownHostsPath:  srv.knownHostsFile(t, "devbox-1"),
	})
	t.Cleanup(pool.CloseAll)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, release, err := pool.Acquire(ctx, "devbox-1", "dev")
	require.NoError(t, err)
	t.Cleanup(release)
	// The probe runs on the connection it is given, never one of its own.
	client, err := runner.NewSSHClient(runner.SSHClientConfig{Acquirer: &refusingAcquirer{}, StateDir: "$HOME/st ate"})
	require.NoError(t, err)
	return client, conn
}

func TestProbeOn(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	t.Run("an answer", func(t *testing.T) {
		m := &probeMachine{stdout: goodProbe + "\n"}
		client, conn := probeConn(t, m)
		r, err := client.ProbeOn(ctx, conn, "codex")
		require.NoError(t, err)
		require.Equal(t, runner.ProbeReady, r.State)
		require.Equal(t, "alexander@example.com", r.Who.Email)
		// The command resolve is run with, and the driver quoted.
		require.Equal(t, []string{`"$HOME/"'.local/share/papaya/bin/papaya-runner' --state-dir "$HOME/"'st ate' probe 'codex'`}, m.commands())
	})
	t.Run("an answer about another driver", func(t *testing.T) {
		m := &probeMachine{stdout: goodProbe}
		client, conn := probeConn(t, m)
		_, err := client.ProbeOn(ctx, conn, "claude")
		require.ErrorContains(t, err, `answered about "codex", not "claude"`)
	})
	t.Run("a driver that does not exist is not sent", func(t *testing.T) {
		m := &probeMachine{stdout: goodProbe}
		client, conn := probeConn(t, m)
		_, err := client.ProbeOn(ctx, conn, "codex'; rm -rf ~; '")
		require.ErrorContains(t, err, "unknown driver")
		require.Empty(t, m.commands())
	})
	t.Run("no connection", func(t *testing.T) {
		client, err := runner.NewSSHClient(runner.SSHClientConfig{Acquirer: &refusingAcquirer{}})
		require.NoError(t, err)
		_, err = client.ProbeOn(ctx, nil, "codex")
		require.ErrorContains(t, err, "no connection")
	})
	t.Run("a runner too old to know probe", func(t *testing.T) {
		m := &probeMachine{stderr: "papaya-runner: unknown subcommand \"probe\"\n", exit: 1}
		client, conn := probeConn(t, m)
		_, err := client.ProbeOn(ctx, conn, "codex")
		require.ErrorIs(t, err, runner.ErrProbeUnsupported)
		require.NotErrorIs(t, err, runner.ErrRunnerMissing)
	})
	t.Run("no runner", func(t *testing.T) {
		for _, code := range []uint32{126, 127} {
			m := &probeMachine{stderr: "sh: 1: papaya-runner: not found\n", exit: code}
			client, conn := probeConn(t, m)
			_, err := client.ProbeOn(ctx, conn, "codex")
			require.ErrorIs(t, err, runner.ErrRunnerMissing)
			require.NotErrorIs(t, err, runner.ErrProbeUnsupported)
		}
	})
	t.Run("the runner's own failure", func(t *testing.T) {
		m := &probeMachine{stdout: goodProbe, stderr: "papaya-runner: usage: papaya-runner probe [--timeout D] <claude|codex|antigravity>\n", exit: 1}
		client, conn := probeConn(t, m)
		_, err := client.ProbeOn(ctx, conn, "codex")
		require.ErrorContains(t, err, "runner: probe: usage: papaya-runner probe")
		require.NotErrorIs(t, err, runner.ErrProbeUnsupported)
		require.NotErrorIs(t, err, runner.ErrRunnerMissing)
	})
	t.Run("a failure that only looks like an old runner", func(t *testing.T) {
		// The words without the runner's prefix are somebody else's.
		m := &probeMachine{stderr: "unknown subcommand \"probe\"\n", exit: 1}
		client, conn := probeConn(t, m)
		_, err := client.ProbeOn(ctx, conn, "codex")
		require.Error(t, err)
		require.NotErrorIs(t, err, runner.ErrProbeUnsupported)
	})
	t.Run("output that is not an answer", func(t *testing.T) {
		m := &probeMachine{stdout: "Welcome to devbox-1\n" + goodProbe}
		client, conn := probeConn(t, m)
		_, err := client.ProbeOn(ctx, conn, "codex")
		require.ErrorContains(t, err, "not a JSON object")
	})
	t.Run("more output than allowed", func(t *testing.T) {
		m := &probeMachine{stdout: goodProbe + strings.Repeat("\n", runner.ProbeMaxOutputBytes)}
		client, conn := probeConn(t, m)
		_, err := client.ProbeOn(ctx, conn, "codex")
		require.ErrorContains(t, err, "over the 262144 allowed")
	})
	t.Run("a machine that does not answer", func(t *testing.T) {
		m := &probeMachine{hang: true}
		client, conn := probeConn(t, m)
		short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := client.ProbeOn(short, conn, "codex")
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorContains(t, err, "did not answer")
		require.Less(t, time.Since(start), 10*time.Second)
	})
	t.Run("gemini driver", func(t *testing.T) {
		m := &probeMachine{stdout: `{"driver":"gemini","state":"ready","version":"1.5.25","models":[{"id":"gemini-4-neon-medium","label":"Gemini 4 Neon","isDefault":true}]}` + "\n"}
		client, conn := probeConn(t, m)
		r, err := client.ProbeOn(ctx, conn, "gemini")
		require.NoError(t, err)
		require.Equal(t, runner.ProbeReady, r.State)
		require.Equal(t, "gemini", r.Driver)
		require.Equal(t, []string{`"$HOME/"'.local/share/papaya/bin/papaya-runner' --state-dir "$HOME/"'st ate' probe 'gemini'`}, m.commands())
	})
	t.Run("with hub token on stdin", func(t *testing.T) {
		m := &probeMachine{stdout: goodProbe + "\n"}
		client, conn := probeConn(t, m)
		r, err := client.ProbeOnWithToken(ctx, conn, "codex", "secret-probe-tok", 1900000000000)
		require.NoError(t, err)
		require.Equal(t, runner.ProbeReady, r.State)
		cmds := m.commands()
		require.Equal(t, []string{`"$HOME/"'.local/share/papaya/bin/papaya-runner' --state-dir "$HOME/"'st ate' probe --token-stdin 'codex'`}, cmds)
		require.NotContains(t, cmds[0], "secret-probe-tok")
		ins := m.stdinLines()
		require.Len(t, ins, 1)
		require.Contains(t, ins[0], `"token":"secret-probe-tok"`)
		require.Contains(t, ins[0], `"expiresAt":1900000000000`)
	})
}
