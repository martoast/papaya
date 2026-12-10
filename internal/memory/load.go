package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Load adds many entities, facts and relations in one transaction (seeding,
// an import, the benchmark). Facts arrive already resolved: Superseded names
// the fact that replaced each one, if any. Entities are keyed by slug.
type LoadFact struct {
	ID, Entity, Date, Kind, Attr, Text, Source string
	Superseded                                 string // id of the fact that replaced it, "" when live
}

// Relation is src -rel-> dst, by slug.
type Relation struct{ Src, Rel, Dst string }

// Load writes es, fs and rs in one transaction; vectors are added later by
// EmbedMissing.
func (s *Store) Load(ctx context.Context, es []Entity, fs []LoadFact, rs []Relation) error {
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
		res, err := tx.ExecContext(ctx, `INSERT INTO entities(slug, type, name, aliases) VALUES(?, ?, ?, ?)`, e.Slug, e.Type, e.Name, string(al))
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
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO facts(id, entity_id, date, kind, attr, text, superseded_by, text_fold, source) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			f.ID, id, f.Date, f.Kind, nullIf(f.Attr), f.Text, nullIf(f.Superseded), fold(f.Text), f.Source)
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
		if err := s.refreshSummary(ctx, tx, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return s.loadNames(ctx)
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
		type item struct {
			rid, ent int64
			live     bool
			text     string
		}
		var items []item
		for rows.Next() {
			var it item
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
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return total, err
		}
		for i, it := range items {
			if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO vectors(rid, entity_id, live, v) VALUES(?, ?, ?, ?)`, it.rid, it.ent, it.live, packVec(vecs[i])); err != nil {
				tx.Rollback()
				return total, err
			}
		}
		if err := tx.Commit(); err != nil {
			return total, err
		}
		for i, it := range items {
			s.vecs.put(it.rid, it.ent, it.live, vecs[i])
		}
		total += len(items)
	}
}
