package memory

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// stop are words a recall query carries that say nothing about which fact
// is wanted.
var stop = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`a an the of for to in on at by with from and or is are was were be been being do does did what which who
whom whose where when why how now current currently this that these those it its their there here can can't cannot should would could
i me my we our you your he she him her they them any anything about into than then so if as up out over under get got has have had not
no yes still days right latest new old also only just much many more most project projects company person people`) {
		stop[w] = true
	}
}

// Budget is the most tokens (about 4 characters each) one recall answers.
const Budget = 300

// Hit is one fact a recall found, with the entity it is about.
type Hit struct {
	Fact   Fact
	Entity Entity
}

// Recall is what a lookup found: the state cards of the entities the query
// names, then the best facts, all within Budget.
type Recall struct {
	Entities []Entity
	Hits     []Hit
	Text     string
	// Semantic: the meaning arm answered in time (else keyword alone).
	Semantic bool
}

var wordRE = regexp.MustCompile(`[^\s?,!;:"()]+`)

// detectEntities is the entities a query names: the longest run of its
// words that is a known name or alias, accent-exact matches first.
func (s *Store) detectEntities(query string) []int64 {
	raw := wordRE.FindAllString(query, -1)
	for i, w := range raw {
		raw[i] = strings.TrimSuffix(strings.TrimSuffix(w, "'s"), "’s")
	}
	fw := make([]string, len(raw))
	for i, w := range raw {
		fw[i] = strings.Trim(fold(w), ".")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var found []int64
	for i := 0; i < len(fw); {
		hit, n := int64(0), 0
		for m := min(s.maxN, len(fw)-i); m > 0; m-- {
			key := strings.Join(fw[i:i+m], " ")
			refs, ok := s.byFold[key]
			if !ok || (m == 1 && len(key) <= 3) {
				continue
			}
			surface := strings.ToLower(strings.Join(raw[i:i+m], " "))
			hit = refs[0].id
			for _, r := range refs {
				if strings.ToLower(r.exact) == surface {
					hit = r.id
					break
				}
			}
			n = m
			break
		}
		if n > 0 {
			found = append(found, hit)
			i += n
		} else {
			i++
		}
	}
	return found
}

// semanticWait bounds the meaning arm of a recall: past it the answer goes
// out on keyword and names alone, so a slow model never makes a recall slow
// (the HP's CPU embeds a query in about 26 ms, 49 ms at p95).
var semanticWait = 35 * time.Millisecond

// semanticJoin bounds how long a recall waits, once it is done, for its
// cancelled meaning request to return (an embedder honours cancellation at
// once; this only guards against one that does not).
var semanticJoin = 2 * time.Second

// Recall finds what the store knows for query: k facts at most (live ones
// only unless history), the named entities' state cards first, packed into
// Budget tokens.
func (s *Store) Recall(ctx context.Context, query string, k int, history bool) (Recall, error) {
	if k <= 0 {
		k = 5
	}
	if err := s.fresh(ctx); err != nil {
		return Recall{}, err
	}
	// The meaning arm starts at once, beside the keyword arm, and is
	// waited for no longer than semanticWait.
	type semResult struct {
		ids []int64
		ok  bool
	}
	semCh := make(chan semResult, 1)
	ents := s.detectEntities(query)
	emb := s.emb
	var semDone <-chan struct{}
	if emb != nil {
		// The deadline is set before the request starts, and every way out
		// of Recall cancels it and waits for it to return (boundedly): no
		// query leaves after Recall returned, so none after its caller's
		// authority (the hub's gate) is released.
		sctx, cancel := context.WithTimeout(ctx, semanticWait)
		semDone = sctx.Done()
		done := make(chan struct{})
		defer func() {
			cancel()
			select {
			case <-done:
			case <-time.After(semanticJoin):
			}
		}()
		go func() {
			defer close(done)
			if sctx.Err() != nil {
				semCh <- semResult{}
				return
			}
			v, err := emb.Embed(sctx, []string{query})
			if err != nil || len(v) != 1 {
				semCh <- semResult{}
				return
			}
			ids := s.vecs.nearest(sctx, v[0], ents, k*3, !history)
			semCh <- semResult{ids, sctx.Err() == nil}
		}()
	}
	nameToks := map[string]bool{}
	s.mu.RLock()
	for _, id := range ents {
		for _, t := range toks(s.ents[id].Name) {
			nameToks[t] = true
		}
	}
	s.mu.RUnlock()
	var terms []string
	for _, t := range toks(query) {
		t = strings.TrimSpace(regexp.MustCompile(`[^a-z0-9_]`).ReplaceAllString(t, " "))
		if t == "" || stop[t] || nameToks[t] || len(t) < 2 {
			continue
		}
		for _, p := range strings.Fields(t) {
			terms = append(terms, p)
		}
	}
	live := " AND f.superseded_by IS NULL"
	if history {
		live = ""
	}
	var lists [][]int64
	if len(terms) > 0 {
		var quoted []string
		for _, t := range terms {
			quoted = append(quoted, `"`+t+`"`)
		}
		match := strings.Join(quoted, " OR ")
		var rows []int64
		var err error
		if len(ents) > 0 {
			rows, err = s.rids(ctx, `SELECT f.rid FROM facts_fts JOIN facts f ON f.rid = facts_fts.rowid WHERE facts_fts MATCH ? AND f.entity_id IN (`+placeholders(len(ents))+`)`+live+` ORDER BY bm25(facts_fts), f.ord DESC LIMIT ?`,
				append(append([]any{match}, idsAny(ents)...), k*3)...)
		} else {
			rows, err = s.rids(ctx, `SELECT f.rid FROM facts_fts JOIN facts f ON f.rid = facts_fts.rowid WHERE facts_fts MATCH ?`+live+` ORDER BY bm25(facts_fts) LIMIT ?`, match, k*3)
		}
		if err != nil {
			return Recall{}, err
		}
		lists = append(lists, rows)
	}
	var rec Recall
	if emb != nil {
		select {
		case r := <-semCh:
			if r.ok {
				lists = append(lists, r.ids)
				rec.Semantic = true
			}
		case <-semDone:
		}
	}
	if len(ents) > 0 && allEmpty(lists) {
		// Nothing matched inside the named entities: their newest facts,
		// keyed state first.
		rows, err := s.rids(ctx, `SELECT f.rid FROM facts f WHERE f.entity_id IN (`+placeholders(len(ents))+`)`+live+` ORDER BY (f.attr IS NULL), f.ord DESC LIMIT ?`,
			append(idsAny(ents), k)...)
		if err != nil {
			return Recall{}, err
		}
		lists = append(lists, rows)
	}
	// Reciprocal-rank fusion.
	score := map[int64]float64{}
	for _, l := range lists {
		for rank, rid := range l {
			score[rid] += 1.0 / float64(60+rank)
		}
	}
	ranked := make([]int64, 0, len(score))
	for rid := range score {
		ranked = append(ranked, rid)
	}
	sort.Slice(ranked, func(i, j int) bool {
		if score[ranked[i]] != score[ranked[j]] {
			return score[ranked[i]] > score[ranked[j]]
		}
		return ranked[i] > ranked[j]
	})
	if len(ranked) > k {
		ranked = ranked[:k]
	}
	facts, err := s.factsByRID(ctx, ranked)
	if err != nil {
		return Recall{}, err
	}
	s.mu.RLock()
	for _, id := range ents {
		rec.Entities = append(rec.Entities, s.ents[id])
	}
	for _, f := range facts {
		rec.Hits = append(rec.Hits, Hit{Fact: f, Entity: s.ents[f.EntityID]})
	}
	s.mu.RUnlock()
	rec.Text = rec.render()
	return rec, nil
}

// render is the recall as the Conductor reads it, cut to Budget tokens.
func (r Recall) render() string {
	var lines []string
	for _, e := range r.Entities {
		lines = append(lines, Card(e))
	}
	for _, h := range r.Hits {
		lines = append(lines, fmt.Sprintf("- [%s] %s", h.Entity.Name, factLine(h.Fact)))
	}
	if len(lines) == 0 {
		return "Nothing remembered for that."
	}
	return pack(lines, Budget)
}

// factLine is a fact as recalled: its origin first (so cutting the line to
// the budget never drops it), then its date, text and whether it was
// replaced since.
func factLine(f Fact) string {
	l := strings.TrimSpace(Provenance(f) + " " + f.Date + " " + f.Text)
	if !f.Live {
		l += " (replaced since)"
	}
	return l
}

// Provenance is the tag a fact's origin shows: whose words it is.
func Provenance(f Fact) string {
	switch f.Origin {
	case OriginConductor:
		if f.Source != "" {
			return "(your note, citing " + f.Source + ")"
		}
		return "(your note)"
	case OriginStanding:
		return "(ledger snapshot: a standing instruction; the ledger is current)"
	case OriginProposal:
		return "(ledger snapshot: your UNCONFIRMED proposal, not the person's instruction)"
	case OriginLedger:
		return "(ledger snapshot: your agent note)"
	case OriginImport:
		if f.Source != "" {
			return "(imported from " + f.Source + ")"
		}
		return "(imported)"
	}
	return ""
}

// Card is an entity's one-line state card.
func Card(e Entity) string {
	l := fmt.Sprintf("* %s (%s, %s)", e.Name, e.Type, e.Slug)
	if len(e.Aliases) > 0 {
		l += " aka " + strings.Join(e.Aliases, ", ")
	}
	if e.Summary != "" {
		l += ": now (from its newest keyed facts): " + e.Summary
	}
	return l
}

// pack joins lines until the next one would pass budget tokens (about 4
// characters each); a first line too long is cut.
func pack(lines []string, budget int) string {
	limit := budget * 4
	var sb strings.Builder
	for i, l := range lines {
		if sb.Len()+len(l)+1 > limit {
			if i == 0 {
				r := []rune(l)
				sb.WriteString(string(r[:min(len(r), limit-1)]) + "…")
			}
			break
		}
		if i > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(l)
	}
	return sb.String()
}

func allEmpty(lists [][]int64) bool {
	for _, l := range lists {
		if len(l) > 0 {
			return false
		}
	}
	return true
}

func placeholders(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

func idsAny(ids []int64) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

func (s *Store) rids(ctx context.Context, q string, args ...any) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var r int64
		if err := rows.Scan(&r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) factsByRID(ctx context.Context, rids []int64) ([]Fact, error) {
	if len(rids) == 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT rid, id, entity_id, date, kind, COALESCE(attr, ''), text, superseded_by IS NULL, source, origin FROM facts WHERE rid IN (`+placeholders(len(rids))+`)`, idsAny(rids)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	by := map[int64]Fact{}
	for rows.Next() {
		var f Fact
		if err := rows.Scan(&f.RID, &f.ID, &f.EntityID, &f.Date, &f.Kind, &f.Attr, &f.Text, &f.Live, &f.Source, &f.Origin); err != nil {
			return nil, err
		}
		by[f.RID] = f
	}
	out := make([]Fact, 0, len(rids))
	for _, r := range rids {
		if f, ok := by[r]; ok {
			out = append(out, f)
		}
	}
	return out, rows.Err()
}

// Related is the entities related to name by rel: out (name -rel-> x) or
// in (x -rel-> name), as text within Budget.
func (s *Store) Related(ctx context.Context, name, rel string, in bool) (string, []Entity, error) {
	got := s.Resolve(ctx, name, 1)
	if len(got) == 0 {
		return "", nil, ErrNoEntity
	}
	e := got[0]
	q := `SELECT dst FROM relations WHERE src = ? AND rel = ? LIMIT ?`
	dir := "out"
	if in {
		q, dir = `SELECT src FROM relations WHERE dst = ? AND rel = ? LIMIT ?`, "in"
	}
	ids, err := s.rids(ctx, q, e.ID, strings.TrimSpace(rel), relatedLimit)
	if err != nil {
		return "", nil, err
	}
	s.mu.RLock()
	var ents []Entity
	lines := []string{fmt.Sprintf("%s %s (%s):", e.Name, rel, dir)}
	for _, id := range ids {
		x := s.ents[id]
		ents = append(ents, x)
		lines = append(lines, fmt.Sprintf("- %s (%s)", x.Name, x.Slug))
	}
	s.mu.RUnlock()
	return pack(lines, Budget), ents, nil
}

// Timeline is an entity's newest facts (all of them, replaced ones marked),
// within Budget.
func (s *Store) Timeline(ctx context.Context, name string, k int) (string, error) {
	got := s.Resolve(ctx, name, 1)
	if len(got) == 0 {
		return "", ErrNoEntity
	}
	e := got[0]
	if k <= 0 {
		k = 10
	}
	ids, err := s.rids(ctx, `SELECT rid FROM facts WHERE entity_id = ? ORDER BY ord DESC, rid DESC LIMIT ?`, e.ID, k)
	if err != nil {
		return "", err
	}
	facts, err := s.factsByRID(ctx, ids)
	if err != nil {
		return "", err
	}
	lines := []string{Card(e)}
	for _, f := range facts {
		lines = append(lines, "- "+factLine(f))
	}
	return pack(lines, Budget), nil
}
