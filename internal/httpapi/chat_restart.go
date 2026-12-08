package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/store"
)

// Restart is fail closed (reviews/chat-core-b7-d3111be.md).
//
// The fail-closed latch of a quarantine whose persistence failed lives in
// memory, so a restart would forget it and trust the identity still recorded
// on disk. Two things prevent that:
//
//   - Start-up verification. A record read from disk is evidence of what a
//     previous process saw, not of what answers now. Every hub starts with
//     every configured machine that has a record "not yet verified in this
//     run" (Chat.startPending, and the absence from Chat.runVerified),
//     among the machines chat may run on (see below): that
//     pauses approvals install-wide (hello `paused`, a session mint refused
//     with `paused`, the commit gate refuses) and refuses new work on that
//     machine. The seed is applied under the gate's write side before the
//     hub serves, so every caller built from then on sees it. The verifier
//     checks those machines at once, before waiting for its first tick. A
//     machine leaves the state only when a verification of its actual
//     endpoint matches the record (or an admin, or the operator, accepts a
//     new identity); a failed verification leaves it unverified, a
//     mismatching one quarantines it. A machine with no record is
//     identified inline the first time it is needed, as before: it was
//     never trusted without a verification in this process either.
//
//   - Quarantine markers. When a quarantine cannot be written to the
//     settings file, a small marker naming the host is written atomically
//     (temporary file, fsync, rename, fsync of the directory; mode 600) in
//     <chat state>/quarantine. On start every marker puts its host back
//     under the latch, whatever the settings say: the verifier then records
//     the quarantine (Changed), and only an acceptance clears that. A marker
//     is removed once the quarantine is durably recorded, or the host is
//     accepted or removed. If the marker cannot be written either, the live
//     hub keeps its latch and start-up verification covers the restart.
//
// Only machines chat may run on (hotfix 0.4.1). Chat's verification and
// everything that follows from it install-wide concern the configured
// machines chat may run on NOW (chatScope: the selection within the
// ceiling, chat_machines.go), and nothing else. A configured machine chat is
// not allowed on, or a host that is no setup machine (PAPAYA_HOSTS, a
// terminal tab's host), is never dialled by the verifier or by a caller's
// check, is never start pending, and never refuses dispatch or launch on
// another machine. It still runs work (terminals), so a node it was ever
// recorded as is treated as a worker, and while it has no record at all, or
// answers differently from its record, approvals are paused, since it might
// be the calling node (machineStanding; hub review, blocking 1). It is
// identified, outside the gate, the first time a caller needs it. A latch
// holds whatever the selection says (heldHosts; hub review, blocking 2). The scope is
// read from the settings on every check: a machine added to the selection is
// identified then (the next caller's check asks the verifier for a pass, and
// the selection change asks for one too) and matters until it is verified; a
// machine removed from it stops pausing for want of a verification at once,
// its record, latch and marker kept for if it is selected again. The reviewer's rule ("while any
// configured target is unverified, refuse new work on that target and
// disable approvals across the install") was written when every configured
// machine could run chat; it is kept, for the machines that can.
//
// Nothing dials under the gate. Every identification (a dial and a WhoIs,
// up to verifyTimeout) runs with no side of the gate held; the gate is taken
// only to compare-and-record the result (the refresh, the quarantine, the
// record generation check). A caller built under the gate reads recorded
// state only (recordedStanding) and asks the verifier for a pass;
// identify refuses a context marked as holding the gate.
//
// The way out when a machine cannot be verified. While approvals are
// paused no session can be confirmed, so nothing that needs an approving
// session (saving the machines, accepting an identity over HTTP) can be
// done. The operator on the hub host can: `papaya chat-machine remove NAME`
// takes a setup machine out of use, `papaya chat-machine accept NAME`
// records what answers for it now as its identity. Each queues a request
// file in <chat state>/operator; the hub applies it, as an audited policy
// transition (actor "operator"), on its next verification pass: at start
// (restart Papaya to apply it now), on the periodic tick, after the machines
// are saved, or when an admin asks for a check
// (POST /api/chat/machines/verify, allowed while approvals are paused).

// chatStateDir is the chat's own state directory under the hub's.
func chatStateDir(root string) string { return filepath.Join(root, "chat") }

// The special latch key held while the marker directory cannot be read:
// nothing but a restart that reads it clears it (fail closed).
const markersUnreadable = "!quarantine-markers-unreadable"

// errNoStateDir: the chat keeps no state on disk (tests, or a hub without a
// state directory), so no marker can be written.
var errNoStateDir = errors.New("no state directory")

func (c *Chat) markerDir() string {
	if c.opts.StateDir == "" {
		return ""
	}
	return filepath.Join(c.opts.StateDir, "quarantine")
}

// markerFile is h's marker name. The host itself, escaped, is the name, so
// the file names its host even if its contents were lost.
func markerFile(h string) string { return url.PathEscape(h) + ".marker" }

// loadMarkers puts every host a marker names under the latch. Called from
// NewChat, before anything can hold the gate.
func (c *Chat) loadMarkers() {
	dir := c.markerDir()
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return
	case err != nil:
		log.Printf("chat: the quarantine markers in %s cannot be read (%v); approvals are paused until they can", dir, err)
		c.latch[markersUnreadable] = true
		return
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".tmp-") {
			// A marker write that never finished: it was never in place.
			os.Remove(filepath.Join(dir, name))
			continue
		}
		esc, ok := strings.CutSuffix(name, ".marker")
		if !ok {
			continue
		}
		h, err := url.PathUnescape(esc)
		if err != nil || normHost(h) != h || h == "" {
			log.Printf("chat: ignoring %s in %s: not a quarantine marker this version writes", name, dir)
			continue
		}
		log.Printf("chat: %s has a quarantine that a previous run could not record; it stays quarantined until an admin accepts it", h)
		c.latch[h] = true
	}
}

// writeMarker records, beside the settings, that h is quarantined.
func (c *Chat) writeMarker(h string) error {
	if f := c.markerErr.Load(); f != nil {
		if err := (*f)(h); err != nil {
			return err
		}
	}
	dir := c.markerDir()
	if dir == "" {
		return errNoStateDir
	}
	return writeFileSynced(dir, markerFile(h), []byte(h+"\n"))
}

// dropMarker removes h's marker, if there is one. A marker that cannot be
// removed is logged: it errs on the safe side (at the next start h is
// quarantined again, and an admin accepts it again).
func (c *Chat) dropMarker(h string) {
	dir := c.markerDir()
	if dir == "" {
		return
	}
	err := os.Remove(filepath.Join(dir, markerFile(h)))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return
	case err != nil:
		log.Printf("chat: remove the quarantine marker of %s: %v (it will be quarantined again at the next start)", h, err)
		return
	}
	if err := syncDir(dir); err != nil {
		log.Printf("chat: sync %s: %v", dir, err)
	}
}

// writeFileSynced writes data to dir/name atomically and durably: a
// temporary file in dir, mode 600, fsynced, renamed into place, then the
// directory fsynced so the rename survives a crash.
func writeFileSynced(dir, name string, data []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		return err
	}
	ok = true
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// clearPending takes h out of the start-up state: it was verified in this
// run, accepted, or is no longer configured. The caller holds the write
// side, or h was just confirmed by a writer that orders itself by recMu.
func (c *Chat) clearPending(h string) {
	c.latchMu.Lock()
	defer c.latchMu.Unlock()
	delete(c.startPending, h)
}

func (c *Chat) pendingHosts() []string {
	c.latchMu.Lock()
	defer c.latchMu.Unlock()
	out := make([]string, 0, len(c.startPending))
	for h := range c.startPending {
		out = append(out, h)
	}
	slices.Sort(out)
	return out
}

// chatScope is the set of hosts, by their most precise name, that chat
// verifies: the configured machines chat may run on now (see "Only machines
// chat may run on" above). Read fresh on every call.
func (s *Server) chatScope() map[string]bool {
	out := map[string]bool{}
	st := s.store()
	if st == nil || s.chat == nil {
		return out
	}
	allowed := s.chatAllowed()
	for _, m := range st.Get().Machines {
		if allowed[m.Name] {
			out[preciseName(m.Name, m.FQDN)] = true
		}
	}
	return out
}

// scopeHosts is chatScope, sorted.
func (s *Server) scopeHosts() []string {
	scope := s.chatScope()
	out := make([]string, 0, len(scope))
	for h := range scope {
		out = append(out, h)
	}
	slices.Sort(out)
	return out
}

// seedStartup marks every configured machine chat may run on that has a
// recorded identity as not yet verified in this run, and returns the hosts
// the verifier must check at once: those, and every such host a quarantine
// marker latched. It runs once, from EnableChat, under the write side and
// before the hub serves.
func (s *Server) seedStartup() []string {
	c := s.chat
	scope := s.scopeHosts()
	inScope := s.chatScope()
	// Not writeGate: its test seam is for transitions a test drives, and
	// nothing else can hold the gate yet.
	c.gate.Lock()
	defer c.gate.Unlock()
	var start []string
	for _, h := range scope {
		if _, ok := s.recordedID(h); !ok {
			continue
		}
		c.latchMu.Lock()
		c.startPending[h] = true
		c.latchMu.Unlock()
		start = append(start, h)
	}
	c.latchMu.Lock()
	for h := range c.latch {
		if !strings.HasPrefix(h, "!") && inScope[h] {
			start = append(start, h)
		}
	}
	c.latchMu.Unlock()
	return uniq(start)
}

// startupVerify is the verifier's first pass: queued operator requests, then
// every host of start that is still unverified in this run or latched. The
// hosts are identified all at once, as identifyFirst does: each is bounded by
// its own timeout, so one sleeping laptop no longer holds every healthy
// machine behind it at start (cold start).
func (s *Server) startupVerify(ctx context.Context, start []string) {
	c := s.chat
	applied := s.applyOperatorRequests(ctx)
	s.prunePending()
	s.recordLatchedElsewhere(ctx)
	var wg sync.WaitGroup
	for _, h := range start {
		if ctx.Err() != nil {
			break
		}
		if !s.chatScope()[h] {
			continue // no longer a machine chat may run on
		}
		snap := s.snapRecord(h)
		if c.trusted(h, snap.rec, snap.had) {
			continue
		}
		if !snap.had && !c.isLatched(h) {
			continue // no longer anything to check
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.verifyHost(ctx, h, verifyAgain)
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	if applied || c.verifyFlipped.Swap(false) {
		c.nudgeAll()
	}
	// The first pass also names the threads of machines the hub knew
	// before this version kept a machine name, and notes the quarantines
	// found at start.
	c.refreshMachines(ctx)
}

// prunePending drops from the start-up state the hosts that are no longer
// configured: they cannot be a worker or a target any more. It takes the
// write side only when there is something to drop.
func (s *Server) prunePending() {
	c := s.chat
	pending := c.pendingHosts()
	if len(pending) == 0 {
		return
	}
	hosts, complete := s.sessionMachines()
	if !complete {
		return
	}
	conf := map[string]bool{}
	for _, h := range hosts {
		conf[h] = true
	}
	var gone []string
	for _, h := range pending {
		if !conf[h] {
			gone = append(gone, h)
		}
	}
	if len(gone) == 0 {
		return
	}
	c.writeGate()
	defer c.gate.Unlock()
	for _, h := range gone {
		c.clearPending(h)
	}
	c.verifyFlipped.Store(true)
}

// forgetRemovedLocked drops the latch, the marker and the start-up state of
// every host that is no longer configured, after the machines were saved or
// the operator removed one. The caller holds the write side and has raised
// the policy version durably (version) in this transition; by is who made
// the change (nil: the operator). Nothing is dropped when the machine list
// cannot be read in full.
//
// A latch stands for a quarantine whose version bump may have failed, so
// removal resolves it only across a committed and audited version boundary
// (hub review, blocking 2): each dropped latch is audited
// ("machine.quarantine.drop", with the version raised) BEFORE it is lifted,
// and a latch whose audit cannot be written is kept (fail closed; the next
// save of the machines or operator removal tries again).
func (s *Server) forgetRemovedLocked(ctx context.Context, version int64, by *connFacts) {
	c := s.chat
	hosts, complete := s.sessionMachines()
	if !complete {
		return
	}
	conf := map[string]bool{}
	for _, h := range hosts {
		conf[h] = true
	}
	var latched, pending []string
	c.latchMu.Lock()
	for h := range c.latch {
		if !conf[h] && !strings.HasPrefix(h, "!") {
			latched = append(latched, h)
		}
	}
	for h := range c.startPending {
		if !conf[h] {
			pending = append(pending, h)
		}
	}
	c.latchMu.Unlock()
	slices.Sort(latched)
	dropped := 0
	for _, h := range latched {
		e := store.AuditEntry{At: c.now().UnixMilli(), Actor: "operator", Role: "operator", Action: "machine.quarantine.drop",
			Target: h, Outcome: "ok", Policy: version}
		if by != nil {
			e.Actor, e.Role, e.Node = by.login, "admin", by.node
			if by.member {
				e.Role = "member"
			}
		}
		if err := c.opts.Store.AppendAudit(context.WithoutCancel(ctx), e); err != nil {
			log.Printf("chat: %s is no longer a machine Papaya runs work on, but its unrecorded quarantine stays: the audit could not be written (%v)", h, err)
			continue
		}
		log.Printf("chat: %s is no longer a machine Papaya runs work on; its unrecorded quarantine is dropped", h)
		c.setLatch(h, false)
		c.dropMarker(h)
		dropped++
	}
	for _, h := range pending {
		c.clearPending(h)
	}
	if dropped+len(pending) > 0 {
		c.verifyFlipped.Store(true)
	}
}

// recordLatchedElsewhere records, durably and without a dial, the
// quarantine of every host held by the latch that chat may not run on now
// and that has a record (hub review, blocking 2). The verifier never dials
// such a host, so the latch's own resolution (the quarantine recorded, the
// version raised) would otherwise never come; the evidence of the mismatch
// was already found when the latch was set. A host with no record has
// nothing to record and stays latched until it is accepted or removed.
// Each quarantine is a policy transition under the write side; never call
// it with the gate held.
func (s *Server) recordLatchedElsewhere(ctx context.Context) {
	c := s.chat
	scope := s.chatScope()
	c.latchMu.Lock()
	var hosts []string
	for h := range c.latch {
		if !strings.HasPrefix(h, "!") && !scope[h] {
			hosts = append(hosts, h)
		}
	}
	c.latchMu.Unlock()
	slices.Sort(hosts)
	for _, h := range hosts {
		if ctx.Err() != nil {
			return
		}
		rec, had := s.recordedID(h)
		if !had {
			continue
		}
		s.quarantine(ctx, h, rec)
		if !c.isLatched(h) {
			c.verifyFlipped.Store(true)
		}
	}
}

// Operator requests.

// The actions of `papaya chat-machine`.
const (
	OperatorAccept = "accept"
	OperatorRemove = "remove"
)

// operatorRequest is one queued request file.
type operatorRequest struct {
	Action  string `json:"action"`
	Machine string `json:"machine"`
	At      int64  `json:"at"`
}

// maxRequestBytes bounds a request file read by the hub.
const maxRequestBytes = 4 << 10

func (c *Chat) operatorDir() string {
	if c.opts.StateDir == "" {
		return ""
	}
	return filepath.Join(c.opts.StateDir, "operator")
}

// QueueMachineRequest queues an operator request for the hub whose state
// directory is stateDir: accept (record what answers for machine now as its
// identity) or remove (take the setup machine out of use). It is run on the
// hub host by `papaya chat-machine`, whether the hub is running or not; the
// hub applies it on its next verification pass. It returns the request
// file's path.
func QueueMachineRequest(stateDir, action, machine string, now time.Time) (string, error) {
	if action != OperatorAccept && action != OperatorRemove {
		return "", fmt.Errorf("unknown action %q (accept or remove)", action)
	}
	m := normHost(machine)
	if m == "" || len(m) > 253 || strings.ContainsAny(m, "/\\") || strings.IndexFunc(m, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) >= 0 {
		return "", fmt.Errorf("%q is not a machine name", machine)
	}
	root, err := filepath.Abs(stateDir)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(operatorRequest{Action: action, Machine: m, At: now.UnixMilli()})
	if err != nil {
		return "", err
	}
	var nonce [6]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	dir := filepath.Join(chatStateDir(root), "operator")
	// Named by time, so the hub applies requests in the order they were made.
	name := fmt.Sprintf("%020d-%s.json", now.UnixNano(), hex.EncodeToString(nonce[:]))
	if err := writeFileSynced(dir, name, append(raw, '\n')); err != nil {
		return "", err
	}
	return filepath.Join(dir, name), nil
}

// applyOperatorRequests applies every queued operator request, oldest
// first. A request that cannot be applied now (its machine does not answer
// for an acceptance, or the change could not be recorded) stays queued for
// the next pass. It reports whether any was applied. Never under the gate.
func (s *Server) applyOperatorRequests(ctx context.Context) bool {
	c := s.chat
	dir := c.operatorDir()
	if dir == "" {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("chat: read the operator requests in %s: %v", dir, err)
		}
		return false
	}
	applied := false
	for _, e := range entries { // ReadDir sorts by name, so by time
		name := e.Name()
		if !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
			continue
		}
		path := filepath.Join(dir, name)
		req, err := readRequest(path)
		done := true
		switch {
		case err != nil:
			log.Printf("chat: ignoring the operator request %s: %v", name, err)
			c.auditOperator(ctx, "machine.operator.invalid", name, "invalid", 0)
		case req.Action == OperatorAccept:
			done = s.operatorAccept(ctx, req.Machine)
		case req.Action == OperatorRemove:
			done = s.operatorRemove(ctx, req.Machine)
		default:
			log.Printf("chat: ignoring the operator request %s: unknown action %q", name, req.Action)
			c.auditOperator(ctx, "machine.operator.invalid", name, "invalid", 0)
		}
		if !done {
			continue
		}
		applied = true
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("chat: remove the applied operator request %s: %v", name, err)
		}
	}
	if applied {
		if err := syncDir(dir); err != nil {
			log.Printf("chat: sync %s: %v", dir, err)
		}
	}
	return applied
}

func readRequest(path string) (operatorRequest, error) {
	f, err := os.Open(path)
	if err != nil {
		return operatorRequest{}, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxRequestBytes+1))
	if err != nil {
		return operatorRequest{}, err
	}
	if len(raw) > maxRequestBytes {
		return operatorRequest{}, errors.New("too large")
	}
	var req operatorRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return operatorRequest{}, err
	}
	if normHost(req.Machine) == "" {
		return operatorRequest{}, errors.New("no machine")
	}
	return req, nil
}

// operatorAccept records what answers for machine now as its identity, as
// the acceptance route does but authorised by the operator's access to the
// hub host: looked up outside the gate, then under the write side the
// record is checked unchanged, the policy version raised first, the
// identity saved as confirmed in this run, the latch, the start-up state and
// the marker cleared, and the decision audited. done is false when it must
// be tried again (no answer, the record moved, nothing could be recorded).
func (s *Server) operatorAccept(ctx context.Context, machine string) (done bool) {
	c := s.chat
	h := normHost(s.preciseHost(machine))
	snap := s.snapRecord(h)
	fresh, err := s.identify(ctx, h)
	if err != nil {
		log.Printf("chat: the operator's acceptance of %s waits: it could not be identified (%v)", h, err)
		return false
	}
	c.writeGate()
	defer c.gate.Unlock()
	if s.snapRecord(h) != snap {
		log.Printf("chat: %s changed while it was identified for the operator's acceptance; trying again on the next pass", h)
		return false
	}
	err = c.policyChangeLocked(ctx, func(version int64) error {
		saved, err := s.saveRecordIf(h, &snap, fresh, true)
		if err != nil {
			return err
		}
		if !saved {
			return errors.New("the record moved during the acceptance")
		}
		c.setLatch(h, false)
		c.clearPending(h)
		c.dropMarker(h)
		c.auditOperator(ctx, "machine.identity.accept", h, "ok", version)
		return nil
	})
	if err != nil {
		log.Printf("chat: the operator's acceptance of %s could not be recorded (%v); trying again on the next pass", h, err)
		return false
	}
	log.Printf("chat: the operator accepted %s as it answers now", h)
	c.verifyFlipped.Store(true)
	return true
}

// operatorRemove takes the setup machine named machine (its name or full
// name) out of use, as saving the machine list without it does, authorised
// by the operator's access to the hub host: under the write side, the
// policy version raised first, the machine removed from the settings and
// from the team's machine lists, the latch, marker and start-up state of
// every host no longer configured dropped, and the decision audited. A name
// that is no setup machine is audited as not found (one from PAPAYA_HOSTS,
// or an open terminal's host, is removed there). done is false when nothing
// could be recorded, to try again.
func (s *Server) operatorRemove(ctx context.Context, machine string) (done bool) {
	c := s.chat
	st := s.store()
	n := normHost(machine)
	if st == nil {
		log.Printf("chat: the operator's removal of %s: this hub has no settings file", n)
		c.auditOperator(ctx, "machine.remove", n, "not_found", 0)
		return true
	}
	c.writeGate()
	defer c.gate.Unlock()
	var removed []string
	err := c.policyChangeLocked(ctx, func(version int64) error {
		err := st.Update(func(set *setup.Settings) {
			keep := set.Machines[:0:0]
			for _, m := range set.Machines {
				if n == normHost(m.Name) || n == normHost(m.FQDN) {
					removed = append(removed, m.Name)
					continue
				}
				keep = append(keep, m)
			}
			set.Machines = keep
			setup.PruneTeam(set)
		})
		if err != nil {
			return err
		}
		s.forgetRemovedLocked(ctx, version, nil)
		outcome := "ok"
		if len(removed) == 0 {
			outcome = "not_found"
		}
		c.auditOperator(ctx, "machine.remove", n, outcome, version)
		return nil
	})
	if err != nil {
		log.Printf("chat: the operator's removal of %s could not be recorded (%v); trying again on the next pass", n, err)
		return false
	}
	if len(removed) == 0 {
		log.Printf("chat: the operator asked to remove %s, which is not a setup machine (one from PAPAYA_HOSTS or an open terminal is removed there)", n)
		return true
	}
	if s.setup != nil {
		// As the machines route does: a removed machine forgets its join.
		s.setup.mu.Lock()
		for _, name := range removed {
			delete(s.setup.joins, strings.ToLower(name))
		}
		s.setup.mu.Unlock()
	}
	log.Printf("chat: the operator removed %s from the machines Papaya runs work on", strings.Join(removed, ", "))
	return true
}

// auditOperator records a decision made by the operator on the hub host.
func (c *Chat) auditOperator(ctx context.Context, action, target, outcome string, version int64) {
	e := store.AuditEntry{At: c.now().UnixMilli(), Actor: "operator", Role: "operator", Action: action, Target: target, Outcome: outcome, Policy: version}
	if err := c.opts.Store.AppendAudit(context.WithoutCancel(ctx), e); err != nil {
		log.Printf("chat: audit %s: %v", action, err)
	}
}
