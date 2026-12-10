package memory

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Embedder turns texts into vectors (a small local model, served by a
// capped sidecar: embedHTTP). Optional: without one the store searches by
// keyword and name only.
//
// Cancellation is part of the contract: Embed must stop sending and return
// promptly once ctx is done. Recall cancels its request on every way out
// and waits for it (at most semanticJoin) so that no query leaves after the
// caller's authority ends; an implementation that ignores ctx breaks that
// guarantee.
type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

// SetEmbedder sets the store's embedder (nil: none).
func (s *Store) SetEmbedder(e Embedder) { s.emb = e }

// embedHTTP calls an OpenAI-compatible /v1/embeddings endpoint: the
// papaya-embed sidecar. The texts it sends are the person's memory (their
// Conductor's queries, and its facts, embedded in the background once
// written), so the endpoint is part of the hub's trust boundary, like its
// database: it connects to a loopback address, or to a private (RFC 1918,
// fc00::/7) or tailnet (100.64.0.0/10) address only when the operator
// approved that host by name (PAPAYA_EMBED_TRUST: the compose sidecar's
// service name), checked on every connection after DNS. It never follows a
// redirect, reads at most maxEmbedResponse bytes, accepts vectors of at
// most maxEmbedDims, and runs at most embedConcurrency requests at once.
type embedHTTP struct {
	url    string
	model  string
	client *http.Client
	sem    chan struct{}
}

const (
	maxEmbedResponse = 16 << 20
	maxEmbedDims     = 4096
	maxEmbedBatch    = 256
	embedConcurrency = 2
)

var tailnet = netip.MustParsePrefix("100.64.0.0/10")

// privateAddr reports whether ip is one the embedder may connect to.
func privateAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsPrivate() || tailnet.Contains(ip)
}

// NewHTTPEmbedder is an Embedder for the endpoint at rawURL
// ("http://papaya-embed:8099/v1/embeddings"); approved is the host the
// operator approved for a private (not loopback) address, "" for loopback
// only. It refuses a URL that is not http(s) or carries credentials, or a
// private host other than the approved one; the address is checked at each
// dial.
func NewHTTPEmbedder(rawURL, model, approved string) (Embedder, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return nil, errors.New("memory: the embedder URL must be http(s)://host[:port]/path without credentials")
	}
	trusted := approved != "" && strings.EqualFold(u.Hostname(), strings.TrimSpace(approved))
	dialer := &net.Dialer{Timeout: 5 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		switch {
		case err != nil:
			return fmt.Errorf("memory: the embedder's address %s is unreadable", address)
		case ap.Addr().Unmap().IsLoopback():
			return nil
		case trusted && privateAddr(ap.Addr()):
			return nil
		case privateAddr(ap.Addr()):
			return fmt.Errorf("memory: the embedder at %s is on a private address the operator has not approved (PAPAYA_EMBED_TRUST=%s)", address, u.Hostname())
		}
		return fmt.Errorf("memory: the embedder may only be on a loopback or approved private address, not %s", address)
	}}
	tr := &http.Transport{DialContext: dialer.DialContext, Proxy: nil, MaxIdleConns: embedConcurrency, IdleConnTimeout: time.Minute}
	return &embedHTTP{url: u.String(), model: model, sem: make(chan struct{}, embedConcurrency), client: &http.Client{
		Timeout: 30 * time.Second, Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (e *embedHTTP) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 || len(texts) > maxEmbedBatch {
		return nil, fmt.Errorf("memory: 1 to %d texts at once", maxEmbedBatch)
	}
	select {
	case e.sem <- struct{}{}:
		defer func() { <-e.sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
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
	if err := json.NewDecoder(io.LimitReader(res.Body, maxEmbedResponse)).Decode(&out); err != nil {
		return nil, err
	}
	if len(out.Data) != len(texts) {
		return nil, errors.New("memory: embedder answered the wrong number of vectors")
	}
	vecs := make([][]float32, len(texts))
	dims := -1
	for _, d := range out.Data {
		if d.Index < 0 || d.Index >= len(vecs) || vecs[d.Index] != nil {
			return nil, errors.New("memory: embedder answered a bad index")
		}
		if n := len(d.Embedding); n == 0 || n > maxEmbedDims || (dims >= 0 && n != dims) {
			return nil, errors.New("memory: embedder answered vectors of a bad size")
		}
		dims = len(d.Embedding)
		vecs[d.Index] = normalize(d.Embedding)
	}
	return vecs, nil
}

// embedSoon embeds the facts that have no vector yet, in the background
// (one runner at a time, again while new facts arrive), stopped by Close.
func (s *Store) embedSoon() {
	if s.emb == nil {
		return
	}
	s.embMu.Lock()
	defer s.embMu.Unlock()
	s.embDirty = true
	if s.embBusy || s.bg.Err() != nil {
		return
	}
	s.embBusy = true
	s.bgWG.Add(1)
	go func() {
		defer s.bgWG.Done()
		for {
			s.embMu.Lock()
			if !s.embDirty || s.bg.Err() != nil {
				s.embBusy = false
				s.embMu.Unlock()
				return
			}
			s.embDirty = false
			s.embMu.Unlock()
			ctx, cancel := context.WithTimeout(s.bg, 5*time.Minute)
			_, _ = s.EmbedMissing(ctx, 32)
			cancel()
		}
	}()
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

// markReplaced marks replaced facts' vectors not live.
func (x *vectorIndex) markReplaced(replaced []int64) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, r := range replaced {
		if i, ok := x.pos[r]; ok {
			x.live[i] = false
		}
	}
}

// nearest is the k facts closest to q, among ents' facts when ents is not
// empty, live ones only when liveOnly; nil once ctx is done (the scan stops
// at the recall's deadline).
func (x *vectorIndex) nearest(ctx context.Context, q []float32, ents []int64, k int, liveOnly bool) []int64 {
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
		if i%1024 == 1023 && ctx.Err() != nil {
			return nil
		}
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
