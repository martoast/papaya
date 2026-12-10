package memory

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func remember(t *testing.T, s *Store, name, kind, text, key, date string) RememberResult {
	t.Helper()
	r, err := s.Remember(context.Background(), RememberOp{Name: name, Type: kind, Fact: Fact{Text: text, Attr: key, Date: date, Kind: "note", Origin: OriginConductor}})
	if err != nil {
		t.Fatalf("remember %q: %v", text, err)
	}
	return r
}

func live(t *testing.T, s *Store, name, key string) []string {
	t.Helper()
	e := s.Resolve(context.Background(), name, 1)
	if len(e) == 0 {
		t.Fatalf("no %s", name)
	}
	rows, err := s.db.Query(`SELECT text FROM facts WHERE entity_id = ? AND attr = ? AND superseded_by IS NULL`, e[0].ID, key)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var x string
		_ = rows.Scan(&x)
		out = append(out, x)
	}
	return out
}

// One live fact per entity and key: the newest by date (the later write on
// a tie); an older one written later is kept as replaced; going back to a
// former value is a write; the same text under two keys is two facts.
func TestKeyedFacts(t *testing.T) {
	s := openTest(t)
	remember(t, s, "Casa Lux", "project", "Deadline March 3.", "deadline", "2026-12-01")
	remember(t, s, "Casa Lux", "project", "Deadline March 20.", "deadline", "2026-12-10")
	r := remember(t, s, "Casa Lux", "project", "Deadline Feb 1.", "deadline", "2026-11-01")
	if !r.Historical {
		t.Fatal("an older fact was not kept as replaced")
	}
	if got := live(t, s, "Casa Lux", "deadline"); len(got) != 1 || got[0] != "Deadline March 20." {
		t.Fatalf("newer->older: live %v", got)
	}
	// A -> B -> A.
	remember(t, s, "Ana", "person", "Lives in Tijuana.", "city", "2026-12-01")
	remember(t, s, "Ana", "person", "Lives in Ensenada.", "city", "2026-12-02")
	r = remember(t, s, "Ana", "person", "Lives in Tijuana.", "city", "2026-12-03")
	if !r.Wrote {
		t.Fatal("going back to a former value was taken for a duplicate")
	}
	if got := live(t, s, "Ana", "city"); len(got) != 1 || got[0] != "Lives in Tijuana." {
		t.Fatalf("A->B->A: live %v", got)
	}
	// The same text under two keys.
	remember(t, s, "Bo", "person", "Acme.", "company", "2026-12-01")
	if r := remember(t, s, "Bo", "person", "Acme.", "owner", "2026-12-01"); !r.Wrote {
		t.Fatal("the same text under another key was taken for a duplicate")
	}
	// The same live text again is no write.
	if r := remember(t, s, "Bo", "person", "Acme.", "owner", "2026-12-02"); r.Wrote {
		t.Fatal("a duplicate was written")
	}
	rec, _ := s.Recall(context.Background(), "Casa Lux deadline", 5, false)
	if !strings.Contains(rec.Text, "March 20") || strings.Contains(rec.Text, "Feb 1") || strings.Contains(rec.Text, "March 3.") {
		t.Fatalf("recall: %s", rec.Text)
	}
}

// A name two entities have is refused for a write unless the type picks
// one; a known name keeps its entity's name; a new spelling joins aliases.
func TestRememberIdentity(t *testing.T) {
	s := openTest(t)
	a := remember(t, s, "Neon", "agent", "Builds pages.", "", "2026-12-01")
	b := remember(t, s, "Neon", "company", "Sign maker.", "", "2026-12-01")
	if a.Entity.Slug == b.Entity.Slug {
		t.Fatal("two types share a slug")
	}
	_, err := s.Remember(context.Background(), RememberOp{Name: "neon", Fact: Fact{Text: "x", Date: "2026-12-01"}})
	var amb *AmbiguousError
	if !errors.As(err, &amb) || len(amb.Candidates) != 2 {
		t.Fatalf("ambiguous write: %v", err)
	}
	r := remember(t, s, "NEON", "agent", "Finished the hero.", "", "2026-12-02")
	if r.Entity.Name != "Neon" || r.Created {
		t.Fatalf("the known entity was renamed or duplicated: %+v", r.Entity)
	}
	if SlugFor("project", "Café  Lux") != SlugFor("project", "cafe lux") {
		t.Fatal("one folded name gave two slugs")
	}
	if SlugFor("project", "N.E.O.N.") == SlugFor("project", "Neon") || SlugFor("project", "東京") == SlugFor("project", "大阪") {
		t.Fatal("distinct names share a slug")
	}
	// A relation to an ambiguous name fails the whole write.
	_, err = s.Remember(context.Background(), RememberOp{Name: "Casa", Type: "project", Fact: Fact{Text: "y", Date: "2026-12-01"}, Relations: []RelateOp{{Rel: "built_by", Name: "Neon"}}})
	if !errors.As(err, &amb) {
		t.Fatalf("relation to an ambiguous name: %v", err)
	}
	if len(s.Resolve(context.Background(), "Casa", 1)) != 0 {
		t.Fatal("a refused write left its entity behind")
	}
}

func TestRememberRefusesBadInput(t *testing.T) {
	s := openTest(t)
	for name, op := range map[string]RememberOp{
		"date":     {Name: "x", Fact: Fact{Text: "y", Date: "tomorrow"}},
		"long":     {Name: "x", Fact: Fact{Text: strings.Repeat("y", MaxFactRunes+1), Date: "2026-12-01"}},
		"name":     {Name: strings.Repeat("n", MaxNameRunes+1), Fact: Fact{Text: "y", Date: "2026-12-01"}},
		"aliases":  {Name: "x", Aliases: make([]string, MaxAliases+1), Fact: Fact{Text: "y", Date: "2026-12-01"}},
		"relates":  {Name: "x", Fact: Fact{Text: "y", Date: "2026-12-01"}, Relations: make([]RelateOp, MaxRelatesPerWrite+1)},
		"relation": {Name: "x", Fact: Fact{Text: "y", Date: "2026-12-01"}, Relations: []RelateOp{{Rel: strings.Repeat("r", MaxRelRunes+1), Name: "z"}}},
	} {
		if _, err := s.Remember(context.Background(), op); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A seed's marker is committed with it, or neither is.
func TestLoadMarked(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	bad := []LoadFact{{ID: "f1", Entity: "nobody", Date: "2026-12-01", Text: "x"}}
	if err := s.LoadMarked(ctx, "seeded", nil, bad, nil); err == nil {
		t.Fatal("a fact on an unknown entity was loaded")
	}
	if v, _ := s.Meta(ctx, "seeded"); v != "" {
		t.Fatal("a failed seed was marked")
	}
	es := []Entity{{Slug: "person/a", Type: "person", Name: "A"}}
	ok := []LoadFact{{ID: "f1", Entity: "person/a", Date: "2026-12-01", Text: "x", Origin: OriginStanding}}
	if err := s.LoadMarked(ctx, "seeded", es, ok, nil); err != nil {
		t.Fatal(err)
	}
	if v, _ := s.Meta(ctx, "seeded"); v != "1" {
		t.Fatal("a kept seed was not marked")
	}
}

func TestBind(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := s.Bind(ctx, "alex"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, _ = Open(path)
	defer s.Close()
	if err := s.Bind(ctx, "alex"); err != nil {
		t.Fatal(err)
	}
	if err := s.Bind(ctx, "alice"); !errors.Is(err, ErrOwner) {
		t.Fatalf("someone else's store opened: %v", err)
	}
}

// Every recalled line says whose words it is, first.
func TestRecallProvenance(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	es := []Entity{{Slug: "person/me", Type: "person", Name: "Alex"}}
	fs := []LoadFact{
		{ID: "s1", Entity: "person/me", Date: "2026-12-01", Text: "Deploy Papaya once tests pass.", Origin: OriginStanding},
		{ID: "p1", Entity: "person/me", Date: "2026-12-01", Text: "Deploy Papaya on Fridays only.", Origin: OriginProposal},
	}
	if err := s.Load(ctx, es, fs, nil); err != nil {
		t.Fatal(err)
	}
	rec, _ := s.Recall(ctx, "deploy Papaya", 5, false)
	for _, l := range strings.Split(rec.Text, "\n") {
		if strings.Contains(l, "Fridays") && !strings.HasPrefix(l, "- [Alex] (ledger snapshot: your UNCONFIRMED proposal") {
			t.Fatalf("a proposal without its tag first: %q", l)
		}
		if strings.Contains(l, "tests pass") && !strings.HasPrefix(l, "- [Alex] (ledger snapshot: a standing instruction") {
			t.Fatalf("a standing rule without its tag first: %q", l)
		}
	}
}

// Writes from many goroutines all land, each name once.
func TestConcurrentRemember(t *testing.T) {
	s := openTest(t)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.Remember(context.Background(), RememberOp{Name: "Shared", Type: "project", Fact: Fact{Text: "fact " + string(rune('a'+i)), Date: "2026-12-01"}}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := len(s.Resolve(context.Background(), "Shared", 5)); n != 1 {
		t.Fatalf("%d entities named Shared", n)
	}
	var facts int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM facts`).Scan(&facts)
	if facts != 16 {
		t.Fatalf("%d facts", facts)
	}
}

// The embedder connects only to private addresses, never follows a
// redirect and refuses a bad answer.
func TestEmbedderBounds(t *testing.T) {
	if _, err := NewHTTPEmbedder("http://user:pw@127.0.0.1:1/v1/embeddings", "", ""); err == nil {
		t.Fatal("credentials in the URL accepted")
	}
	if _, err := NewHTTPEmbedder("file:///etc/passwd", "", ""); err == nil {
		t.Fatal("a file URL accepted")
	}
	pub, _ := NewHTTPEmbedder("http://1.1.1.1:9/v1/embeddings", "", "1.1.1.1")
	if _, err := pub.Embed(context.Background(), []string{"secret"}); err == nil || !strings.Contains(err.Error(), "loopback or approved private") {
		t.Fatalf("a public address was dialed: %v", err)
	}
	lan, _ := NewHTTPEmbedder("http://10.9.9.9:9/v1/embeddings", "", "")
	if _, err := lan.Embed(context.Background(), []string{"secret"}); err == nil || !strings.Contains(err.Error(), "not approved") {
		t.Fatalf("an unapproved private address was dialed: %v", err)
	}
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://1.1.1.1/steal", http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	e, _ := NewHTTPEmbedder(redirect.URL, "", "")
	if _, err := e.Embed(context.Background(), []string{"x"}); err == nil {
		t.Fatal("a redirect was followed")
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,2]},{"index":0,"embedding":[1,2]}]}`))
	}))
	defer bad.Close()
	e, _ = NewHTTPEmbedder(bad.URL, "", "")
	if _, err := e.Embed(context.Background(), []string{"a", "b"}); err == nil {
		t.Fatal("a repeated index was accepted")
	}
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[3,4]}]}`))
	}))
	defer good.Close()
	e, _ = NewHTTPEmbedder(good.URL, "", "")
	v, err := e.Embed(context.Background(), []string{"a"})
	if err != nil || len(v) != 1 || v[0][0] != 0.6 {
		t.Fatalf("a good answer: %v %v", v, err)
	}
}

// A write's embedding runs in the background and lands; Close stops it.
func TestBackgroundEmbedding(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,0]}]}`))
	}))
	defer srv.Close()
	s := openTest(t)
	e, _ := NewHTTPEmbedder(srv.URL, "", "")
	s.SetEmbedder(e)
	remember(t, s, "X", "thing", "one", "", "2026-12-01")
	for range 200 {
		var n int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM vectors`).Scan(&n)
		if n == 1 {
			return
		}
		waitABit()
	}
	t.Fatal("the fact was never embedded")
}

func waitABit() { time.Sleep(10 * time.Millisecond) }

// Key order compares instants: times in other offsets, and a value seen
// again later stays current over an older value written after it.
func TestKeyOrderByInstant(t *testing.T) {
	s := openTest(t)
	// 23:00 at -08:00 is 07:00Z the next day: later than 05:00Z.
	remember(t, s, "P", "project", "Status red.", "status", "2026-12-02T23:00:00-08:00")
	r := remember(t, s, "P", "project", "Status green.", "status", "2026-12-03T05:00:00Z")
	if !r.Historical {
		t.Fatal("an earlier instant became current")
	}
	if got := live(t, s, "P", "status"); len(got) != 1 || got[0] != "Status red." {
		t.Fatalf("offsets: live %v", got)
	}
	// A on day 1, A again on day 3, B backfilled on day 2: A stays.
	remember(t, s, "Q", "project", "Owner Ana.", "owner", "2026-12-01")
	remember(t, s, "Q", "project", "Owner Ana.", "owner", "2026-12-03")
	if r := remember(t, s, "Q", "project", "Owner Bo.", "owner", "2026-12-02"); !r.Historical {
		t.Fatal("a backfill overtook a value seen again later")
	}
	if got := live(t, s, "Q", "owner"); len(got) != 1 || got[0] != "Owner Ana." {
		t.Fatalf("repeat: live %v", got)
	}
}

// A typed write finds its entity however many other types share the name.
func TestPickExactTypedBeyondCommonAlias(t *testing.T) {
	s := openTest(t)
	for i := range 25 {
		remember(t, s, "Atlas", fmt.Sprintf("kind%02d", i), "one of many", "", "2026-12-01")
	}
	a := remember(t, s, "Atlas", "agent", "the agent", "", "2026-12-01")
	b := remember(t, s, "Atlas", "agent", "the agent again", "", "2026-12-02")
	if !a.Created || b.Created || a.Entity.Slug != b.Entity.Slug {
		t.Fatalf("the typed match was missed: %+v %+v", a.Entity, b.Entity)
	}
}

// A commit is served even when the caller's context ends before its
// publication.
func TestPublishSurvivesCancel(t *testing.T) {
	s := openTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	s.testAfterCommit = cancel
	if _, err := s.Remember(ctx, RememberOp{Name: "Late", Type: "project", Fact: Fact{Text: "kept", Date: "2026-12-01"}}); err != nil {
		t.Fatal(err)
	}
	s.testAfterCommit = nil
	if len(s.Resolve(context.Background(), "Late", 1)) != 1 {
		t.Fatal("a committed entity is not served")
	}
	// A failed rebuild marks the cache stale; the next read rebuilds it.
	s.stale.Store(true)
	if len(s.Resolve(context.Background(), "Late", 1)) != 1 || s.stale.Load() {
		t.Fatal("a stale cache was not rebuilt before a read")
	}
}

// Midnight as a day and as a time is one instant: the later write wins the
// tie. Loaded types are kept folded and found by a typed write; a loaded
// fact with a bad date is refused.
func TestMidnightTieAndLoadedTypes(t *testing.T) {
	s := openTest(t)
	remember(t, s, "M", "project", "Phase one.", "status", "2026-12-02T00:00:00Z")
	if r := remember(t, s, "M", "project", "Phase two.", "status", "2026-12-02"); r.Historical {
		t.Fatal("the later write lost a tie at the same instant")
	}
	if got := live(t, s, "M", "status"); len(got) != 1 || got[0] != "Phase two." {
		t.Fatalf("tie: live %v", got)
	}
	ctx := context.Background()
	if err := s.Load(ctx, []Entity{{Slug: "x/atlas", Type: "Agent", Name: "Atlas"}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if r := remember(t, s, "Atlas", "AGENT", "found it", "", "2026-12-01"); r.Created || r.Entity.Slug != "x/atlas" || r.Entity.Type != "agent" {
		t.Fatalf("a loaded mixed-case type was missed: %+v", r)
	}
	if err := s.Load(ctx, nil, []LoadFact{{ID: "b1", Entity: "x/atlas", Date: "soon", Text: "x"}}, nil); err == nil {
		t.Fatal("a loaded bad date was kept")
	}
}

// pausedEmbedder holds each request until its context ends, counting the
// requests in flight and the ones that started after their context ended.
type pausedEmbedder struct {
	inFlight, late atomic.Int64
	entered        chan struct{}
}

func (e *pausedEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if ctx.Err() != nil {
		e.late.Add(1)
	}
	e.inFlight.Add(1)
	defer e.inFlight.Add(-1)
	select {
	case e.entered <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// A recall's meaning request has returned by the time Recall does, on
// every way out: the deadline, and an early exit (the keyword arm
// failing); none starts after its context ended.
func TestRecallJoinsItsEmbedRequest(t *testing.T) {
	s := openTest(t)
	remember(t, s, "Casa Lux", "project", "Deadline March 20.", "deadline", "2026-12-10")
	e := &pausedEmbedder{entered: make(chan struct{}, 1)}
	s.SetEmbedder(e)
	time.Sleep(50 * time.Millisecond) // let the background fact embed give up
	if _, err := s.Recall(context.Background(), "Casa Lux deadline", 5, false); err != nil {
		t.Fatal(err)
	}
	if n := e.inFlight.Load(); n != 0 {
		t.Fatalf("%d meaning requests outlived the recall", n)
	}
	// An early exit: the keyword arm fails (the database is closed) while
	// the meaning request may be in flight.
	s2 := openTest(t)
	remember(t, s2, "Casa Lux", "project", "Deadline March 20.", "deadline", "2026-12-10")
	e2 := &pausedEmbedder{entered: make(chan struct{}, 1)}
	s2.SetEmbedder(e2)
	time.Sleep(50 * time.Millisecond)
	s2.db.Close() // the keyword arm fails at once, the meaning request launched
	if _, err := s2.Recall(context.Background(), "Casa Lux deadline", 5, false); err == nil {
		t.Fatal("the keyword arm did not fail: the early exit was not exercised")
	}
	if n := e2.inFlight.Load(); n != 0 {
		t.Fatalf("%d meaning requests outlived an early exit", n)
	}
	if e.late.Load()+e2.late.Load() != 0 {
		t.Fatal("a meaning request started after its context ended")
	}
}
