// Package memory is the Conductor's long-term memory (Alex, 2026-12-10:
// "build it as recommended"): one SQLite file per person, holding entities
// (people, projects, agents, companies, places), their dated facts and the
// relations between them, searched by keyword (FTS5, BM25), by name (exact,
// alias, then trigram for misspellings) and, when an embedder is
// configured, by meaning, fused by reciprocal rank. A fact written with an
// attribute key is the one live fact for that key while it is the newest
// (newest wins), so "what is the deadline now" answers the latest value,
// never an old one.
//
// It is built for recall within a small budget: a lookup answers at most
// about 300 tokens (an entity's state card plus the best few facts), so the
// Conductor's context never bloats however much it remembers. Every fact
// carries its origin (the Conductor's own note, a snapshot of the ledger, an
// unconfirmed proposal, an import), shown at the head of each line it is
// recalled on, so a note is never read as the person's instruction.
//
// The store is bounded (MaxFacts, MaxEntities, MaxRelations and the input
// limits below), and writes are serialized: each commits in one transaction
// and publishes the name cache before the next begins.
package memory

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
	_ "modernc.org/sqlite"
)

var (
	// ErrNoEntity is a read naming an entity the store does not know.
	ErrNoEntity = errors.New("memory: no such entity")
	// ErrFull is a write past the store's bounds.
	ErrFull = errors.New("memory: full")
	// ErrOwner is a store file opened for someone it does not belong to.
	ErrOwner = errors.New("memory: this memory belongs to someone else")
)

// The store's bounds. A recall or write's work is bounded by them: the
// vector index holds at most MaxFacts vectors.
const (
	MaxFacts       = 50000
	MaxEntities    = 5000
	MaxRelations   = 20000
	MaxAliases     = 16
	MaxNameRunes   = 120
	MaxFactRunes   = 1000
	MaxSourceRunes = 120
	MaxRelRunes    = 40
	// MaxRelatesPerWrite caps the relations one Remember records.
	MaxRelatesPerWrite = 8
	// relatedLimit caps the entities Related lists.
	relatedLimit = 50
)

// Origins: where a fact came from, shown wherever it is recalled.
const (
	OriginConductor = "conductor" // the Conductor's own note
	OriginStanding  = "standing"  // a ledger snapshot: a standing instruction
	OriginProposal  = "proposal"  // a ledger snapshot: a rule the person has not confirmed
	OriginLedger    = "ledger"    // a ledger snapshot: a note about an agent
	OriginImport    = "import"    // imported from another memory
)

// AmbiguousError is a write naming an entity by a name more than one
// entity has.
type AmbiguousError struct {
	Name       string
	Candidates []string
}

func (e *AmbiguousError) Error() string {
	return fmt.Sprintf("memory: %q names more than one: %s; name one exactly (or give its type)", e.Name, strings.Join(e.Candidates, "; "))
}

const schema = `
PRAGMA journal_mode=WAL;
CREATE TABLE IF NOT EXISTS meta(k TEXT PRIMARY KEY, v TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS entities(id INTEGER PRIMARY KEY, slug TEXT UNIQUE, type TEXT, name TEXT, aliases TEXT, summary TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS names(entity_id INTEGER, name TEXT, name_fold TEXT, kind TEXT);
CREATE INDEX IF NOT EXISTS names_fold ON names(name_fold);
CREATE VIRTUAL TABLE IF NOT EXISTS names_tri USING fts5(name_fold, entity_id UNINDEXED, tokenize='trigram');
CREATE TABLE IF NOT EXISTS facts(rid INTEGER PRIMARY KEY, id TEXT UNIQUE, entity_id INTEGER, date TEXT, kind TEXT, attr TEXT,
  text TEXT, superseded_by TEXT, text_fold TEXT, source TEXT NOT NULL DEFAULT '', origin TEXT NOT NULL DEFAULT '', ord TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS facts_ent ON facts(entity_id, superseded_by, ord);
CREATE INDEX IF NOT EXISTS facts_attr ON facts(entity_id, attr) WHERE superseded_by IS NULL;
CREATE INDEX IF NOT EXISTS facts_dedup ON facts(entity_id, text_fold);
CREATE VIRTUAL TABLE IF NOT EXISTS facts_fts USING fts5(text, tokenize='porter unicode61 remove_diacritics 2');
CREATE TABLE IF NOT EXISTS relations(src INTEGER, rel TEXT, dst INTEGER, UNIQUE(src, rel, dst));
CREATE INDEX IF NOT EXISTS rel_dst ON relations(dst, rel);
CREATE TABLE IF NOT EXISTS vectors(rid INTEGER PRIMARY KEY, entity_id INTEGER, live INTEGER, v BLOB);
`

// Entity is a person, project, agent, company or anything the Conductor
// remembers facts about.
type Entity struct {
	ID      int64
	Slug    string // stable id, e.g. "person/ana-lopez-1a2b3c4d"
	Type    string // person | project | agent | company | place | ...
	Name    string
	Aliases []string
	Summary string // its current state in one line, from its keyed facts
}

// Fact is one dated thing known about an entity.
type Fact struct {
	RID      int64
	ID       string
	EntityID int64
	Date     string // YYYY-MM-DD (or an RFC 3339 time), as given: its display precision
	Kind     string // timeline | decision | preference | outcome | note | ...
	Attr     string // its key: the newest live fact with a key is its only live one; "" for none
	Text     string
	Live     bool // not replaced by a newer fact with the same key
	Source   string
	Origin   string // Origin*
}

type nameRef struct {
	id    int64
	exact string
}

// Store is the memory. It is safe for concurrent use: reads run at once
// (WAL); writes take wmu, so each commits and publishes the name cache
// before the next.
type Store struct {
	db *sql.DB
	// emb, when set, embeds facts and queries (embed.go).
	emb Embedder

	wmu sync.Mutex

	mu     sync.RWMutex
	ents   map[int64]Entity
	bySlug map[string]int64
	byFold map[string][]nameRef
	maxN   int // the most words a known name has
	vecs   vectorIndex

	// The background embedder of new facts (embedSoon), stopped by Close.
	bg       context.Context
	stop     context.CancelFunc
	bgWG     sync.WaitGroup
	embMu    sync.Mutex
	embDirty bool
	embBusy  bool

	// stale: a commit's cache rebuild failed (publish).
	stale atomic.Bool
	// testAfterCommit runs between a commit and its publication (tests).
	testAfterCommit func()
}

// Open opens (or creates) the store at path.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("memory: schema: %w", err)
	}
	s := &Store{db: db}
	s.bg, s.stop = context.WithCancel(context.Background())
	if err := s.loadNames(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	if err := s.loadVectors(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close stops the background embedder and closes the store.
func (s *Store) Close() error {
	s.stop()
	s.bgWG.Wait()
	return s.db.Close()
}

// Bind ties the store to owner: a new store records owner; a store already
// bound to someone else answers ErrOwner.
func (s *Store) Bind(ctx context.Context, owner string) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var got string
	switch err := tx.QueryRowContext(ctx, `SELECT v FROM meta WHERE k = 'owner'`).Scan(&got); {
	case errors.Is(err, sql.ErrNoRows):
		if _, err := tx.ExecContext(ctx, `INSERT INTO meta(k, v) VALUES('owner', ?)`, owner); err != nil {
			return err
		}
		return tx.Commit()
	case err != nil:
		return err
	case got != owner:
		return ErrOwner
	}
	return nil
}

// Meta is the store's value for key ("" when unset).
func (s *Store) Meta(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT v FROM meta WHERE k = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// fold lowercases s and drops accents ("Ana López" -> "ana lopez").
func fold(s string) string {
	t := transform.Chain(norm.NFKD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
	out, _, err := transform.String(t, s)
	if err != nil {
		out = s
	}
	return strings.ToLower(strings.Join(strings.Fields(out), " "))
}

var tokRE = regexp.MustCompile(`[a-z0-9][a-z0-9_\-\.@']*[a-z0-9]|[a-z0-9]`)

func toks(s string) []string { return tokRE.FindAllString(fold(s), -1) }

var slugRE = regexp.MustCompile(`[^a-z0-9]+`)

// SlugFor is the slug of an entity of kind named name: readable, and
// distinct for distinct (kind, folded name) pairs, whatever their script
// or punctuation ("Neon" and "N.E.O.N." differ; "Ana López" and "ana
// lopez" are one).
func SlugFor(kind, name string) string {
	k := strings.Trim(slugRE.ReplaceAllString(fold(kind), "-"), "-")
	if k == "" {
		k = "thing"
	}
	sum := sha256.Sum256([]byte(fold(kind) + "\x00" + fold(name)))
	base := strings.Trim(slugRE.ReplaceAllString(fold(name), "-"), "-")
	if r := []rune(base); len(r) > 40 {
		base = strings.Trim(string(r[:40]), "-")
	}
	if base != "" {
		base += "-"
	}
	return k + "/" + base + hex.EncodeToString(sum[:4])
}

// loadNames rebuilds the name cache from one snapshot. Called with wmu held
// (or before the store is shared), so caches publish in commit order.
func (s *Store) loadNames(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ents := map[int64]Entity{}
	bySlug := map[string]int64{}
	rows, err := tx.QueryContext(ctx, `SELECT id, slug, type, name, aliases, summary FROM entities`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var e Entity
		var al string
		if err := rows.Scan(&e.ID, &e.Slug, &e.Type, &e.Name, &al, &e.Summary); err != nil {
			rows.Close()
			return err
		}
		_ = json.Unmarshal([]byte(al), &e.Aliases)
		ents[e.ID] = e
		bySlug[e.Slug] = e.ID
	}
	rows.Close()
	byFold := map[string][]nameRef{}
	maxN := 1
	rows, err = tx.QueryContext(ctx, `SELECT entity_id, name, name_fold FROM names`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		var n, nf string
		if err := rows.Scan(&id, &n, &nf); err != nil {
			rows.Close()
			return err
		}
		byFold[nf] = append(byFold[nf], nameRef{id, n})
		maxN = max(maxN, len(strings.Fields(nf)))
	}
	rows.Close()
	s.mu.Lock()
	s.ents, s.bySlug, s.byFold, s.maxN = ents, bySlug, byFold, maxN
	s.mu.Unlock()
	return nil
}

// publish rebuilds the name cache after a commit (wmu held), whatever
// becomes of the caller's context: what is committed is served. Should the
// rebuild fail, the cache is marked stale and every read rebuilds it
// before it answers (fresh).
func (s *Store) publish(ctx context.Context) {
	if h := s.testAfterCommit; h != nil {
		h()
	}
	if err := s.loadNames(context.WithoutCancel(ctx)); err != nil {
		s.stale.Store(true)
	}
}

// fresh makes sure the name cache holds every commit: a stale one is
// rebuilt first, or the read fails.
func (s *Store) fresh(ctx context.Context) error {
	if !s.stale.Load() {
		return nil
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if !s.stale.Load() {
		return nil
	}
	if err := s.loadNames(context.WithoutCancel(ctx)); err != nil {
		return fmt.Errorf("memory: names: %w", err)
	}
	s.stale.Store(false)
	return nil
}

// Entity is the entity with slug, if any.
func (s *Store) Entity(slug string) (Entity, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	id, ok := s.bySlug[slug]
	if !ok {
		return Entity{}, false
	}
	return s.ents[id], true
}

func runesOver(s string, n int) bool { return len([]rune(s)) > n }

// checkEntity validates an entity's name, type and aliases.
func checkEntity(e Entity) error {
	if strings.TrimSpace(e.Name) == "" {
		return errors.New("memory: an entity needs a name")
	}
	if runesOver(e.Name, MaxNameRunes) || runesOver(e.Type, MaxRelRunes) {
		return fmt.Errorf("memory: a name is at most %d characters, a type %d", MaxNameRunes, MaxRelRunes)
	}
	if len(e.Aliases) > MaxAliases {
		return fmt.Errorf("memory: at most %d aliases", MaxAliases)
	}
	for _, a := range e.Aliases {
		if runesOver(a, MaxNameRunes) {
			return fmt.Errorf("memory: an alias is at most %d characters", MaxNameRunes)
		}
	}
	return nil
}

// UpsertEntity creates the entity or updates its name, type and aliases
// (adding new aliases, keeping old ones), by slug; it returns its id.
func (s *Store) UpsertEntity(ctx context.Context, e Entity) (int64, error) {
	if strings.TrimSpace(e.Slug) == "" {
		return 0, errors.New("memory: an entity needs a slug")
	}
	if err := checkEntity(e); err != nil {
		return 0, err
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	id, err := upsertTx(ctx, tx, e)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	s.publish(ctx)
	return id, nil
}

func upsertTx(ctx context.Context, tx *sql.Tx, e Entity) (int64, error) {
	e.Type = normType(e.Type)
	var id int64
	var oldAl string
	err := tx.QueryRowContext(ctx, `SELECT id, aliases FROM entities WHERE slug = ?`, e.Slug).Scan(&id, &oldAl)
	aliases := map[string]bool{}
	var merged []string
	add := func(a string) {
		if a = strings.TrimSpace(a); a != "" && !aliases[fold(a)] && fold(a) != fold(e.Name) {
			aliases[fold(a)] = true
			merged = append(merged, a)
		}
	}
	if err == nil {
		var old []string
		_ = json.Unmarshal([]byte(oldAl), &old)
		for _, a := range old {
			add(a)
		}
	}
	for _, a := range e.Aliases {
		add(a)
	}
	if len(merged) > MaxAliases {
		return 0, fmt.Errorf("%w: %s has %d aliases already", ErrFull, e.Name, MaxAliases)
	}
	al, _ := json.Marshal(merged)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM entities`).Scan(&n); err != nil {
			return 0, err
		}
		if n >= MaxEntities {
			return 0, fmt.Errorf("%w: %d entities", ErrFull, MaxEntities)
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO entities(slug, type, name, aliases) VALUES(?, ?, ?, ?)`, e.Slug, e.Type, e.Name, string(al))
		if err != nil {
			return 0, err
		}
		id, _ = res.LastInsertId()
	case err != nil:
		return 0, err
	default:
		if _, err := tx.ExecContext(ctx, `UPDATE entities SET type = ?, name = ?, aliases = ? WHERE id = ?`, e.Type, e.Name, string(al), id); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM names WHERE entity_id = ?`, id); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM names_tri WHERE entity_id = ?`, id); err != nil {
			return 0, err
		}
	}
	for i, n := range append([]string{e.Name}, merged...) {
		kind := "alias"
		if i == 0 {
			kind = "name"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO names VALUES(?, ?, ?, ?)`, id, n, fold(n), kind); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO names_tri(name_fold, entity_id) VALUES(?, ?)`, fold(n), id); err != nil {
			return 0, err
		}
	}
	return id, nil
}

// normType is a type as kept: folded, "thing" for none, so a typed lookup
// matches it exactly.
func normType(t string) string {
	if t = fold(t); t == "" {
		return "thing"
	}
	return t
}

// summaryAttrs are the keys whose live facts make an entity's one-line state.
var summaryAttrs = []string{"role", "city", "company", "status", "deadline", "plan", "goal", "owner", "machine"}

// refreshSummary rebuilds an entity's state line from its live keyed facts;
// an unconfirmed proposal is never part of it.
func refreshSummary(ctx context.Context, tx *sql.Tx, id int64) error {
	q := `SELECT text FROM facts WHERE entity_id = ? AND superseded_by IS NULL AND origin <> '` + OriginProposal + `' AND attr IN ('` + strings.Join(summaryAttrs, "','") + `') ORDER BY ord`
	rows, err := tx.QueryContext(ctx, q, id)
	if err != nil {
		return err
	}
	var parts []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			rows.Close()
			return err
		}
		parts = append(parts, t)
	}
	rows.Close()
	sum := strings.Join(parts, " ")
	if r := []rune(sum); len(r) > 240 {
		sum = string(r[:239]) + "…"
	}
	_, err = tx.ExecContext(ctx, `UPDATE entities SET summary = ? WHERE id = ?`, sum, id)
	return err
}

// canonDate is d as kept (display: a day stays a day, a time is kept in
// UTC) and its order key: the instant it means, at second precision, in
// one fixed-width UTC form, so comparing keys compares instants. A day
// means the start of that day, UTC: "2026-12-02" and
// "2026-12-02T00:00:00Z" have one key.
func canonDate(d string) (display, ord string, ok bool) {
	d = strings.TrimSpace(d)
	if t, err := time.Parse("2006-01-02", d); err == nil {
		return t.Format("2006-01-02"), t.UTC().Format(ordLayout), true
	}
	if t, err := time.Parse(time.RFC3339, d); err == nil {
		u := t.UTC()
		return u.Format("2006-01-02T15:04:05Z"), u.Format(ordLayout), true
	}
	return "", "", false
}

const ordLayout = "2006-01-02T15:04:05Z"

// checkFact validates a fact before any write.
func checkFact(f Fact) error {
	switch {
	case strings.TrimSpace(f.Text) == "":
		return errors.New("memory: a fact needs text")
	case runesOver(f.Text, MaxFactRunes):
		return fmt.Errorf("memory: a fact is at most %d characters", MaxFactRunes)
	case !func() bool { _, _, ok := canonDate(f.Date); return ok }():
		return fmt.Errorf("memory: date %q is not YYYY-MM-DD (or an RFC 3339 time)", f.Date)
	case runesOver(f.Source, MaxSourceRunes):
		return fmt.Errorf("memory: a source is at most %d characters", MaxSourceRunes)
	case runesOver(f.Attr, MaxRelRunes) || runesOver(f.Kind, MaxRelRunes):
		return fmt.Errorf("memory: a key or kind is at most %d characters", MaxRelRunes)
	}
	return nil
}

// WriteFact adds a fact about the entity with slug (see writeFactTx). It
// returns the fact's id and whether it was written (false: already known).
func (s *Store) WriteFact(ctx context.Context, slug string, f Fact) (string, bool, error) {
	if err := checkFact(f); err != nil {
		return "", false, err
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	e, ok := s.Entity(slug)
	if !ok {
		return "", false, ErrNoEntity
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	w, err := writeFactTx(ctx, tx, e.ID, f)
	if err != nil {
		return "", false, err
	}
	if err := tx.Commit(); err != nil {
		return "", false, err
	}
	s.afterWrite(ctx, w)
	s.publish(ctx)
	return w.id, w.wrote, nil
}

// written is what writeFactTx did.
type written struct {
	id         string
	wrote      bool
	historical bool // older than the live fact with its key: kept as replaced
	replaced   []int64
}

// writeFactTx writes f on entity id. The same text as a live fact with the
// same key (or with no key) is no write. With a key, the entity keeps one
// live fact for it: the newest by date (the later write on a tie); a fact
// older than the live one is kept as already replaced by it.
func writeFactTx(ctx context.Context, tx *sql.Tx, ent int64, f Fact) (written, error) {
	f.Text = strings.TrimSpace(f.Text)
	display, ord, ok := canonDate(f.Date)
	if !ok {
		return written{}, fmt.Errorf("memory: date %q is not YYYY-MM-DD (or an RFC 3339 time)", f.Date)
	}
	f.Date = display
	tf := fold(f.Text)
	var dup, dupOrd string
	if err := tx.QueryRowContext(ctx, `SELECT id, ord FROM facts WHERE entity_id = ? AND text_fold = ? AND superseded_by IS NULL AND attr IS ?`,
		ent, tf, nullIf(f.Attr)).Scan(&dup, &dupOrd); err == nil {
		// Seen again: a later observation moves the live fact's date
		// forward, so an older value written after it stays older.
		if ord > dupOrd {
			if _, err := tx.ExecContext(ctx, `UPDATE facts SET date = ?, ord = ? WHERE id = ?`, f.Date, ord, dup); err != nil {
				return written{}, err
			}
		}
		return written{id: dup}, nil
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM facts`).Scan(&n); err != nil {
		return written{}, err
	}
	if n >= MaxFacts {
		return written{}, fmt.Errorf("%w: %d facts", ErrFull, MaxFacts)
	}
	var w written
	var newer string // the live fact with this key dated after f
	if f.Attr != "" {
		// The same instant is a tie, which the later write wins.
		var liveID, liveOrd string
		err := tx.QueryRowContext(ctx, `SELECT id, ord FROM facts WHERE entity_id = ? AND attr = ? AND superseded_by IS NULL ORDER BY ord DESC, rid DESC LIMIT 1`,
			ent, f.Attr).Scan(&liveID, &liveOrd)
		if err == nil && liveOrd > ord {
			newer = liveID
		}
	}
	if f.ID == "" {
		var next int64
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(rid), 0) + 1 FROM facts`).Scan(&next)
		f.ID = fmt.Sprintf("m%d", next)
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO facts(id, entity_id, date, kind, attr, text, superseded_by, text_fold, source, origin, ord) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		f.ID, ent, f.Date, f.Kind, nullIf(f.Attr), f.Text, nullIf(newer), tf, f.Source, f.Origin, ord)
	if err != nil {
		return written{}, err
	}
	rid, _ := res.LastInsertId()
	if _, err := tx.ExecContext(ctx, `INSERT INTO facts_fts(rowid, text) VALUES(?, ?)`, rid, f.Text); err != nil {
		return written{}, err
	}
	w.id, w.wrote, w.historical = f.ID, true, newer != ""
	if f.Attr != "" && newer == "" {
		rows, err := tx.QueryContext(ctx, `SELECT rid FROM facts WHERE entity_id = ? AND attr = ? AND superseded_by IS NULL AND rid <> ?`, ent, f.Attr, rid)
		if err != nil {
			return written{}, err
		}
		for rows.Next() {
			var r int64
			if err := rows.Scan(&r); err == nil {
				w.replaced = append(w.replaced, r)
			}
		}
		rows.Close()
		for _, r := range w.replaced {
			if _, err := tx.ExecContext(ctx, `UPDATE facts SET superseded_by = ? WHERE rid = ?`, f.ID, r); err != nil {
				return written{}, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE vectors SET live = 0 WHERE rid = ?`, r); err != nil {
				return written{}, err
			}
		}
		if err := refreshSummary(ctx, tx, ent); err != nil {
			return written{}, err
		}
	}
	return w, nil
}

// afterWrite updates the vector index for replaced facts and queues the new
// one's embedding. Called with wmu held, after the commit.
func (s *Store) afterWrite(ctx context.Context, w written) {
	if !w.wrote {
		return
	}
	s.vecs.markReplaced(w.replaced)
	s.embedSoon()
}

func nullIf(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// AddRelation records src -rel-> dst (by slug); recorded once.
func (s *Store) AddRelation(ctx context.Context, src, rel, dst string) error {
	rel = strings.TrimSpace(rel)
	if rel == "" || runesOver(rel, MaxRelRunes) {
		return fmt.Errorf("memory: a relation is 1 to %d characters", MaxRelRunes)
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	a, ok1 := s.Entity(src)
	b, ok2 := s.Entity(dst)
	if !ok1 || !ok2 {
		return ErrNoEntity
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := relateTx(ctx, tx, a.ID, rel, b.ID); err != nil {
		return err
	}
	return tx.Commit()
}

func relateTx(ctx context.Context, tx *sql.Tx, a int64, rel string, b int64) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM relations`).Scan(&n); err != nil {
		return err
	}
	if n >= MaxRelations {
		return fmt.Errorf("%w: %d relations", ErrFull, MaxRelations)
	}
	_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO relations(src, rel, dst) VALUES(?, ?, ?)`, a, rel, b)
	return err
}

// RememberOp is one fact to keep, about the entity it names, with the
// relations to record beside it (Remember).
type RememberOp struct {
	Name      string
	Type      string // "" or "thing": any type
	Aliases   []string
	Fact      Fact
	Relations []RelateOp
}

// RelateOp is a relation Remember records: the entity -Rel-> Name.
type RelateOp struct{ Rel, Name, Type string }

// RememberResult is what Remember did.
type RememberResult struct {
	Entity     Entity
	FactID     string
	Wrote      bool
	Historical bool // older than the live fact with its key
	Replaced   int
	Created    bool // the entity is new
}

// pickExact is the entity a write naming name (of kind) means, inside tx:
// the one entity with that exact name or alias (of that kind, when kind is
// given); 0 when none; an AmbiguousError when more than one.
func pickExact(ctx context.Context, tx *sql.Tx, name, kind string) (Entity, error) {
	k := fold(kind)
	if k == "thing" {
		k = ""
	}
	// Filtered by type before the limit: two matches are enough to know a
	// name is ambiguous.
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT e.id, e.slug, e.type, e.name, e.aliases FROM names n JOIN entities e ON e.id = n.entity_id
		WHERE n.name_fold = ? AND (? = '' OR e.type = ?) ORDER BY e.id LIMIT 2`, fold(name), k, k)
	if err != nil {
		return Entity{}, err
	}
	var cands []Entity
	for rows.Next() {
		var e Entity
		var al string
		if err := rows.Scan(&e.ID, &e.Slug, &e.Type, &e.Name, &al); err != nil {
			rows.Close()
			return Entity{}, err
		}
		_ = json.Unmarshal([]byte(al), &e.Aliases)
		cands = append(cands, e)
	}
	rows.Close()
	switch len(cands) {
	case 0:
		return Entity{}, nil
	case 1:
		return cands[0], nil
	}
	ae := &AmbiguousError{Name: name}
	for _, e := range cands {
		ae.Candidates = append(ae.Candidates, fmt.Sprintf("%s (%s, %s)", e.Name, e.Type, e.Slug))
	}
	return Entity{}, ae
}

// entityTx is the entity a write naming name means, made when none: a known
// one keeps its name and type, and name and aliases join its aliases.
func entityTx(ctx context.Context, tx *sql.Tx, name, kind string, aliases []string) (Entity, bool, error) {
	e, err := pickExact(ctx, tx, name, kind)
	if err != nil {
		return Entity{}, false, err
	}
	created := e.ID == 0
	if created {
		// Types are kept folded, so a type filter matches exactly.
		if kind = fold(kind); kind == "" {
			kind = "thing"
		}
		e = Entity{Slug: SlugFor(kind, name), Type: kind, Name: strings.TrimSpace(name)}
		// A slug already taken (a renamed entity) is never overwritten.
		var taken int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM entities WHERE slug = ?`, e.Slug).Scan(&taken); err != nil {
			return Entity{}, false, err
		}
		if taken > 0 {
			return Entity{}, false, fmt.Errorf("memory: %q collides with an entity renamed since; name that one exactly", name)
		}
	} else if !strings.EqualFold(strings.TrimSpace(e.Name), strings.TrimSpace(name)) {
		aliases = append([]string{name}, aliases...)
	}
	e.Aliases = aliases
	id, err := upsertTx(ctx, tx, e)
	if err != nil {
		return Entity{}, false, err
	}
	e.ID = id
	return e, created, nil
}

// Remember keeps one fact about the entity op names (made if new) and
// records its relations, all in one transaction: either all of it is kept
// or none. A name more than one entity has is refused (AmbiguousError).
func (s *Store) Remember(ctx context.Context, op RememberOp) (RememberResult, error) {
	op.Name, op.Type = strings.TrimSpace(op.Name), strings.TrimSpace(op.Type)
	if err := checkEntity(Entity{Name: op.Name, Type: op.Type, Aliases: op.Aliases}); err != nil {
		return RememberResult{}, err
	}
	if err := checkFact(op.Fact); err != nil {
		return RememberResult{}, err
	}
	if len(op.Relations) > MaxRelatesPerWrite {
		return RememberResult{}, fmt.Errorf("memory: at most %d relations at once", MaxRelatesPerWrite)
	}
	for _, r := range op.Relations {
		if strings.TrimSpace(r.Rel) == "" || runesOver(r.Rel, MaxRelRunes) {
			return RememberResult{}, fmt.Errorf("memory: a relation is 1 to %d characters", MaxRelRunes)
		}
		if err := checkEntity(Entity{Name: r.Name, Type: r.Type}); err != nil {
			return RememberResult{}, err
		}
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RememberResult{}, err
	}
	defer tx.Rollback()
	e, created, err := entityTx(ctx, tx, op.Name, op.Type, op.Aliases)
	if err != nil {
		return RememberResult{}, err
	}
	w, err := writeFactTx(ctx, tx, e.ID, op.Fact)
	if err != nil {
		return RememberResult{}, err
	}
	for _, r := range op.Relations {
		o, _, err := entityTx(ctx, tx, r.Name, r.Type, nil)
		if err != nil {
			return RememberResult{}, err
		}
		if err := relateTx(ctx, tx, e.ID, strings.TrimSpace(r.Rel), o.ID); err != nil {
			return RememberResult{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return RememberResult{}, err
	}
	s.afterWrite(ctx, w)
	s.publish(ctx)
	got, _ := s.Entity(e.Slug)
	if got.ID == 0 {
		got = e
	}
	return RememberResult{Entity: got, FactID: w.id, Wrote: w.wrote, Historical: w.historical, Replaced: len(w.replaced), Created: created}, nil
}

// Resolve is the entities a name most likely means, best first: an exact
// name or alias (accent-exact first), then close spellings (trigrams scored
// by similarity).
func (s *Store) Resolve(ctx context.Context, name string, k int) []Entity {
	if s.fresh(ctx) != nil {
		return nil
	}
	nf := strings.TrimSpace(fold(name))
	s.mu.RLock()
	var out []int64
	seen := map[int64]bool{}
	if refs, ok := s.byFold[nf]; ok {
		for _, exactFirst := range []bool{true, false} {
			for _, r := range refs {
				if (strings.EqualFold(r.exact, strings.TrimSpace(name)) == exactFirst) && !seen[r.id] {
					seen[r.id] = true
					out = append(out, r.id)
				}
			}
		}
	}
	s.mu.RUnlock()
	if len(out) < k && len([]rune(nf)) >= 3 {
		grams := map[string]bool{}
		r := []rune(nf)
		for i := 0; i+3 <= len(r); i++ {
			grams[string(r[i:i+3])] = true
		}
		var terms []string
		for g := range grams {
			terms = append(terms, `"`+strings.ReplaceAll(g, `"`, ``)+`"`)
		}
		sort.Strings(terms)
		rows, err := s.db.QueryContext(ctx, `SELECT entity_id, name_fold FROM names_tri WHERE names_tri MATCH ? ORDER BY bm25(names_tri) LIMIT 60`, strings.Join(terms, " OR "))
		if err == nil {
			type cand struct {
				id    int64
				score float64
			}
			var cs []cand
			for rows.Next() {
				var id int64
				var n string
				if rows.Scan(&id, &n) == nil {
					cs = append(cs, cand{id, similarity(nf, n)})
				}
			}
			rows.Close()
			sort.SliceStable(cs, func(i, j int) bool { return cs[i].score > cs[j].score })
			for _, c := range cs {
				if len(out) >= k {
					break
				}
				if !seen[c.id] && c.score >= 0.5 {
					seen[c.id] = true
					out = append(out, c.id)
				}
			}
		}
	}
	if len(out) > k {
		out = out[:k]
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	ents := make([]Entity, 0, len(out))
	for _, id := range out {
		ents = append(ents, s.ents[id])
	}
	return ents
}

// similarity is a ratio in [0, 1] of how alike two strings are (twice the
// longest common subsequence over the total length).
func similarity(a, b string) float64 {
	ra, rb := []rune(a), []rune(b)
	if len(ra)+len(rb) == 0 {
		return 1
	}
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for i := 1; i <= len(ra); i++ {
		for j := 1; j <= len(rb); j++ {
			if ra[i-1] == rb[j-1] {
				cur[j] = prev[j-1] + 1
			} else {
				cur[j] = max(prev[j], cur[j-1])
			}
		}
		prev, cur = cur, prev
	}
	return 2 * float64(prev[len(rb)]) / float64(len(ra)+len(rb))
}
