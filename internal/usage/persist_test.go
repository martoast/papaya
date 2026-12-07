package usage

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// A restart keeps the bars and the poller's state: an account read less
// than an interval ago is not read again at start-up, a backoff and a
// refusal's pause go on, and the file is private.
func TestPersistAcrossARestart(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Authorization") == "Bearer busy" {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"five_hour":{"utilization":22,"resets_at":null},"seven_day":{"utilization":13,"resets_at":null}}`))
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "usage.json")
	now := time.Unix(1_800_000_000, 0)
	accounts := func() []Account {
		return []Account{
			{Key: "hub:ok", Driver: DriverClaude, Token: func() (string, string, error) { return "good", "", nil }},
			{Key: "hub:busy", Driver: DriverClaude, Token: func() (string, string, error) { return "busy", "", nil }},
		}
	}
	start := func() (*Store, *Poller, *Persist) {
		s := NewStore(nil)
		p := &Poller{Store: s, ClaudeURL: srv.URL, Now: func() time.Time { return now }, Accounts: accounts}
		pp := &Persist{Path: path, Store: s, Poller: p}
		if err := pp.Load(); err != nil {
			t.Fatal(err)
		}
		return s, p, pp
	}

	_, p, pp := start()
	p.Poll(context.Background(), false)
	if hits.Load() != 2 {
		t.Fatalf("hits %d", hits.Load())
	}
	if err := pp.Save(); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file %v %v", fi, err)
	}

	// The restart, 5 minutes later.
	now = now.Add(5 * time.Minute)
	s, p, _ := start()
	if l, ok := s.Get("hub:ok"); !ok || len(l.Windows) != 2 {
		t.Fatalf("the bars were lost: %+v", l)
	}
	p.Poll(context.Background(), false)
	if hits.Load() != 2 {
		t.Fatalf("read again at start-up: %d", hits.Load())
	}
	// The interval passes: hub:ok is read; hub:busy still waits out its
	// backoff (10 min from the first 429, already passed: asked again).
	now = now.Add(DefaultEvery)
	p.Poll(context.Background(), false)
	if hits.Load() != 4 {
		t.Fatalf("after the interval: %d", hits.Load())
	}
	// The doubled backoff of hub:busy (20 min) survives another restart.
	_ = (&Persist{Path: path, Store: s, Poller: p}).Save()
	now = now.Add(time.Minute)
	_, p, _ = start()
	now = now.Add(DefaultEvery)
	p.Poll(context.Background(), false)
	if hits.Load() != 5 {
		t.Fatalf("the backoff was not kept: %d", hits.Load())
	}
}

func TestPersistWithoutAFile(t *testing.T) {
	pp := &Persist{Path: filepath.Join(t.TempDir(), "none.json"), Store: NewStore(nil)}
	if err := pp.Load(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pp.Path, []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := pp.Load(); err != nil || len(pp.Store.All()) != 0 {
		t.Fatal("garbage was read")
	}
}
