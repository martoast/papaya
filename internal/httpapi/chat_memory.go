package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/memory"
	"github.com/martoast/papaya/internal/peers"
)

// The Conductor's long-term memory, the hub's end (internal/memory; Alex,
// 2026-12-10: "build it as recommended").
//
// Each person has their own store file (memory-<sha256 of their login>.db
// under the chat state directory, bound to that login inside the file), so
// one person's Conductor never finds another's memory. It holds the
// person's Conductor's own words only: what it chose to remember, and a
// dated snapshot of its ledger taken the first time the store opened. No
// chat's data is copied in by Papaya.
//
// Only the person's live Conductor reaches it, on a machine the person may
// use now: every call checks that against the store, then again under the
// gate's read side held for the whole call (so no query reaches the
// embedder and no write commits after access is taken away), and every
// answer's handoff is checked once more (HandleMCPGuarded). Facts are
// embedded in the background only once an authorized call committed them,
// and only to the operator's approved embedder (memory.NewHTTPEmbedder).

// memories opens and keeps each person's memory store.
type memories struct {
	// use: every call holds its read side; closing takes its write side,
	// after closed is set, so it waits for the calls in flight and no new
	// call opens a store.
	use    sync.RWMutex
	mu     sync.Mutex
	closed bool
	open   map[string]*memEntry
}

type memEntry struct {
	s *memory.Store
	// seedMu serializes seeding; seeded is set once the seed's marker is
	// committed (memory.LoadMarked).
	seedMu sync.Mutex
	seeded bool
}

// memorySeeded is the store's meta key a committed seed sets.
const memorySeeded = "seeded"

var errMemoryClosed = errors.New("your memory is closed: Papaya is shutting down")

// withMemory runs fn with login's memory store, opening and seeding it on
// first use. A failed seed is retried on the next call.
func (c *Chat) withMemory(ctx context.Context, login string, fn func(*memory.Store) (string, error)) (string, error) {
	if c.opts.StateDir == "" {
		return "", errors.New("this hub keeps no long-term memory")
	}
	c.mem.use.RLock()
	defer c.mem.use.RUnlock()
	c.mem.mu.Lock()
	if c.mem.closed {
		c.mem.mu.Unlock()
		return "", errMemoryClosed
	}
	e := c.mem.open[login]
	if e == nil {
		sum := sha256.Sum256([]byte(login))
		s, err := memory.Open(filepath.Join(c.opts.StateDir, "memory-"+hex.EncodeToString(sum[:])+".db"))
		if err == nil {
			if err = s.Bind(ctx, login); err != nil {
				s.Close()
			}
		}
		if err != nil {
			c.mem.mu.Unlock()
			log.Printf("chat: memory: opening a store: %v", err)
			return "", errors.New("could not open your memory; retry")
		}
		if c.opts.Embedder != nil {
			s.SetEmbedder(c.opts.Embedder)
		}
		e = &memEntry{s: s}
		if c.mem.open == nil {
			c.mem.open = map[string]*memEntry{}
		}
		c.mem.open[login] = e
	}
	c.mem.mu.Unlock()
	c.seedOnce(ctx, login, e)
	return fn(e.s)
}

// seedOnce seeds e's store if no seed was committed yet.
func (c *Chat) seedOnce(ctx context.Context, login string, e *memEntry) {
	e.seedMu.Lock()
	defer e.seedMu.Unlock()
	if e.seeded {
		return
	}
	if v, err := e.s.Meta(ctx, memorySeeded); err == nil && v != "" {
		e.seeded = true
		return
	}
	if err := c.seedMemory(ctx, login, e.s); err != nil {
		log.Printf("chat: memory: seeding: %v (retried on the next call)", err)
		return
	}
	e.seeded = true
}

// closeMemories stops new calls, waits for the ones in flight and closes
// every store (the Chat closing).
func (c *Chat) closeMemories() {
	c.mem.mu.Lock()
	c.mem.closed = true
	c.mem.mu.Unlock()
	c.mem.use.Lock()
	defer c.mem.use.Unlock()
	for _, e := range c.mem.open {
		_ = e.s.Close()
	}
	c.mem.open = nil
}

// seedMemory fills a new store with a dated snapshot of login's
// Conductor's ledger, each fact tagged with its origin (a standing
// instruction, an unconfirmed proposal, an agent note), and commits the
// seed's marker with it. A ledger that cannot be read is an error: nothing
// is kept and the seed is retried.
func (c *Chat) seedMemory(ctx context.Context, login string, s *memory.Store) error {
	body, err := c.ledger(ctx, login)
	if err != nil {
		return err
	}
	today := c.now().In(c.zoneOf(ctx, login)).Format("2006-01-02")
	me := memory.Entity{Slug: memory.SlugFor("person", login), Type: "person", Name: login, Aliases: []string{"the person"}}
	es := []memory.Entity{me}
	var fs []memory.LoadFact
	add := func(slug, origin, kind, text string) {
		if r := []rune(strings.TrimSpace(text)); len(r) > 0 {
			if len(r) > memory.MaxFactRunes {
				text = string(r[:memory.MaxFactRunes-1]) + "…"
			}
			fs = append(fs, memory.LoadFact{ID: fmt.Sprintf("seed%d", len(fs)+1), Entity: slug, Date: today, Kind: kind, Text: text, Source: "the ledger", Origin: origin})
		}
	}
	for _, r := range body.Standing {
		add(me.Slug, memory.OriginStanding, "preference", r)
	}
	for _, r := range body.Proposals {
		add(me.Slug, memory.OriginProposal, "proposal", r)
	}
	for name, note := range body.Agents {
		name = strings.TrimSpace(name)
		if name == "" || len([]rune(name)) > memory.MaxNameRunes {
			continue
		}
		slug := memory.SlugFor("agent", name)
		es = append(es, memory.Entity{Slug: slug, Type: "agent", Name: name})
		add(slug, memory.OriginLedger, "note", note)
	}
	return s.LoadMarked(ctx, memorySeeded, es, fs, nil)
}

// ---- the Conductor's memory tools ----

var errMemoryOff = errors.New("your memory is not available to this chat now (it is not your live Conductor on a machine you may use)")

// memCall runs fn on the calling Conductor's memory once it is checked
// against the store: the caller is its owner's live Conductor, on a
// machine they may use now. Every call (a read sends its query to the
// embedder) runs under the gate's read side, checked again there; the
// answer's handoff is checked once more (HandleMCPGuarded).
func (b peerBackend) memCall(ctx context.Context, me agent.Thread, _ bool, fn func(*memory.Store) (string, error)) (string, error) {
	if !me.Conductor {
		return "", errNotConductor
	}
	sc, err := b.ownerScope(me)
	if err != nil {
		return "", err
	}
	c := b.s.chat
	src, err := c.opts.Store.GetThread(ctx, me.ID)
	if err != nil || !src.Conductor || src.Owner != me.Owner || src.ArchivedAt != 0 || src.DeletingAt != 0 || !b.s.chatSees(sc, src) {
		return "", errMemoryOff
	}
	info, ok := ctx.Value(mcpGuardKey{}).(*mcpGuardInfo)
	if !ok {
		return "", errors.New("this can only be answered through a guarded answer")
	}
	*info = mcpGuardInfo{set: true, owner: me.Owner, policy: sc.policy, source: me.ID, target: me.ID}
	// Checked again under the gate's read side, held for the whole call: a
	// read's query reaches the embedder, and a write commits, only while
	// the caller may still use this memory (a policy change waits).
	c.readGate(me.Owner)
	defer c.gate.RUnlock()
	if !c.handoffAllowed(ctx, b.s, info) {
		return "", errMemoryOff
	}
	return c.withMemory(ctx, me.Owner, fn)
}

// MemoryRecall is memory_recall: what the Conductor's memory holds for a
// question, within 300 tokens.
func (b peerBackend) MemoryRecall(ctx context.Context, me agent.Thread, query string, history bool) (string, error) {
	if len([]rune(query)) > 500 {
		return "", errors.New("a query is at most 500 characters")
	}
	return b.memCall(ctx, me, false, func(s *memory.Store) (string, error) {
		r, err := s.Recall(ctx, query, 5, history)
		if err != nil {
			return "", errors.New("could not read your memory; retry")
		}
		return r.Text, nil
	})
}

const noSuchEntity = "no one and nothing by that name in your memory"

func checkName(name string) error {
	if strings.TrimSpace(name) == "" || len([]rune(name)) > memory.MaxNameRunes {
		return fmt.Errorf("a name is 1 to %d characters", memory.MaxNameRunes)
	}
	return nil
}

// MemoryResolve is memory_resolve: which entities a name means.
func (b peerBackend) MemoryResolve(ctx context.Context, me agent.Thread, name string) (string, error) {
	if err := checkName(name); err != nil {
		return "", err
	}
	return b.memCall(ctx, me, false, func(s *memory.Store) (string, error) {
		got := s.Resolve(ctx, name, 5)
		if len(got) == 0 {
			return noSuchEntity, nil
		}
		var lines []string
		for _, e := range got {
			lines = append(lines, memory.Card(e))
		}
		return strings.Join(lines, "\n"), nil
	})
}

// MemoryTimeline is memory_timeline: an entity's newest facts.
func (b peerBackend) MemoryTimeline(ctx context.Context, me agent.Thread, name string) (string, error) {
	if err := checkName(name); err != nil {
		return "", err
	}
	return b.memCall(ctx, me, false, func(s *memory.Store) (string, error) {
		text, err := s.Timeline(ctx, name, 10)
		if errors.Is(err, memory.ErrNoEntity) {
			return noSuchEntity, nil
		}
		return text, err
	})
}

// MemoryRelated is memory_related: who or what is related to an entity.
func (b peerBackend) MemoryRelated(ctx context.Context, me agent.Thread, name, rel string, in bool) (string, error) {
	if err := checkName(name); err != nil {
		return "", err
	}
	if len([]rune(rel)) > memory.MaxRelRunes {
		return "", fmt.Errorf("a relation is at most %d characters", memory.MaxRelRunes)
	}
	return b.memCall(ctx, me, false, func(s *memory.Store) (string, error) {
		text, _, err := s.Related(ctx, name, rel, in)
		if errors.Is(err, memory.ErrNoEntity) {
			return noSuchEntity, nil
		}
		return text, err
	})
}

// rememberKinds are the kinds memory_remember accepts.
var rememberKinds = map[string]bool{"note": true, "decision": true, "preference": true, "outcome": true, "lesson": true, "status": true, "timeline": true, "fact": true}

// MemoryRemember is memory_remember: one fact about an entity (made if new;
// a name one known entity has is that one, the spelling joining its
// aliases; a name several have is refused), kept as the Conductor's own
// note, with its relations, all or nothing.
func (b peerBackend) MemoryRemember(ctx context.Context, me agent.Thread, r peers.RememberRequest) (string, error) {
	kind := strings.ToLower(strings.TrimSpace(r.Kind))
	if kind == "" {
		kind = "note"
	}
	if !rememberKinds[kind] {
		return "", errors.New("kind is one of note, decision, preference, outcome, lesson, status, timeline, fact")
	}
	if strings.TrimSpace(r.Name) == "" || strings.TrimSpace(r.Fact) == "" {
		return "", errors.New("name and fact are required")
	}
	op := memory.RememberOp{Name: r.Name, Type: r.Type, Aliases: r.Aliases, Fact: memory.Fact{
		Date: strings.TrimSpace(r.Date), Kind: kind, Attr: strings.ToLower(strings.TrimSpace(r.Key)), Text: r.Fact,
		Source: strings.TrimSpace(r.Source), Origin: memory.OriginConductor,
	}}
	for _, x := range r.Relations {
		op.Relations = append(op.Relations, memory.RelateOp{Rel: x.Rel, Name: x.Name, Type: x.Type})
	}
	if op.Fact.Date == "" {
		op.Fact.Date = b.s.chat.now().In(b.s.chat.zoneOf(ctx, me.Owner)).Format("2006-01-02")
	}
	return b.memCall(ctx, me, true, func(s *memory.Store) (string, error) {
		res, err := s.Remember(ctx, op)
		var amb *memory.AmbiguousError
		switch {
		case errors.As(err, &amb):
			return "", errors.New(strings.TrimPrefix(amb.Error(), "memory: "))
		case errors.Is(err, memory.ErrFull):
			return "", fmt.Errorf("your memory is full (%v): tell the person", strings.TrimPrefix(err.Error(), "memory: full: "))
		case err != nil:
			return "", errors.New(strings.TrimPrefix(err.Error(), "memory: "))
		}
		who := res.Entity.Name
		if res.Created {
			who += " (new)"
		}
		switch {
		case !res.Wrote:
			return "already remembered about " + who + " (" + res.FactID + ")", nil
		case res.Historical:
			return fmt.Sprintf("remembered about %s (%s) as an earlier value: a newer %q is still current", who, res.FactID, op.Fact.Attr), nil
		case res.Replaced > 0:
			return fmt.Sprintf("remembered about %s (%s); it replaces the earlier %q", who, res.FactID, op.Fact.Attr), nil
		}
		return "remembered about " + who + " (" + res.FactID + ")", nil
	})
}
