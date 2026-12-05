package vault

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type clock struct{ ms atomic.Int64 }

func (c *clock) now() int64 { return c.ms.Load() }

func open(t *testing.T, dir string, c *clock, ev *[]Event) *Vault {
	t.Helper()
	var mu sync.Mutex
	dir = filepath.Join(dir, "vault")
	v, err := Open(dir, Options{Now: c.now, Audit: func(e Event) {
		mu.Lock()
		defer mu.Unlock()
		if ev != nil {
			*ev = append(*ev, e)
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { v.Close() })
	return v
}

func sub(t *testing.T, v *Vault) Info {
	t.Helper()
	in, err := v.Enroll("alex", NewAccount{Driver: "codex", Kind: KindSubscription, Label: "ChatGPT", RefreshToken: "R0", AccessToken: "A0", AccountID: "acc", ExpiresAt: 1000, OnlyGranted: true})
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func rotateTo(n *atomic.Int64) Refresher {
	return func(_ context.Context, st Stored) (Rotation, error) {
		old := st.RefreshToken
		i := n.Add(1)
		return Rotation{Outcome: Rotated, RefreshToken: fmt.Sprintf("R%d(after %s)", i, old), AccessToken: fmt.Sprintf("A%d", i), ExpiresAt: 1_000_000}, nil
	}
}

func TestGrantsAndHolders(t *testing.T) {
	c := &clock{}
	var ev []Event
	v := open(t, t.TempDir(), c, &ev)
	a := sub(t, v)
	h := Holder{Account: a.ID, Machine: "mini", Thread: "t1", Proc: "p1"}
	ctx := context.Background()

	// Granted to no machine: usable nowhere.
	if _, err := v.Issue(ctx, h, 0, nil); !errors.Is(err, ErrNotGranted) {
		t.Fatalf("ungranted: %v", err)
	}
	if _, err := v.SetGrant("alex", a.ID, "mini", true); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Issue(ctx, Holder{Account: a.ID, Machine: "omarchy", Thread: "t1", Proc: "p1"}, 0, nil); !errors.Is(err, ErrNotGranted) {
		t.Fatalf("another machine: %v", err)
	}
	if _, err := v.Issue(ctx, Holder{Account: "acct_nope", Machine: "mini", Thread: "t", Proc: "p"}, 0, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown account: %v", err)
	}
	cred, err := v.Issue(ctx, h, 0, nil)
	if err != nil || cred.AccessToken != "A0" || cred.AccountID != "acc" {
		t.Fatalf("issue: %+v %v", cred.AccessToken, err)
	}
	// Only the process it was issued to may ask again.
	for _, other := range []Holder{
		{Account: a.ID, Machine: "mini", Thread: "t1", Proc: "p2"},
		{Account: a.ID, Machine: "mini", Thread: "t2", Proc: "p1"},
		{Account: a.ID, Machine: "omarchy", Thread: "t1", Proc: "p1"},
	} {
		if _, err := v.Refresh(ctx, other, 0, nil); !errors.Is(err, ErrNotIssued) {
			t.Errorf("refresh for %+v: %v", other, err)
		}
	}
	if _, err := v.Refresh(ctx, h, 0, nil); err != nil {
		t.Fatal(err)
	}
	// Taking the grant away names the holder and ends its refreshes.
	held, err := v.SetGrant("alex", a.ID, "mini", false)
	if err != nil || len(held) != 1 || held[0] != h {
		t.Fatalf("revoke: %v %v", held, err)
	}
	if _, err := v.Refresh(ctx, h, 0, nil); !errors.Is(err, ErrNotIssued) {
		t.Fatalf("after revoke: %v", err)
	}
	// A released process is forgotten.
	v.SetGrant("alex", a.ID, "mini", true)
	v.Issue(ctx, h, 0, nil)
	v.Release(h)
	if _, err := v.Refresh(ctx, h, 0, nil); !errors.Is(err, ErrNotIssued) {
		t.Fatalf("after release: %v", err)
	}
	// Removal names the holders and the account is gone.
	v.Issue(ctx, h, 0, nil)
	if held, err := v.Remove("alex", a.ID); err != nil || len(held) != 1 {
		t.Fatalf("remove: %v %v", held, err)
	}
	if _, err := v.Issue(ctx, h, 0, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after remove: %v", err)
	}
	// The audit never holds secret material.
	for _, e := range ev {
		if s := fmt.Sprintf("%+v", e); strings.Contains(s, "R0") || strings.Contains(s, "A0") {
			t.Fatalf("audit holds a secret: %s", s)
		}
	}
	if len(ev) < 8 {
		t.Fatalf("audit has %d events", len(ev))
	}
}

func TestCredentialDoesNotLeak(t *testing.T) {
	c := Credential{APIKey: "sk-secret", AccessToken: "tok-secret"}
	if _, err := json.Marshal(c); err == nil {
		t.Error("a credential marshalled")
	}
	if _, err := json.Marshal(struct{ C *Credential }{&c}); err == nil {
		t.Error("a credential marshalled inside a struct")
	}
	for _, f := range []string{"%v", "%+v", "%#v", "%s"} {
		if s := fmt.Sprintf(f, c); strings.Contains(s, "sk-") || strings.Contains(s, "tok-") {
			t.Errorf("%s prints %q", f, s)
		}
	}
	v := open(t, t.TempDir(), &clock{}, nil)
	a := sub(t, v)
	if b, _ := json.Marshal(v.List()); strings.Contains(string(b), "R0") || strings.Contains(string(b), "A0") {
		t.Errorf("the list holds a secret: %s", b)
	}
	_ = a
}

func TestFileIsPrivateAndPersists(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "vault")
	c := &clock{}
	v := open(t, base, c, nil)
	a := sub(t, v)
	v.SetGrant("alex", a.ID, "mini", true)
	for _, p := range []string{dir, filepath.Join(dir, "accounts.json")} {
		st, err := os.Stat(p)
		if err != nil || st.Mode().Perm()&0o077 != 0 {
			t.Fatalf("%s: %v %v", p, st.Mode(), err)
		}
	}
	v.Close()
	v2 := open(t, base, c, nil)
	if l := v2.For("codex", "mini"); len(l) != 1 || l[0].ID != a.ID {
		t.Fatalf("after reopen: %+v", l)
	}
	if l := v2.For("codex", "omarchy"); len(l) != 0 {
		t.Fatalf("another machine sees it: %+v", l)
	}
	// What a process holds is not kept across a hub restart.
	if _, err := v2.Refresh(context.Background(), Holder{Account: a.ID, Machine: "mini", Thread: "t", Proc: "p"}, 0, nil); !errors.Is(err, ErrNotIssued) {
		t.Fatalf("holder survived a restart: %v", err)
	}
	// A file others can read is refused.
	v2.Close()
	os.Chmod(filepath.Join(dir, "accounts.json"), 0o644)
	if _, err := Open(dir, Options{Now: c.now}); !errors.Is(err, ErrUnsafeFile) {
		t.Fatalf("a readable file was opened: %v", err)
	}
	os.Chmod(filepath.Join(dir, "accounts.json"), 0o600)
	os.Chmod(dir, 0o755)
	if _, err := Open(dir, Options{Now: c.now}); !errors.Is(err, ErrUnsafeFile) {
		t.Fatalf("a readable directory was opened: %v", err)
	}
}

func TestRefreshOneWriter(t *testing.T) {
	dir := t.TempDir()
	c := &clock{}
	c.ms.Store(999) // A0 expires at 1000
	v := open(t, dir, c, nil)
	a := sub(t, v)
	v.SetGrant("alex", a.ID, "mini", true)
	ctx := context.Background()
	var calls atomic.Int64
	var hs []Holder
	for i := 0; i < 20; i++ {
		hs = append(hs, Holder{Account: a.ID, Machine: "mini", Thread: "t", Proc: fmt.Sprint("p", i)})
	}
	var wg sync.WaitGroup
	got := make([]string, len(hs))
	for i, h := range hs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cr, err := v.Issue(ctx, h, 60_000, rotateTo(&calls))
			if err != nil {
				t.Error(err)
			}
			got[i] = cr.AccessToken
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("the provider was asked %d times", calls.Load())
	}
	for _, g := range got {
		if g != "A1" {
			t.Fatalf("tokens: %v", got)
		}
	}
	// A process cannot make the hub rotate while the token is good.
	if cr, err := v.Refresh(ctx, hs[0], 60_000, rotateTo(&calls)); err != nil || cr.AccessToken != "A1" || calls.Load() != 1 {
		t.Fatalf("rotated at will: %v %v %d", cr.AccessToken, err, calls.Load())
	}
	// The rotated refresh token is the one on disk, and the next rotation uses it.
	data, _ := os.ReadFile(filepath.Join(dir, "vault", "accounts.json"))
	if !strings.Contains(string(data), "R1(after R0)") {
		t.Fatalf("the file does not hold the new refresh token")
	}
	c.ms.Store(999_999)
	var seen string
	cr, err := v.Refresh(ctx, hs[0], 60_000, func(_ context.Context, st Stored) (Rotation, error) {
		seen = st.RefreshToken
		return Rotation{Outcome: Rotated, RefreshToken: "R2", AccessToken: "A2", ExpiresAt: 9_000_000}, nil
	})
	if err != nil || cr.AccessToken != "A2" || seen != "R1(after R0)" {
		t.Fatalf("second rotation: %v %v %q", cr.AccessToken, err, seen)
	}
}

func TestRefreshFailsClosed(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T) (*Vault, Holder, string, *clock) {
		dir := t.TempDir()
		c := &clock{}
		v := open(t, dir, c, nil)
		a := sub(t, v)
		v.SetGrant("alex", a.ID, "mini", true)
		h := Holder{Account: a.ID, Machine: "mini", Thread: "t", Proc: "p"}
		if _, err := v.Issue(ctx, h, 0, nil); err != nil {
			t.Fatal(err)
		}
		c.ms.Store(5000) // A0 is stale now
		return v, h, dir, c
	}
	t.Run("no connection keeps the sign-in", func(t *testing.T) {
		v, h, _, _ := setup(t)
		_, err := v.Refresh(ctx, h, 0, func(context.Context, Stored) (Rotation, error) {
			return Rotation{Outcome: NotRotated}, errors.New("dial: no route")
		})
		if err == nil || errors.Is(err, ErrNeedsSignIn) {
			t.Fatalf("err %v", err)
		}
		if st := v.List()[0].State; st != StateOK {
			t.Fatalf("state %s", st)
		}
	})
	for name, rot := range map[string]Rotation{"rejected": {Outcome: Rejected}, "unknown": {Outcome: Unknown}, "no token": {Outcome: Rotated}} {
		t.Run(name, func(t *testing.T) {
			v, h, _, _ := setup(t)
			if _, err := v.Refresh(ctx, h, 0, func(context.Context, Stored) (Rotation, error) { return rot, errors.New("x") }); !errors.Is(err, ErrNeedsSignIn) {
				t.Fatalf("err %v", err)
			}
			if _, err := v.Issue(ctx, Holder{Account: h.Account, Machine: "mini", Thread: "t", Proc: "p9"}, 0, nil); !errors.Is(err, ErrNeedsSignIn) {
				t.Fatalf("issued after a failed rotation: %v", err)
			}
		})
	}
	t.Run("the hub stops while the provider is asked", func(t *testing.T) {
		v, h, dir, c := setup(t)
		reached := make(chan struct{})
		go v.Refresh(ctx, h, 0, func(ctx context.Context, _ Stored) (Rotation, error) {
			close(reached)
			select {} // never answers: the hub is killed here
		})
		<-reached
		v.Close()                  // the hub is gone
		v2 := open(t, dir, c, nil) // the next hub
		if st := v2.List()[0].State; st != StateNeedsSignIn {
			t.Fatalf("state after the crash: %s", st)
		}
		if _, err := v2.Issue(ctx, h, 0, nil); !errors.Is(err, ErrNeedsSignIn) {
			t.Fatalf("issued the old sign-in after a crash mid-rotation: %v", err)
		}
	})
	t.Run("the grant is taken away while the provider is asked", func(t *testing.T) {
		v, h, _, _ := setup(t)
		_, err := v.Refresh(ctx, h, 0, func(context.Context, Stored) (Rotation, error) {
			v.mu.Lock() // what SetGrant(false) does, without its lock order
			r := v.recs[h.Account]
			r.Machines = nil
			delete(v.issued, h)
			v.mu.Unlock()
			return Rotation{Outcome: Rotated, RefreshToken: "R1", AccessToken: "A1", ExpiresAt: 9_000_000}, nil
		})
		if !errors.Is(err, ErrNotGranted) {
			t.Fatalf("a token was handed out after the grant went: %v", err)
		}
	})
}

func TestAPIKeyAndEnrollRules(t *testing.T) {
	v := open(t, t.TempDir(), &clock{}, nil)
	for _, bad := range []NewAccount{
		{Driver: "codex", Kind: KindAPIKey, Label: "x"},
		{Driver: "codex", Kind: KindSubscription, Label: "x", APIKey: "k"},
		{Driver: "codex", Kind: KindAPIKey, Label: "x", APIKey: "k", RefreshToken: "r"},
		{Kind: KindAPIKey, Label: "x", APIKey: "k"},
		{Driver: "codex", Kind: "other", Label: "x", APIKey: "k"},
	} {
		if _, err := v.Enroll("alex", bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v enrolled: %v", bad.Kind, err)
		}
	}
	a, err := v.Enroll("alex", NewAccount{Driver: "codex", Kind: KindAPIKey, Label: "key", APIKey: "sk-1", OnlyGranted: true})
	if err != nil {
		t.Fatal(err)
	}
	v.SetGrant("alex", a.ID, "hp", true)
	cr, err := v.Issue(context.Background(), Holder{Account: a.ID, Machine: "hp", Thread: "t", Proc: "p"}, 60_000, nil)
	if err != nil || cr.APIKey != "sk-1" {
		t.Fatalf("api key: %v", err)
	}
}

func TestOneBrokerAndNoSymlinks(t *testing.T) {
	base := t.TempDir()
	c := &clock{}
	v := open(t, base, c, nil)
	sub(t, v)
	dir := filepath.Join(base, "vault")
	if _, err := Open(dir, Options{Now: c.now}); !errors.Is(err, ErrInUse) {
		t.Fatalf("a second broker opened the vault: %v", err)
	}
	v.Close()
	// The accounts file as a symlink is refused, wherever it points.
	real := filepath.Join(base, "elsewhere.json")
	os.Rename(filepath.Join(dir, "accounts.json"), real)
	os.Symlink(real, filepath.Join(dir, "accounts.json"))
	if _, err := Open(dir, Options{Now: c.now}); !errors.Is(err, ErrUnsafeFile) {
		t.Fatalf("a symlinked accounts file was read: %v", err)
	}
	// So is a symlinked directory.
	link := filepath.Join(base, "link")
	os.Remove(filepath.Join(dir, "accounts.json"))
	os.Symlink(dir, link)
	if _, err := Open(link, Options{Now: c.now}); !errors.Is(err, ErrUnsafeFile) {
		t.Fatalf("a symlinked directory was opened: %v", err)
	}
}

// A new account is for every machine of the team; switching a machine off
// keeps it out (and stops its holders), switching it on lets it back.
func TestNewAccountIsForEveryMachine(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "vault")
	v, err := Open(dir, Options{Now: func() int64 { return 1000 }})
	if err != nil {
		t.Fatal(err)
	}
	in, err := v.Enroll("alex", NewAccount{Driver: "codex", Kind: KindAPIKey, Label: "team", APIKey: "sk-test"})
	if err != nil {
		t.Fatal(err)
	}
	if !in.AllMachines || !in.Allowed("hp") || !in.Allowed("any-new-machine") {
		t.Fatalf("new account: %+v", in)
	}
	ctx := context.Background()
	h := Holder{Account: in.ID, Machine: "mini", Thread: "t1", Proc: "p1"}
	if _, err := v.Issue(ctx, h, 0, nil); err != nil {
		t.Fatalf("issue on a team machine: %v", err)
	}
	held, err := v.SetGrant("alex", in.ID, "mini", false)
	if err != nil || len(held) != 1 || held[0] != h {
		t.Fatalf("switching mini off: %v %v", held, err)
	}
	if _, err := v.Issue(ctx, h, 0, nil); !errors.Is(err, ErrNotGranted) {
		t.Fatalf("issue on an excluded machine: %v", err)
	}
	if got := v.For("codex", "mini"); len(got) != 0 {
		t.Fatalf("For on an excluded machine: %v", got)
	}
	if got := v.For("codex", "hp"); len(got) != 1 {
		t.Fatalf("For on another machine: %v", got)
	}
	if _, err := v.SetGrant("alex", in.ID, "mini", true); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Issue(ctx, h, 0, nil); err != nil {
		t.Fatalf("issue after switching back on: %v", err)
	}
	// It survives a reopen.
	v.Close()
	v2, err := Open(dir, Options{Now: func() int64 { return 1000 }})
	if err != nil {
		t.Fatal(err)
	}
	defer v2.Close()
	if got := v2.List(); len(got) != 1 || !got[0].AllMachines || len(got[0].Excluded) != 0 {
		t.Fatalf("after reopen: %+v", got)
	}
}
