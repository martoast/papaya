package memory

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestBenchmark50k runs the memory benchmark of 2026-12-10 against this
// store: 1,600 entities, 50,000 facts, 4,293 relations, 450 questions with
// known answers. It runs only with MEMORY_BENCH set to the corpus directory
// (rows/*.jsonl, questions.json); MEMORY_EMBED_URL adds the meaning arm. It
// reports accuracy per question type, latency and tokens per lookup, and
// fails when the targets (p95 at most 50 ms, at most 300 tokens) are missed.
func TestBenchmark50k(t *testing.T) {
	dir := os.Getenv("MEMORY_BENCH")
	if dir == "" {
		t.Skip("MEMORY_BENCH not set")
	}
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "bench.db")
	if p := os.Getenv("MEMORY_BENCH_DB"); p != "" {
		db = p // reuse an index built once (embedding 50k facts takes an hour here)
	}
	s, err := Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var emb Embedder
	if u := os.Getenv("MEMORY_EMBED_URL"); u != "" {
		if emb, err = NewHTTPEmbedder(u, "bge-small-en-v1.5", os.Getenv("MEMORY_EMBED_TRUST")); err != nil {
			t.Fatal(err)
		}
	}
	if len(s.ents) == 0 {
		start := time.Now()
		var es []Entity
		readJSONL(t, filepath.Join(dir, "rows/entities.jsonl"), func(raw json.RawMessage) {
			var e struct {
				Slug, Type, Name string
				Aliases          []string
			}
			_ = json.Unmarshal(raw, &e)
			es = append(es, Entity{Slug: e.Slug, Type: e.Type, Name: e.Name, Aliases: e.Aliases})
		})
		var fs []LoadFact
		readJSONL(t, filepath.Join(dir, "rows/facts.jsonl"), func(raw json.RawMessage) {
			var f struct {
				ID, Entity, Date, Kind, Text, Attr string
				Superseded                         *string `json:"superseded_by"`
			}
			_ = json.Unmarshal(raw, &f)
			lf := LoadFact{ID: f.ID, Entity: f.Entity, Date: f.Date, Kind: f.Kind, Text: f.Text, Attr: benchKey(f.Attr)}
			if f.Superseded != nil {
				lf.Superseded = *f.Superseded
			}
			fs = append(fs, lf)
		})
		var rs []Relation
		readJSONL(t, filepath.Join(dir, "rows/relations.jsonl"), func(raw json.RawMessage) {
			var r [3]string
			_ = json.Unmarshal(raw, &r)
			rs = append(rs, Relation{r[0], r[1], r[2]})
		})
		if err := s.Load(ctx, es, fs, rs); err != nil {
			t.Fatal(err)
		}
		t.Logf("loaded %d entities, %d facts, %d relations in %s", len(es), len(fs), len(rs), time.Since(start).Round(time.Millisecond))
		// Set after the load, so the load starts no background embedder:
		// the benchmark embeds in the foreground and times it.
		s.SetEmbedder(emb)
		if s.emb != nil {
			start = time.Now()
			n, err := s.EmbedMissing(ctx, 64)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("embedded %d facts in %s", n, time.Since(start).Round(time.Second))
		}
	}
	s.SetEmbedder(emb)
	var qs []struct {
		ID, Type, NL, KW, Tool string
		GoldEntity             string   `json:"gold_entity"`
		Answer                 *string  `json:"answer"`
		GoldSet                []string `json:"gold_set"`
		Stale                  []string `json:"stale"`
		Rel                    []string `json:"rel"`
	}
	b, err := os.ReadFile(filepath.Join(dir, "questions.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &qs); err != nil {
		t.Fatal(err)
	}
	type tally struct{ n, top1, top5, staleFirst int }
	acc := map[string]*tally{}
	var lat []time.Duration
	var tokens []int
	semantic := 0
	for _, q := range qs {
		for _, form := range []string{"nl", "kw"} {
			text := q.NL
			if form == "kw" {
				text = q.KW
			}
			key := q.Type + "/" + form
			if acc[key] == nil {
				acc[key] = &tally{}
			}
			a := acc[key]
			a.n++
			start := time.Now()
			rank, staleFirst, out := 0, false, ""
			switch q.Tool {
			case "resolve":
				got := s.Resolve(ctx, text, 5)
				for i, e := range got {
					if e.Slug == q.GoldEntity {
						rank = i + 1
						break
					}
				}
				var lines []string
				for _, e := range got {
					lines = append(lines, Card(e))
				}
				out = pack(lines, Budget)
			case "related":
				name := q.KW
				for _, e := range s.Resolve(ctx, q.NL, 1) {
					name = e.Name
				}
				if d := s.detectEntities(q.NL); len(d) > 0 {
					name = s.ents[d[0]].Name
				}
				txt, ents, err := s.Related(ctx, name, q.Rel[0], len(q.Rel) > 1 && q.Rel[1] == "in")
				if err == nil {
					got := map[string]bool{}
					for _, e := range ents {
						got[e.Slug] = true
					}
					ok := len(got) == len(q.GoldSet)
					for _, g := range q.GoldSet {
						ok = ok && got[g]
					}
					if ok {
						rank = 1
					}
				}
				out = txt
			default:
				r, err := s.Recall(ctx, text, 5, false)
				if err != nil {
					t.Fatal(err)
				}
				if r.Semantic {
					semantic++
				}
				ans := ""
				if q.Answer != nil {
					ans = *q.Answer
				}
				staleAt := 0
				for i, h := range r.Hits {
					if h.Entity.Slug != q.GoldEntity {
						continue
					}
					if has(h.Fact.Text, ans) {
						rank = i + 1
						break
					}
					for _, st := range q.Stale {
						if staleAt == 0 && has(h.Fact.Text, st) {
							staleAt = i + 1
						}
					}
				}
				staleFirst = staleAt > 0 && (rank == 0 || staleAt < rank)
				out = r.Text
			}
			lat = append(lat, time.Since(start))
			tokens = append(tokens, (len(out)+3)/4)
			if rank == 1 {
				a.top1++
			}
			if rank >= 1 && rank <= 5 {
				a.top5++
			}
			if staleFirst {
				a.staleFirst++
			}
		}
	}
	keys := make([]string, 0, len(acc))
	for k := range acc {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		a := acc[k]
		t.Logf("%-22s n=%3d top1 %5.1f%%  top5 %5.1f%%  stale-first %d", k, a.n, pct(a.top1, a.n), pct(a.top5, a.n), a.staleFirst)
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	sort.Ints(tokens)
	p := func(xs []time.Duration, q float64) time.Duration { return xs[int(float64(len(xs)-1)*q)] }
	t.Logf("latency p50 %s  p95 %s  max %s   tokens p50 %d  p95 %d  max %d   meaning arm in time: %d",
		p(lat, .5), p(lat, .95), lat[len(lat)-1], tokens[len(tokens)/2], tokens[int(float64(len(tokens)-1)*.95)], tokens[len(tokens)-1], semantic)
	if p(lat, .95) > 50*time.Millisecond {
		t.Errorf("p95 latency %s is over the 50 ms target", p(lat, .95))
	}
	if tokens[len(tokens)-1] > Budget+5 {
		t.Errorf("a lookup answered %d tokens, over the %d budget", tokens[len(tokens)-1], Budget)
	}
}

func pct(a, n int) float64 { return 100 * float64(a) / float64(max(n, 1)) }

// benchKey keeps only the keys that mean "replaces the previous value".
func benchKey(attr string) string {
	if attr == "" || strings.HasPrefix(attr, "para:") || attr == "story" {
		return ""
	}
	return attr
}

func has(text, ans string) bool {
	if ans == "" {
		return false
	}
	re := regexp.MustCompile(`(?:^|[^a-z0-9])` + regexp.QuoteMeta(fold(ans)) + `(?:$|[^a-z0-9])`)
	return re.MatchString(fold(text))
}

func readJSONL(t *testing.T, path string, each func(json.RawMessage)) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		each(json.RawMessage(append([]byte(nil), sc.Bytes()...)))
	}
	if err := sc.Err(); err != nil {
		t.Fatal(fmt.Errorf("%s: %w", path, err))
	}
}
