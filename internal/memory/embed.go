package memory

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"sync"
	"time"
)

// Embedder turns texts into vectors (a small local model, served by a
// capped sidecar: embedHTTP). Optional: without one the store searches by
// keyword and name only.
type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

// SetEmbedder sets the store's embedder (nil: none).
func (s *Store) SetEmbedder(e Embedder) { s.emb = e }

// embedHTTP calls an OpenAI-compatible /v1/embeddings endpoint (the
// papaya-embed sidecar, on the hub's own machine).
type embedHTTP struct {
	url    string
	model  string
	client *http.Client
}

// NewHTTPEmbedder is an Embedder for the endpoint at baseURL
// (".../v1/embeddings").
func NewHTTPEmbedder(baseURL, model string) Embedder {
	return &embedHTTP{url: baseURL, model: model, client: &http.Client{Timeout: 30 * time.Second}}
}

func (e *embedHTTP) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	body, _ := json.Marshal(map[string]any{"model": e.model, "input": texts})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("memory: embedder answered %d", res.StatusCode)
	}
	var out struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, err
	}
	if len(out.Data) != len(texts) {
		return nil, errors.New("memory: embedder answered the wrong number of vectors")
	}
	vecs := make([][]float32, len(texts))
	for _, d := range out.Data {
		if d.Index >= 0 && d.Index < len(vecs) {
			vecs[d.Index] = normalize(d.Embedding)
		}
	}
	return vecs, nil
}

func normalize(v []float32) []float32 {
	var n float64
	for _, x := range v {
		n += float64(x) * float64(x)
	}
	if n == 0 {
		return v
	}
	inv := float32(1 / math.Sqrt(n))
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = x * inv
	}
	return out
}

func packVec(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(x))
	}
	return b
}

func unpackVec(b []byte) []float32 {
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return v
}

// vectorIndex keeps every fact's vector in memory for a brute-force cosine
// search: 50,000 facts of 384 floats is about 77 MB and a full scan a few
// milliseconds, simpler and steadier than an approximate index at this size.
type vectorIndex struct {
	mu   sync.RWMutex
	rid  []int64
	ent  []int64
	live []bool
	vec  [][]float32
	pos  map[int64]int
}

func (s *Store) loadVectors(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT rid, entity_id, live, v FROM vectors`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var rid, ent int64
		var live bool
		var b []byte
		if err := rows.Scan(&rid, &ent, &live, &b); err != nil {
			return err
		}
		s.vecs.put(rid, ent, live, unpackVec(b))
	}
	return rows.Err()
}

func (x *vectorIndex) put(rid, ent int64, live bool, v []float32) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.pos == nil {
		x.pos = map[int64]int{}
	}
	if i, ok := x.pos[rid]; ok {
		x.ent[i], x.live[i], x.vec[i] = ent, live, v
		return
	}
	x.pos[rid] = len(x.rid)
	x.rid, x.ent, x.live, x.vec = append(x.rid, rid), append(x.ent, ent), append(x.live, live), append(x.vec, v)
}

// add records a new fact's vector (if any) and marks the replaced ones.
func (x *vectorIndex) add(rid, ent int64, v []float32, replaced []int64) {
	if v != nil {
		x.put(rid, ent, true, v)
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, r := range replaced {
		if i, ok := x.pos[r]; ok {
			x.live[i] = false
		}
	}
}

// nearest is the k facts closest to q, among ents' facts when ents is not
// empty, live ones only when liveOnly.
func (x *vectorIndex) nearest(q []float32, ents []int64, k int, liveOnly bool) []int64 {
	x.mu.RLock()
	defer x.mu.RUnlock()
	want := map[int64]bool{}
	for _, e := range ents {
		want[e] = true
	}
	type hit struct {
		rid   int64
		score float32
	}
	var hits []hit
	for i, v := range x.vec {
		if (liveOnly && !x.live[i]) || (len(want) > 0 && !want[x.ent[i]]) || len(v) != len(q) {
			continue
		}
		var dot float32
		for j := range v {
			dot += v[j] * q[j]
		}
		hits = append(hits, hit{x.rid[i], dot})
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	if len(hits) > k {
		hits = hits[:k]
	}
	out := make([]int64, len(hits))
	for i, h := range hits {
		out[i] = h.rid
	}
	return out
}
