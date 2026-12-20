package httpapi

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
)

// Native session scan and import routes (docs/chat/06-machines-sessions.md §6.4):
//
//	GET  /api/chat/sessions/scan?machine=<name>[&agent=<claude|codex|gemini>]
//	POST /api/chat/sessions/import

const (
	refusalSessionLive = "session_live"
	refusalImportOff   = "import_off"
)

var validImportSessionIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{1,127}$`)

type scannedSessionView struct {
	runner.NativeSession
	AlreadyImported bool   `json:"alreadyImported"`
	ThreadID        string `json:"threadId,omitempty"`
	TabID           string `json:"tabId,omitempty"`
	TabName         string `json:"tabName,omitempty"`
}

func (s *Server) resolveImportTarget(ctx context.Context, w http.ResponseWriter, r *http.Request, machine string) (canon string, machineKey string, sshUser string, target runner.Target, errStatus int, errMsg string) {
	sc, ok := s.scopeOf(w, r)
	if !ok {
		return "", "", "", runner.Target{}, http.StatusForbidden, "forbidden"
	}
	machine = strings.TrimSpace(machine)
	if machine == "" {
		return "", "", "", runner.Target{}, http.StatusBadRequest, "machine is required"
	}
	if !s.seesOwned(sc, sc.user, machine) {
		return "", "", "", runner.Target{}, http.StatusForbidden, "you do not have access to that machine"
	}
	var targetHost string
	canon, mid, err := s.canonicalTarget(ctx, machine)
	switch {
	case err == nil:
		// The same gates as a new chat (createThread): a verified
		// identity, and a machine selected for chat.
		if !s.chatAllowed()[canon] {
			return "", "", "", runner.Target{}, http.StatusForbidden, errMachineNotAllowed(canon)
		}
		machineKey = claimKey(mid)
		targetHost = machineKey
	case s.store() != nil:
		// A machine whose identity is not verified is quarantined: never
		// fall back to the name typed.
		return "", "", "", runner.Target{}, http.StatusConflict, err.Error()
	default:
		// Tests with no setup store: the machine name is the target.
		canon = machine
		machineKey = machine
		targetHost = machine
	}
	sshUser = s.sshUserFor(canon)
	if sshUser == "" {
		sshUser = s.sshUserFor(machine)
	}
	return canon, machineKey, sshUser, runner.Target{Host: targetHost, User: sshUser}, 0, ""
}

func (s *Server) scanNativeSessions(w http.ResponseWriter, r *http.Request) {
	c := s.chat
	if c == nil || c.opts.ScanSessions == nil {
		writeRefusal(w, http.StatusNotFound, refusalImportOff, "session import is not enabled on this hub")
		return
	}
	sc, ok := s.scopeOf(w, r)
	if !ok {
		return
	}
	machine := strings.TrimSpace(r.URL.Query().Get("machine"))
	agentFilter := strings.TrimSpace(r.URL.Query().Get("agent"))
	if agentFilter != "" && agentFilter != agent.KindClaude && agentFilter != agent.KindCodex && agentFilter != agent.KindGemini {
		writeError(w, http.StatusBadRequest, "agent must be claude, codex, or gemini")
		return
	}
	canon, _, _, target, status, msg := s.resolveImportTarget(r.Context(), w, r, machine)
	if status != 0 {
		writeError(w, status, msg)
		return
	}
	scanned, err := c.opts.ScanSessions(r.Context(), target, agentFilter, 40)
	if err != nil {
		writeError(w, http.StatusBadGateway, strings.TrimPrefix(err.Error(), "runner: "))
		return
	}

	// Index existing threads by (agent, native_session_id) for this caller.
	existing := make(map[string]string)
	if threads, err := c.opts.Store.ListThreads(r.Context(), storeAllThreads); err == nil {
		for _, t := range threads {
			if t.ArchivedAt != 0 || t.DeletingAt != 0 || t.NativeSessionID == "" {
				continue
			}
			if !s.chatSees(sc, t) {
				continue
			}
			existing[t.Agent+"\x00"+t.NativeSessionID] = t.ID
		}
	}

	// Index open Papaya terminal tabs on this machine by tmux session name
	// (Papaya names tmux sessions "papaya-<name>", and also match plain "<name>").
	type tabRef struct{ id, name string }
	tabsByTmux := make(map[string]tabRef)
	if s.hub != nil {
		for _, ts := range s.hub.List(sc.user) {
			if strings.EqualFold(ts.Host, canon) || strings.EqualFold(ts.Host, machine) {
				if name := ts.Name(); name != "" {
					ref := tabRef{id: ts.ID, name: name}
					tabsByTmux[strings.ToLower(name)] = ref
					tabsByTmux[strings.ToLower("papaya-"+name)] = ref
				}
			}
		}
	}

	out := make([]scannedSessionView, 0, len(scanned))
	for _, ns := range scanned {
		v := scannedSessionView{NativeSession: ns}
		if tid, found := existing[ns.Agent+"\x00"+ns.ID]; found {
			v.AlreadyImported = true
			v.ThreadID = tid
		}
		if ns.TmuxSession != "" {
			low := strings.ToLower(ns.TmuxSession)
			if tr, found := tabsByTmux[low]; found {
				v.TabID = tr.id
				v.TabName = tr.name
			} else if tr, found := tabsByTmux[strings.TrimPrefix(low, "papaya-")]; found {
				v.TabID = tr.id
				v.TabName = tr.name
			}
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"machine":  canon,
		"sessions": out,
	})
}

type importSessionRequest struct {
	Machine   string `json:"machine"`
	Agent     string `json:"agent"`
	SessionID string `json:"sessionId"`
	Cwd       string `json:"cwd"`
	ConfigDir string `json:"configDir"`
	Name      string `json:"name"`
	Account   string `json:"account"` // "" => machine's own sign-in (agent.AccountMachine); or "hub:<id>"
	StopTab   bool   `json:"stopTab"` // cleanly stop live terminal agent before importing
	TabID     string `json:"tabId"`
}

func deterministicImportThreadID(owner, machineKey, agentKind, sessionID string) string {
	h := sha256.Sum256([]byte(owner + "\x00" + machineKey + "\x00" + agentKind + "\x00" + sessionID))
	return "t_imp_" + hex.EncodeToString(h[:8])
}

func (s *Server) importNativeSession(w http.ResponseWriter, r *http.Request) {
	c := s.chat
	if c == nil || c.opts.ReadSession == nil {
		writeRefusal(w, http.StatusNotFound, refusalImportOff, "session import is not enabled on this hub")
		return
	}
	sc, ok := s.scopeOf(w, r)
	if !ok {
		return
	}
	var req importSessionRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	req.Machine = strings.TrimSpace(req.Machine)
	req.Agent = strings.TrimSpace(req.Agent)
	req.SessionID = strings.TrimSpace(req.SessionID)
	req.Cwd = strings.TrimSpace(req.Cwd)
	req.ConfigDir = strings.TrimSpace(req.ConfigDir)
	req.Name = strings.TrimSpace(req.Name)
	req.Account = strings.TrimSpace(req.Account)

	if req.Agent != agent.KindClaude && req.Agent != agent.KindCodex && req.Agent != agent.KindGemini {
		writeError(w, http.StatusBadRequest, "agent must be claude, codex, or gemini")
		return
	}
	if !validImportSessionIDRe.MatchString(req.SessionID) {
		writeError(w, http.StatusBadRequest, "invalid sessionId")
		return
	}
	if req.Cwd != "" && !path.IsAbs(req.Cwd) {
		writeError(w, http.StatusBadRequest, "cwd must be an absolute path")
		return
	}
	if req.ConfigDir != "" && (!path.IsAbs(req.ConfigDir) || strings.ContainsAny(req.ConfigDir, "\x00\r\n")) {
		writeError(w, http.StatusBadRequest, "configDir must be an absolute path")
		return
	}
	if len(req.Name) > 64 || strings.ContainsAny(req.Name, "\x00\r\n") {
		writeError(w, http.StatusBadRequest, "invalid chat name")
		return
	}

	canon, machineKey, sshUser, target, status, msg := s.resolveImportTarget(r.Context(), w, r, req.Machine)
	if status != 0 {
		writeError(w, status, msg)
		return
	}

	// Account: keep the machine's own sign-in unless the caller explicitly picks a hub account.
	account := agent.AccountMachine
	if req.Account != "" && req.Account != agent.AccountMachine {
		// The same owner rule as a new chat's (P1): the hub's accounts for
		// an admin, a person's own for them, never another's.
		if owner, hub, ok := s.chat.accountOwner(req.Account); hub && (!ok || !s.chat.DefaultAccountFor(sc.user, owner)) {
			writeError(w, http.StatusForbidden, "that account is not yours to use")
			return
		}
		if why := s.hubAccountUsable(req.Account, req.Agent, canon); why != "" {
			writeError(w, http.StatusBadRequest, why)
			return
		}
		account = req.Account
	}

	// Idempotent check: deterministic thread id prevents duplicate imports.
	threadID := deterministicImportThreadID(sc.user, machineKey, req.Agent, req.SessionID)
	if existing, err := c.opts.Store.GetThread(r.Context(), threadID); err == nil && existing.ArchivedAt == 0 && existing.DeletingAt == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"thread":         existing,
			"importedItems":  0,
			"alreadyExisted": true,
			"sourceTabId":    req.TabID,
		})
		return
	}

	tr, err := c.opts.ReadSession(r.Context(), target, req.Agent, req.SessionID, 200)
	if err != nil {
		writeError(w, http.StatusBadGateway, strings.TrimPrefix(err.Error(), "runner: "))
		return
	}

	// Live-session guard: refuse to resume a session another process is writing to.
	if tr.Session.Live {
		if req.StopTab && c.opts.StopSessionProcess != nil && (tr.Session.LivePID > 1 || tr.Session.TmuxPane != "") {
			_ = c.opts.StopSessionProcess(r.Context(), target, tr.Session.LivePID, tr.Session.TmuxPane)
			// An agent takes a few seconds to exit: look again a few times.
			for try := 0; try < 4 && tr.Session.Live; try++ {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(time.Duration(try+1) * time.Second):
				}
				if refreshed, rerr := c.opts.ReadSession(r.Context(), target, req.Agent, req.SessionID, 200); rerr == nil {
					tr = refreshed
				}
			}
		}
		if tr.Session.Live {
			writeJSON(w, http.StatusConflict, map[string]any{
				"code":        refusalSessionLive,
				"error":       "That session is still running in a terminal. Exit the agent there first, then import again.",
				"livePid":     tr.Session.LivePID,
				"tmuxSession": tr.Session.TmuxSession,
				"tmuxPane":    tr.Session.TmuxPane,
			})
			return
		}
	}

	nowMs := c.now().UnixMilli()
	cwd := cmp.Or(req.Cwd, tr.Session.Cwd, "/")
	title := cmp.Or(req.Name, tr.Session.Title, tr.Session.FirstUser, fmt.Sprintf("Imported %s session", req.Agent))
	if len(title) > 120 {
		title = title[:120] + "…"
	}

	th := agent.Thread{
		ID:              threadID,
		Owner:           sc.user,
		Name:            req.Name,
		Title:           title,
		Machine:         machineKey,
		MachineName:     canon,
		SSHUser:         sshUser,
		Cwd:             cwd,
		Agent:           req.Agent,
		Account:         account,
		ConfigDir:       tr.Session.ConfigDir, // where the runner found the session, never a typed path
		PermMode:        agent.ModeAuto,
		NativeSessionID: req.SessionID,
		NativeOpened:    true,
		Status:          agent.ThreadIdle,
		CreatedAt:       nowMs,
		UpdatedAt:       nowMs,
	}
	if err := c.opts.Store.CreateThread(r.Context(), th); err != nil {
		if errors.Is(err, store.ErrConflict) {
			if existing, gerr := c.opts.Store.GetThread(r.Context(), threadID); gerr == nil {
				writeJSON(w, http.StatusOK, map[string]any{
					"thread":         existing,
					"importedItems":  0,
					"alreadyExisted": true,
					"sourceTabId":    req.TabID,
				})
				return
			}
		}
		writeError(w, http.StatusInternalServerError, "could not create imported chat")
		return
	}

	// Backfill read-only history items into the new thread's timeline.
	items := make([]agent.Item, 0, len(tr.Items)+1)
	events := make([]agent.Event, 0, len(tr.Items)+1)

	noticePayload, _ := json.Marshal(map[string]any{
		"level": "info",
		"cause": "session_import",
		"text":  fmt.Sprintf("Imported %s session from %s · read-only history", req.Agent, canon),
	})
	noticeItem := agent.Item{
		ID:       threadID + ":import:notice",
		ThreadID: threadID,
		// Imported history sits BEFORE anything the resumed session adds:
		// the live run's items take positions from the runner's sequence
		// (1, 2, ...), so imported ones are negative (-N-1 .. -1).
		Pos:       int64(-(len(tr.Items) + 1)),
		Type:      agent.ItemNotice,
		Status:    agent.ItemCompleted,
		Payload:   noticePayload,
		UpdatedAt: nowMs,
	}
	items = append(items, noticeItem)
	events = append(events, agent.Event{ThreadID: threadID, Kind: agent.EventItem, Payload: mustJSON(noticeItem), At: nowMs})

	for i, it := range tr.Items {
		pos := int64(i - len(tr.Items))
		ts := it.Timestamp
		if ts == 0 {
			ts = nowMs
		}
		var itemType string
		var payload []byte
		switch it.Kind {
		case "user":
			itemType = agent.ItemUserMessage
			payload, _ = json.Marshal(map[string]any{
				"text":     it.Text,
				"imported": true,
				"sender":   map[string]any{"kind": "human", "via": "import"},
			})
		case "assistant":
			itemType = agent.ItemAssistantMessage
			payload, _ = json.Marshal(map[string]any{
				"text":     it.Text,
				"final":    true,
				"imported": true,
			})
		case "tool":
			itemType = agent.ItemTool
			payload, _ = json.Marshal(map[string]any{
				"name":     it.ToolName,
				"imported": true,
			})
		default:
			continue
		}
		ai := agent.Item{
			ID:        fmt.Sprintf("%s:imp:%04d", threadID, i+1),
			ThreadID:  threadID,
			Pos:       pos,
			Type:      itemType,
			Status:    agent.ItemCompleted,
			Payload:   payload,
			UpdatedAt: ts,
		}
		items = append(items, ai)
		events = append(events, agent.Event{ThreadID: threadID, Kind: agent.EventItem, Payload: mustJSON(ai), At: ts})
	}

	if _, err := c.opts.Store.CommitBatch(r.Context(), threadID, store.Batch{
		Items:  items,
		Events: events,
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "could not store imported history")
		return
	}

	c.addThreadHost(machineKey)
	if fresh, err := c.opts.Store.GetThread(r.Context(), threadID); err == nil {
		th = fresh
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"thread":         th,
		"importedItems":  len(tr.Items),
		"totalItems":     tr.TotalItems,
		"truncated":      tr.Truncated,
		"alreadyExisted": false,
		"sourceTabId":    req.TabID,
	})
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
