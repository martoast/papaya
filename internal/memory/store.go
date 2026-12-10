// Package memory is the Conductor's long-term memory (Alex, 2026-12-10:
// "build it as recommended"): one SQLite file the hub owns, holding
// entities (people, projects, agents, companies, places), their dated facts
// and the relations between them, searched by keyword (FTS5, BM25), by name
// (exact, alias, then trigram for misspellings) and, when an embedder is
// configured, by meaning, fused by reciprocal rank. A fact written with an
// attribute key replaces the live fact with the same key (newest wins), so
// "what is the deadline now" answers the latest value, never an old one.
//
// It is built for recall within a small budget: a lookup answers at most
// about 300 tokens (an entity's state card plus the best few facts), so the
// Conductor's context never bloats however much it remembers. The design and
// its numbers come from the benchmark of 2026-12-10 (500 projects, 1,000
// people, 50,000 facts): keyword, relations and latest values near 100%,
// rewordings 71% with the small model.
package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
	_ "modernc.org/sqlite"
)

// ErrNoEntity is a write or read naming an entity the store does not know.
var ErrNoEntity = errors.New("memory: no such entity")

const schema = `
PRAGMA journal_mode=WAL;
CREATE TABLE IF NOT EXISTS entities(id INTEGER PRIMARY KEY, slug TEXT UNIQUE, type TEXT, name TEXT, aliases TEXT, summary TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS names(entity_id INTEGER, name TEXT, name_fold TEXT, kind TEXT);
CREATE INDEX IF NOT EXISTS names_fold ON names(name_fold);
CREATE VIRTUAL TABLE IF NOT EXISTS names_tri USING fts5(name_fold, entity_id UNINDEXED, tokenize='trigram');
CREATE TABLE IF NOT EXISTS facts(rid INTEGER PRIMARY KEY, id TEXT UNIQUE, entity_id INTEGER, date TEXT, kind TEXT, attr TEXT,
  text TEXT, superseded_by TEXT, text_fold TEXT, source TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS facts_ent ON facts(entity_id, superseded_by, date);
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
	Slug    string // stable id, e.g. "people/ana-lopez", "agents/colibri"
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
	Date     string // YYYY-MM-DD (or a full time)
	Kind     string // timeline | decision | preference | outcome | note | ...
	Attr     string // the key a newer fact with the same key replaces; "" for none
	Text     string
	Live     bool // not replaced by a newer fact with the same key
	Source   string
}

type nameRef struct {
	id    int64
	exact string
}

// Store is the memory. It is safe for concurrent use; SQLite allows one
// writer at a time and never blocks readers (WAL).
type Store struct {
	db *sql.DB
	// emb, when set, embeds facts and queries (embed.go).
	emb Embedder

	mu     sync.RWMutex
	ents   map[int64]Entity
	byFold map[string][]nameRef
	maxN   int // the most words a known name has
	vecs   vectorIndex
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

// Close closes the store.
func (s *Store) Close() error { return s.db.Close() }

// fold lowercases s and drops accents ("Ana López" -> "ana lopez").
func fold(s string) string {
	t := transform.Chain(norm.NFKD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
	out, _, err := transform.String(t, s)
	if err != nil {
		out = s
	}
	return strings.ToLower(out)
}

var tokRE = regexp.MustCompile(`[a-z0-9][a-z0-9_\-\.@']*[a-z0-9]|[a-z0-9]`)

func toks(s string) []string { return tokRE.FindAllString(fold(s), -1) }

func (s *Store) loadNames(ctx context.Context) error {
	ents := map[int64]Entity{}
	rows, err := s.db.QueryContext(ctx, `SELECT id, slug, type, name, aliases, summary FROM entities`)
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
	}
	rows.Close()
	byFold := map[string][]nameRef{}
	maxN := 1
	rows, err = s.db.QueryContext(ctx, `SELECT entity_id, name, name_fold FROM names`)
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
	s.ents, s.byFold, s.maxN = ents, byFold, maxN
	s.mu.Unlock()
	return nil
}

// Entity is the entity with slug, if any.
func (s *Store) Entity(slug string) (Entity, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, e := range s.ents {
		if e.Slug == slug {
			return e, true
		}
	}
	return Entity{}, false
}

// UpsertEntity creates the entity or updates its name, type and aliases
// (adding new aliases, keeping old ones), by slug; it returns its id.
func (s *Store) UpsertEntity(ctx context.Context, e Entity) (int64, error) {
	if strings.TrimSpace(e.Slug) == "" || strings.TrimSpace(e.Name) == "" {
		return 0, errors.New("memory: an entity needs a slug and a name")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var id int64
	var oldAl string
	err = tx.QueryRowContext(ctx, `SELECT id, aliases FROM entities WHERE slug = ?`, e.Slug).Scan(&id, &oldAl)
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
	al, _ := json.Marshal(merged)
	switch {
	case errors.Is(err, sql.ErrNoRows):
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
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, s.loadNames(ctx)
}

// summaryAttrs are the keys whose live facts make an entity's one-line state.
var summaryAttrs = []string{"role", "city", "company", "status", "deadline", "plan", "goal", "owner", "machine"}

func (s *Store) refreshSummary(ctx context.Context, tx *sql.Tx, id int64) error {
	q := `SELECT text FROM facts WHERE entity_id = ? AND superseded_by IS NULL AND attr IN ('` + strings.Join(summaryAttrs, "','") + `') ORDER BY date`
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

// WriteFact adds a fact about the entity with slug. The same text again on
// the same entity is no write (written false). With attr, the fact replaces
// the live facts of that entity with the same attr dated no later than it
// (newest wins). It returns the fact's id.
func (s *Store) WriteFact(ctx context.Context, slug string, f Fact) (string, bool, error) {
	e, ok := s.Entity(slug)
	if !ok {
		return "", false, ErrNoEntity
	}
	f.Text = strings.TrimSpace(f.Text)
	if f.Text == "" {
		return "", false, errors.New("memory: a fact needs text")
	}
	tf := fold(f.Text)
	var vec []float32
	if s.emb != nil {
		// Outside the transaction: the model may take a while.
		if v, err := s.emb.Embed(ctx, []string{e.Name + ": " + f.Text}); err == nil && len(v) == 1 {
			vec = v[0]
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	var dup string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM facts WHERE entity_id = ? AND text_fold = ?`, e.ID, tf).Scan(&dup); err == nil {
		return dup, false, nil
	}
	if f.ID == "" {
		var n int64
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(rid), 0) + 1 FROM facts`).Scan(&n)
		f.ID = fmt.Sprintf("m%d", n)
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO facts(id, entity_id, date, kind, attr, text, superseded_by, text_fold, source) VALUES(?, ?, ?, ?, ?, ?, NULL, ?, ?)`,
		f.ID, e.ID, f.Date, f.Kind, nullIf(f.Attr), f.Text, tf, f.Source)
	if err != nil {
		return "", false, err
	}
	rid, _ := res.LastInsertId()
	if _, err := tx.ExecContext(ctx, `INSERT INTO facts_fts(rowid, text) VALUES(?, ?)`, rid, f.Text); err != nil {
		return "", false, err
	}
	var replaced []int64
	if f.Attr != "" {
		rows, err := tx.QueryContext(ctx, `SELECT rid FROM facts WHERE entity_id = ? AND attr = ? AND superseded_by IS NULL AND rid <> ? AND date <= ?`,
			e.ID, f.Attr, rid, f.Date)
		if err != nil {
			return "", false, err
		}
		for rows.Next() {
			var r int64
			if err := rows.Scan(&r); err == nil {
				replaced = append(replaced, r)
			}
		}
		rows.Close()
		for _, r := range replaced {
			if _, err := tx.ExecContext(ctx, `UPDATE facts SET superseded_by = ? WHERE rid = ?`, f.ID, r); err != nil {
				return "", false, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE vectors SET live = 0 WHERE rid = ?`, r); err != nil {
				return "", false, err
			}
		}
		if err := s.refreshSummary(ctx, tx, e.ID); err != nil {
			return "", false, err
		}
	}
	if vec != nil {
		if _, err := tx.ExecContext(ctx, `INSERT INTO vectors(rid, entity_id, live, v) VALUES(?, ?, 1, ?)`, rid, e.ID, packVec(vec)); err != nil {
			return "", false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", false, err
	}
	s.vecs.add(rid, e.ID, vec, replaced)
	if f.Attr != "" {
		return f.ID, true, s.loadNames(ctx) // the summary changed
	}
	return f.ID, true, nil
}

func nullIf(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// AddRelation records src -rel-> dst (by slug); recorded once.
func (s *Store) AddRelation(ctx context.Context, src, rel, dst string) error {
	a, ok1 := s.Entity(src)
	b, ok2 := s.Entity(dst)
	if !ok1 || !ok2 {
		return ErrNoEntity
	}
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO relations(src, rel, dst) VALUES(?, ?, ?)`, a.ID, strings.TrimSpace(rel), b.ID)
	return err
}

// Resolve is the entities a name most likely means, best first: an exact
// name or alias (accent-exact first), then close spellings (trigrams scored
// by similarity).
func (s *Store) Resolve(ctx context.Context, name string, k int) []Entity {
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
