package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/martoast/papaya/internal/runner"
)

const geminiSignInMessage = "Gemini is not signed in on this machine"

// probeGemini starts `agy acp --disable-telemetry`, sends initialize +
// session/new in a throwaway directory, extracts models + thought_level
// efforts, and kills the process group before returning.
func probeGemini(exe string, timeout time.Duration) runner.ProbeResult {
	return probeGeminiWithCred(exe, timeout, probeCred{})
}

func probeGeminiWithCred(exe string, timeout time.Duration, cred probeCred) runner.ProbeResult {
	res := runner.ProbeResult{
		Driver:  runner.DriverGemini,
		Version: versionOf(exe, probeVersionTimeout),
	}

	tmpDir, err := os.MkdirTemp("", "papaya-probe-gemini-*")
	if err != nil {
		res.State = runner.ProbeUnknown
		res.Message = "could not create temporary probe directory"
		return res
	}
	_ = os.Chmod(tmpDir, 0o700)
	defer os.RemoveAll(tmpDir)

	workDir := filepath.Join(tmpDir, "work")
	if err := os.Mkdir(workDir, 0o700); err != nil {
		res.State = runner.ProbeUnknown
		res.Message = "could not create temporary probe work directory"
		return res
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, exe, "acp", "--disable-telemetry")
	cmd.Dir = workDir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if len(cred.token) > 0 {
		agentHome := filepath.Join(tmpDir, "home")
		tokPath := filepath.Join(agentHome, ".gemini", "antigravity-cli", "antigravity-oauth-token")
		if err := writeGeminiTokenFile(tokPath, cred.token, cred.expiresAt); err != nil {
			res.State = runner.ProbeUnknown
			res.Message = "could not write temporary gemini probe credential"
			return res
		}
		env := filteredEnv(os.Environ(), "HOME")
		cmd.Env = append(env, "HOME="+agentHome)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		res.State = runner.ProbeUnknown
		res.Message = "could not open stdin for agy acp"
		return res
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		res.State = runner.ProbeUnknown
		res.Message = "could not open stdout for agy acp"
		return res
	}
	cmd.Stderr = io.Discard

	if err := cmd.Start(); err != nil {
		res.State = runner.ProbeUnknown
		res.Message = fmt.Sprintf("could not start agy acp: %v", err)
		return res
	}
	pgid := cmd.Process.Pid
	defer func() {
		_ = stdin.Close()
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		_ = cmd.Wait()
	}()

	type lineMsg struct {
		raw []byte
		err error
	}
	lines := make(chan lineMsg, 8)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 8192), codexMaxLineBytes)
		for sc.Scan() {
			lines <- lineMsg{raw: append([]byte(nil), sc.Bytes()...)}
		}
		if err := sc.Err(); err != nil {
			lines <- lineMsg{err: err}
		}
	}()

	send := func(v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		_, err = stdin.Write(append(b, '\n'))
		return err
	}

	readResp := func(wantID int) (json.RawMessage, *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}, error) {
		for {
			select {
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case msg, ok := <-lines:
				if !ok {
					return nil, nil, io.EOF
				}
				if msg.err != nil {
					return nil, nil, msg.err
				}
				var env struct {
					ID     *int            `json:"id"`
					Result json.RawMessage `json:"result"`
					Error  *struct {
						Code    int    `json:"code"`
						Message string `json:"message"`
					} `json:"error"`
				}
				if json.Unmarshal(msg.raw, &env) != nil || env.ID == nil || *env.ID != wantID {
					continue
				}
				return env.Result, env.Error, nil
			}
		}
	}

	if err := send(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{
			"protocolVersion":    1,
			"clientCapabilities": map[string]any{"fs": map[string]any{"readTextFile": false, "writeTextFile": false}},
		},
	}); err != nil {
		res.State = runner.ProbeUnknown
		res.Message = "could not send ACP initialize"
		return res
	}
	initRaw, initErr, err := readResp(1)
	if err != nil || initErr != nil {
		res.State = runner.ProbeUnknown
		res.Message = "agy acp did not answer initialize"
		return res
	}
	var initRes struct {
		AgentInfo struct {
			Version string `json:"version"`
		} `json:"agentInfo"`
	}
	if json.Unmarshal(initRaw, &initRes) == nil && initRes.AgentInfo.Version != "" {
		res.Version = runner.ProbeWord(initRes.AgentInfo.Version, runner.ProbeMaxVersionLen)
	}

	if err := send(map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "session/new",
		"params": map[string]any{"cwd": workDir, "mcpServers": []any{}},
	}); err != nil {
		res.State = runner.ProbeUnknown
		res.Message = "could not send ACP session/new"
		return res
	}
	sessRaw, sessErr, err := readResp(2)
	if err != nil {
		res.State = runner.ProbeUnknown
		res.Message = "agy acp did not answer session/new"
		return res
	}
	if sessErr != nil {
		low := strings.ToLower(sessErr.Message)
		if sessErr.Code == -32000 || strings.Contains(low, "auth") || strings.Contains(low, "login") {
			res.State = runner.ProbeSignIn
			res.Message = geminiSignInMessage
			return res
		}
		res.State = runner.ProbeUnknown
		res.Message = runner.ProbeText(sessErr.Message, runner.ProbeMaxMessageLen)
		return res
	}

	res.State = runner.ProbeReady
	res.Models = parseGeminiProbeModels(sessRaw)
	return res
}

func parseGeminiProbeModels(raw json.RawMessage) []runner.ProbeModel {
	var sess struct {
		Models struct {
			CurrentModelID  string `json:"currentModelId"`
			AvailableModels []struct {
				ModelID string `json:"modelId"`
				Name    string `json:"name"`
			} `json:"availableModels"`
		} `json:"models"`
		ConfigOptions []struct {
			ID           string `json:"id"`
			Category     string `json:"category"`
			CurrentValue string `json:"currentValue"`
			Options      []struct {
				Value string `json:"value"`
				Name  string `json:"name"`
			} `json:"options"`
		} `json:"configOptions"`
	}
	if json.Unmarshal(raw, &sess) != nil {
		return nil
	}

	// Extract thought_level / reasoning effort options if ACP configOptions reports them.
	var efforts []string
	var defaultEffort string
	for _, co := range sess.ConfigOptions {
		if co.ID == "thought_level" || co.Category == "reasoning" {
			defaultEffort = runner.ProbeWord(co.CurrentValue, runner.ProbeMaxWordLen)
			for _, o := range co.Options {
				if w := runner.ProbeWord(o.Value, runner.ProbeMaxWordLen); w != "" && len(efforts) < runner.ProbeMaxEfforts {
					efforts = append(efforts, w)
				}
			}
			break
		}
	}

	var rawModels []geminiRawModel
	currentID := sess.Models.CurrentModelID
	for _, m := range sess.Models.AvailableModels {
		id := runner.ProbeWord(m.ModelID, runner.ProbeMaxIDLen)
		if id == "" {
			continue
		}
		rawModels = append(rawModels, geminiRawModel{
			id:   id,
			name: runner.ProbeText(m.Name, runner.ProbeMaxIDLen),
		})
	}

	// Fallback to configOptions[model] if availableModels was empty.
	if len(rawModels) == 0 {
		for _, co := range sess.ConfigOptions {
			if co.ID == "model" || co.Category == "model" {
				if currentID == "" {
					currentID = co.CurrentValue
				}
				for _, o := range co.Options {
					id := runner.ProbeWord(o.Value, runner.ProbeMaxIDLen)
					if id == "" {
						continue
					}
					rawModels = append(rawModels, geminiRawModel{
						id:   id,
						name: runner.ProbeText(o.Name, runner.ProbeMaxIDLen),
					})
				}
				break
			}
		}
	}

	return foldGeminiModels(rawModels, currentID, efforts, defaultEffort)
}

type geminiRawModel struct {
	id   string
	name string
}

var geminiEffortOrder = []string{"minimal", "low", "medium", "high", "xhigh", "max"}

func splitGeminiEffortSuffix(id, name string) (base, effort, baseLabel string, hasLabelSuffix bool, ok bool) {
	lowID := strings.ToLower(id)
	for _, ef := range geminiEffortOrder {
		suf := "-" + ef
		if strings.HasSuffix(lowID, suf) && len(id) > len(suf) {
			b := id[:len(id)-len(suf)]
			lbl := strings.TrimSpace(name)
			lowLbl := strings.ToLower(lbl)
			paren := " (" + ef + ")"
			if strings.HasSuffix(lowLbl, paren) {
				lbl = strings.TrimSpace(lbl[:len(lbl)-len(paren)])
				hasLabelSuffix = true
			}
			return b, ef, lbl, hasLabelSuffix, true
		}
	}
	return id, "", name, false, false
}

func foldGeminiModels(raw []geminiRawModel, currentID string, fallbackEfforts []string, fallbackDefaultEffort string) []runner.ProbeModel {
	type variant struct {
		id             string
		name           string
		effort         string
		baseLabel      string
		hasLabelSuffix bool
	}
	type group struct {
		base     string
		variants []variant
	}
	groups := map[string]*group{}
	type item struct {
		folded bool
		base   string
		raw    geminiRawModel
	}
	var order []item
	for _, m := range raw {
		base, ef, baseLbl, hasLblSuf, ok := splitGeminiEffortSuffix(m.id, m.name)
		if ok {
			g, exists := groups[base]
			if !exists {
				g = &group{base: base}
				groups[base] = g
				order = append(order, item{folded: true, base: base})
			}
			g.variants = append(g.variants, variant{
				id:             m.id,
				name:           m.name,
				effort:         ef,
				baseLabel:      baseLbl,
				hasLabelSuffix: hasLblSuf,
			})
		} else {
			order = append(order, item{folded: false, raw: m})
		}
	}

	var out []runner.ProbeModel
	for _, it := range order {
		if len(out) >= runner.ProbeMaxModels {
			break
		}
		if !it.folded {
			lbl := it.raw.name
			if lbl == "" {
				lbl = it.raw.id
			}
			out = append(out, runner.ProbeModel{
				ID:            it.raw.id,
				Label:         lbl,
				IsDefault:     currentID != "" && it.raw.id == currentID,
				Efforts:       append([]string(nil), fallbackEfforts...),
				DefaultEffort: fallbackDefaultEffort,
			})
			continue
		}
		g := groups[it.base]
		if len(g.variants) == 1 && !g.variants[0].hasLabelSuffix {
			v := g.variants[0]
			lbl := v.name
			if lbl == "" {
				lbl = v.id
			}
			out = append(out, runner.ProbeModel{
				ID:            v.id,
				Label:         lbl,
				IsDefault:     currentID != "" && v.id == currentID,
				Efforts:       append([]string(nil), fallbackEfforts...),
				DefaultEffort: fallbackDefaultEffort,
			})
			continue
		}
		present := map[string]bool{}
		var lbl string
		var isDef bool
		var defEff string
		for _, v := range g.variants {
			present[v.effort] = true
			if lbl == "" && v.baseLabel != "" {
				lbl = v.baseLabel
			}
			if currentID != "" && v.id == currentID {
				isDef = true
				defEff = v.effort
			}
		}
		if lbl == "" {
			lbl = g.base
		}
		var effs []string
		for _, ef := range geminiEffortOrder {
			if present[ef] && len(effs) < runner.ProbeMaxEfforts {
				effs = append(effs, ef)
			}
		}
		if defEff == "" {
			if present["medium"] {
				defEff = "medium"
			} else if len(effs) > 0 {
				defEff = effs[0]
			}
		}
		out = append(out, runner.ProbeModel{
			ID:            g.base,
			Label:         lbl,
			IsDefault:     isDef,
			Efforts:       effs,
			DefaultEffort: defEff,
		})
	}
	return out
}
