package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Load adds many entities, facts and relations in one transaction (seeding,
// an import, the benchmark). Facts arrive already resolved: Superseded names
// the fact that replaced each one, if any. Entities are keyed by slug.
type LoadFact struct {
	ID, Entity, Date, Kind, Attr, Text, Source, Origin string
	Superseded                                         string // id of the fact that replaced it, "" when live
}

// Relation is src -rel-> dst, by slug.
type Relation struct{ Src, Rel, Dst string }

// Load writes es, fs and rs in one transaction; vectors are added later by
// EmbedMissing.
func (s *Store) Load(ctx context.Context, es []Entity, fs []LoadFact, rs []Relation) error {
	return s.LoadMarked(ctx, "", es, fs, rs)
}

// LoadMarked is Load that also sets meta key mark to "1" in the same
// transaction (a seed's completion: it is set if and only if the seed was
// kept).
func (s *Store) LoadMarked(ctx context.Context, mark string, es []Entity, fs []LoadFact, rs []Relation) error {
	for _, e := range es {
		if err := checkEntity(e); err != nil {
			return err
		}
	}
	for _, f := range fs {
		if err := checkFact(Fact{Text: f.Text, Date: f.Date, Source: f.Source, Attr: f.Attr, Kind: f.Kind}); err != nil {
			return fmt.Errorf("fact %s: %w", f.ID, err)
		}
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	slug := map[string]int64{}
	rows, err := tx.QueryContext(ctx, `SELECT id, slug FROM entities`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		var sl string
		if rows.Scan(&id, &sl) == nil {
			slug[sl] = id
		}
	}
	rows.Close()
	for _, e := range es {
		if _, ok := slug[e.Slug]; ok {
			continue
		}
		al, _ := json.Marshal(e.Aliases)
		res, err := tx.ExecContext(ctx, `INSERT INTO entities(slug, type, name, aliases) VALUES(?, ?, ?, ?)`, e.Slug, normType(e.Type), e.Name, string(al))
		if err != nil {
			return err
		}
		id, _ := res.LastInsertId()
		slug[e.Slug] = id
		for i, n := range append([]string{e.Name}, e.Aliases...) {
			kind := "alias"
			if i == 0 {
				kind = "name"
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO names VALUES(?, ?, ?, ?)`, id, n, fold(n), kind); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO names_tri(name_fold, entity_id) VALUES(?, ?)`, fold(n), id); err != nil {
				return err
			}
		}
	}
	touched := map[int64]bool{}
	for _, f := range fs {
		id, ok := slug[f.Entity]
		if !ok {
			return fmt.Errorf("memory: fact %s names unknown entity %q", f.ID, f.Entity)
		}
		display, ord, _ := canonDate(f.Date) // checked above
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO facts(id, entity_id, date, kind, attr, text, superseded_by, text_fold, source, origin, ord) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			f.ID, id, display, f.Kind, nullIf(f.Attr), f.Text, nullIf(f.Superseded), fold(f.Text), f.Source, f.Origin, ord)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		rid, _ := res.LastInsertId()
		if _, err := tx.ExecContext(ctx, `INSERT INTO facts_fts(rowid, text) VALUES(?, ?)`, rid, f.Text); err != nil {
			return err
		}
		if f.Attr != "" {
			touched[id] = true
		}
	}
	for _, r := range rs {
		a, ok1 := slug[r.Src]
		b, ok2 := slug[r.Dst]
		if !ok1 || !ok2 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO relations(src, rel, dst) VALUES(?, ?, ?)`, a, strings.TrimSpace(r.Rel), b); err != nil {
			return err
		}
	}
	for id := range touched {
		if err := refreshSummary(ctx, tx, id); err != nil {
			return err
		}
	}
	var ne, nf, nr int
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM entities), (SELECT COUNT(*) FROM facts), (SELECT COUNT(*) FROM relations)`).Scan(&ne, &nf, &nr); err != nil {
		return err
	}
	if ne > MaxEntities || nf > MaxFacts || nr > MaxRelations {
		return fmt.Errorf("%w: %d entities, %d facts, %d relations (at most %d, %d, %d)", ErrFull, ne, nf, nr, MaxEntities, MaxFacts, MaxRelations)
	}
	if mark != "" {
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO meta(k, v) VALUES(?, '1')`, mark); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.embedSoon()
	s.publish(ctx)
	return nil
}

// EmbedMissing adds vectors for facts that have none, batch by batch, and
// reports how many it added.
func (s *Store) EmbedMissing(ctx context.Context, batch int) (int, error) {
	if s.emb == nil {
		return 0, nil
	}
	if batch <= 0 {
		batch = 64
	}
	total := 0
	for {
		rows, err := s.db.QueryContext(ctx, `SELECT f.rid, f.entity_id, f.text, f.superseded_by IS NULL, e.name FROM facts f JOIN entities e ON e.id = f.entity_id
			WHERE f.rid NOT IN (SELECT rid FROM vectors) ORDER BY f.rid LIMIT ?`, batch)
		if err != nil {
			return total, err
		}
		var items []embItem
		for rows.Next() {
			var it embItem
			var name string
			if err := rows.Scan(&it.rid, &it.ent, &it.text, &it.live, &name); err == nil {
				it.text = name + ": " + it.text
				items = append(items, it)
			}
		}
		rows.Close()
		if len(items) == 0 {
			return total, nil
		}
		texts := make([]string, len(items))
		for i, it := range items {
			texts[i] = it.text
		}
		vecs, err := s.emb.Embed(ctx, texts)
		if err != nil {
			return total, err
		}
		if len(vecs) != len(items) {
			return total, errors.New("memory: embedder answered the wrong number of vectors")
		}
		if err := s.storeVectors(ctx, items, vecs); err != nil {
			return total, err
		}
		total += len(items)
	}
}

type embItem struct {
	rid, ent int64
	live     bool
	text     string
}

// storeVectors keeps items' vectors, under wmu: a fact replaced since it
// was read keeps the live flag its row has now.
func (s *Store) storeVectors(ctx context.Context, items []embItem, vecs [][]float32) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	live := make([]bool, len(items))
	for i, it := range items {
		var l bool
		if err := tx.QueryRowContext(ctx, `SELECT superseded_by IS NULL FROM facts WHERE rid = ?`, it.rid).Scan(&l); err != nil {
			continue // gone
		}
		live[i] = l
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO vectors(rid, entity_id, live, v) VALUES(?, ?, ?, ?)`, it.rid, it.ent, l, packVec(vecs[i])); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for i, it := range items {
		s.vecs.put(it.rid, it.ent, live[i], vecs[i])
	}
	return nil
}
