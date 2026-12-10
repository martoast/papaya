package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/memory"
	"github.com/martoast/papaya/internal/peers"
	"github.com/martoast/papaya/internal/store"
)

// The Conductor's long-term memory, the hub's end (internal/memory; Alex,
// 2026-12-10: "build it as recommended"). Each person has their own store
// file (memory-<hash of their login>.db under the chat state directory), so
// one person's Conductor never finds another's memory. Their Conductor
// reaches it through its memory_* tools: recall before it answers about a
// person, project or agent; remember what it learns, with a key when the
// fact replaces an earlier value. The first time a person's store opens it
// is seeded from what Papaya already keeps for their Conductor: its
// standing rules and proposals, its agent notes, its chats' goals and the
// decisions put to the person.

// memories opens and keeps each person's memory store.
type memories struct {
	mu   sync.Mutex
	open map[string]*memory.Store
}

// memoryOf is login's memory store, opened (and seeded) on first use; nil
// when the hub keeps no memory (no state directory).
func (c *Chat) memoryOf(ctx context.Context, login string) (*memory.Store, error) {
	if c.opts.StateDir == "" {
		return nil, errors.New("this hub keeps no long-term memory")
	}
	c.mem.mu.Lock()
	defer c.mem.mu.Unlock()
	if s := c.mem.open[login]; s != nil {
		return s, nil
	}
	sum := sha256.Sum256([]byte(login))
	path := filepath.Join(c.opts.StateDir, "memory-"+hex.EncodeToString(sum[:8])+".db")
	_, statErr := os.Stat(path)
	s, err := memory.Open(path)
	if err != nil {
		return nil, fmt.Errorf("memory: %w", err)
	}
	if c.opts.Embedder != nil {
		s.SetEmbedder(c.opts.Embedder)
	}
	if c.mem.open == nil {
		c.mem.open = map[string]*memory.Store{}
	}
	c.mem.open[login] = s
	if os.IsNotExist(statErr) {
		if err := c.seedMemory(ctx, login, s); err != nil {
			log.Printf("chat: memory: seeding %s: %v", login, err)
		}
	}
	return s, nil
}

// closeMemories closes every open store (the Chat closing).
func (c *Chat) closeMemories() {
	c.mem.mu.Lock()
	defer c.mem.mu.Unlock()
	for _, s := range c.mem.open {
		_ = s.Close()
	}
	c.mem.open = nil
}

var slugRE = regexp.MustCompile(`[^a-z0-9]+`)

// slugFor is a stable slug for an entity of kind named name.
func slugFor(kind, name string) string {
	k := slugRE.ReplaceAllString(strings.ToLower(strings.TrimSpace(kind)), "-")
	if k == "" {
		k = "thing"
	}
	return k + "/" + strings.Trim(slugRE.ReplaceAllString(strings.ToLower(name), "-"), "-")
}

// seedMemory fills a new store from what Papaya already keeps for login's
// Conductor. Every fact names where it came from.
func (c *Chat) seedMemory(ctx context.Context, login string, s *memory.Store) error {
	today := c.now().In(c.zoneOf(ctx, login)).Format("2006-01-02")
	me := memory.Entity{Slug: "person/me", Type: "person", Name: login, Aliases: []string{"the person", "me"}}
	es := []memory.Entity{me}
	var fs []memory.LoadFact
	n := 0
	add := func(slug, kind, attr, text, source string) {
		n++
		fs = append(fs, memory.LoadFact{ID: fmt.Sprintf("seed%d", n), Entity: slug, Date: today, Kind: kind, Attr: attr, Text: text, Source: source})
	}
	l, _ := c.ledger(ctx, login)
	for _, r := range l.Standing {
		add(me.Slug, "preference", "", r, "the Conductor's standing instructions")
	}
	for _, r := range l.Proposals {
		add(me.Slug, "proposal", "", r+" [not confirmed by the person]", "the Conductor's proposals")
	}
	for name, note := range l.Agents {
		slug := slugFor("agent", name)
		es = append(es, memory.Entity{Slug: slug, Type: "agent", Name: name})
		add(slug, "note", "", note, "the Conductor's agent notes")
	}
	if ts, err := c.opts.Store.ListThreads(ctx, store.ThreadFilter{Owners: []string{login}}); err == nil {
		for _, t := range ts {
			if t.Owner != login || t.DeletingAt != 0 {
				continue
			}
			name := peers.ThreadName(t)
			slug := slugFor("agent", name)
			es = append(es, memory.Entity{Slug: slug, Type: "agent", Name: name})
			add(slug, "timeline", "machine", fmt.Sprintf("Runs %s on %s in %s.", t.Agent, t.MachineName, t.Cwd), "the chat's settings")
			if g := t.Goal.Decode(); g != nil {
				text := "Goal: " + g.Text
				if g.Done != "" {
					text += " (done when: " + g.Done + ")"
				}
				if g.State != agent.GoalActive {
					text += " [" + g.State + "]"
				}
				add(slug, "goal", "goal", text, "the chat's goal")
			}
		}
	}
	if ds, err := c.opts.Store.ListOpenDecisions(ctx, login); err == nil {
		for _, d := range ds {
			add(me.Slug, "decision", "", "Waiting on the person: "+d.Title, "the waiting list")
		}
	}
	return s.Load(ctx, dedupEntities(es), fs, nil)
}

func dedupEntities(es []memory.Entity) []memory.Entity {
	seen := map[string]bool{}
	out := es[:0]
	for _, e := range es {
		if !seen[e.Slug] {
			seen[e.Slug] = true
			out = append(out, e)
		}
	}
	return out
}

// ---- the Conductor's memory tools ----

func (b peerBackend) conductorMemory(ctx context.Context, me agent.Thread) (*memory.Store, error) {
	if !me.Conductor {
		return nil, errNotConductor
	}
	if _, err := b.ownerScope(me); err != nil {
		return nil, err
	}
	return b.s.chat.memoryOf(ctx, me.Owner)
}

// MemoryRecall is memory_recall: what the Conductor's memory holds for a
// question, within 300 tokens.
func (b peerBackend) MemoryRecall(ctx context.Context, me agent.Thread, query string, history bool) (string, error) {
	s, err := b.conductorMemory(ctx, me)
	if err != nil {
		return "", err
	}
	r, err := s.Recall(ctx, query, 5, history)
	if err != nil {
		return "", errors.New("could not read your memory; retry")
	}
	return r.Text, nil
}

// MemoryResolve is memory_resolve: which entities a name means.
func (b peerBackend) MemoryResolve(ctx context.Context, me agent.Thread, name string) (string, error) {
	s, err := b.conductorMemory(ctx, me)
	if err != nil {
		return "", err
	}
	got := s.Resolve(ctx, name, 5)
	if len(got) == 0 {
		return "no one and nothing by that name in your memory", nil
	}
	var lines []string
	for _, e := range got {
		lines = append(lines, memory.Card(e))
	}
	return strings.Join(lines, "\n"), nil
}

// MemoryTimeline is memory_timeline: an entity's newest facts.
func (b peerBackend) MemoryTimeline(ctx context.Context, me agent.Thread, name string) (string, error) {
	s, err := b.conductorMemory(ctx, me)
	if err != nil {
		return "", err
	}
	text, err := s.Timeline(ctx, name, 10)
	if errors.Is(err, memory.ErrNoEntity) {
		return "no one and nothing by that name in your memory", nil
	}
	return text, err
}

// MemoryRelated is memory_related: who or what is related to an entity.
func (b peerBackend) MemoryRelated(ctx context.Context, me agent.Thread, name, rel string, in bool) (string, error) {
	s, err := b.conductorMemory(ctx, me)
	if err != nil {
		return "", err
	}
	text, _, err := s.Related(ctx, name, rel, in)
	if errors.Is(err, memory.ErrNoEntity) {
		return "no one and nothing by that name in your memory", nil
	}
	return text, err
}

// MemoryRemember is memory_remember: a fact about an entity (made if new:
// a name that resolves exactly to one known entity is that one, so
// spellings become one entity), replacing the live fact with the same key.
func (b peerBackend) MemoryRemember(ctx context.Context, me agent.Thread, r peers.RememberRequest) (string, error) {
	s, err := b.conductorMemory(ctx, me)
	if err != nil {
		return "", err
	}
	name, kind := strings.TrimSpace(r.Name), strings.TrimSpace(r.Type)
	text := strings.TrimSpace(r.Fact)
	if name == "" || text == "" {
		return "", errors.New("name and fact are required")
	}
	if len([]rune(text)) > 1000 {
		return "", errors.New("one fact is at most 1000 characters: split it")
	}
	if kind == "" {
		kind = "thing"
	}
	ent := memory.Entity{Slug: slugFor(kind, name), Type: kind, Name: name, Aliases: r.Aliases}
	for _, e := range s.Resolve(ctx, name, 2) {
		if strings.EqualFold(e.Name, name) || containsFold(e.Aliases, name) {
			// A known entity keeps its name and type; this spelling and
			// the new aliases join its aliases.
			ent = memory.Entity{Slug: e.Slug, Type: e.Type, Name: e.Name, Aliases: append([]string{name}, r.Aliases...)}
			break
		}
	}
	slug := ent.Slug
	if _, err := s.UpsertEntity(ctx, ent); err != nil {
		return "", fmt.Errorf("could not keep %s: %v", name, err)
	}
	date := strings.TrimSpace(r.Date)
	if date == "" {
		date = b.s.chat.now().In(b.s.chat.zoneOf(ctx, me.Owner)).Format("2006-01-02")
	}
	src := strings.TrimSpace(r.Source)
	if src == "" {
		src = "the Conductor"
	}
	id, wrote, err := s.WriteFact(ctx, slug, memory.Fact{Date: date, Kind: cmpOr(strings.TrimSpace(r.Kind), "note"), Attr: strings.TrimSpace(r.Key), Text: text, Source: src})
	if err != nil {
		return "", fmt.Errorf("could not keep it: %v", err)
	}
	for _, rel := range r.Relations {
		other := slugFor(cmpOr(rel.Type, "thing"), rel.Name)
		for _, e := range s.Resolve(ctx, rel.Name, 1) {
			if strings.EqualFold(e.Name, rel.Name) || containsFold(e.Aliases, rel.Name) {
				other = e.Slug
			}
		}
		if _, ok := s.Entity(other); !ok {
			if _, err := s.UpsertEntity(ctx, memory.Entity{Slug: other, Type: cmpOr(rel.Type, "thing"), Name: rel.Name}); err != nil {
				continue
			}
		}
		_ = s.AddRelation(ctx, slug, rel.Rel, other)
	}
	if !wrote {
		return "already remembered (" + id + ")", nil
	}
	if r.Key != "" {
		return fmt.Sprintf("remembered (%s); it replaces any earlier %q of %s", id, r.Key, name), nil
	}
	return "remembered (" + id + ")", nil
}

func containsFold(xs []string, s string) bool {
	for _, x := range xs {
		if strings.EqualFold(strings.TrimSpace(x), strings.TrimSpace(s)) {
			return true
		}
	}
	return false
}
