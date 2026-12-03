package httpapi

import (
	"context"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
	"github.com/martoast/papaya/internal/threads/memstore"
)

// The rule the dispatch gate applies to a row's stored authorisation
// (rowAuthority; reviews/chat-wire-e151221.md finding 1), case by case, at a
// fixed hub clock and policy version.
func TestRowAuthority(t *testing.T) {
	ctx := context.Background()
	mem := memstore.New()
	cur, err := mem.BumpPolicyVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const now = int64(1_800_000_000_000)
	c := NewChat(ChatOptions{Store: mem, Now: func() time.Time { return time.UnixMilli(now) }})
	defer c.Close()

	person := threads.DispatchInfo{Kind: "respond", Authority: store.AuthorityPerson, Policy: cur, Login: "robin", Node: "n1", NotAfter: now}
	with := func(f func(*threads.DispatchInfo)) threads.DispatchInfo {
		d := person
		f(&d)
		return d
	}
	for _, tc := range []struct {
		what string
		d    threads.DispatchInfo
		want bool
	}{
		{"a person row under the current version, its deadline now", person, true},
		{"a person row decided under an older version (a session ended, a device removed)", with(func(d *threads.DispatchInfo) { d.Policy = cur - 1 }), false},
		{"a person row whose session deadline passed by the clock", with(func(d *threads.DispatchInfo) { d.NotAfter = now - 1 }), false},
		{"a person row without a deadline", with(func(d *threads.DispatchInfo) { d.NotAfter = 0 }), false},
		{"a person row without a version", with(func(d *threads.DispatchInfo) { d.Policy = 0 }), false},
		{"a row with no recorded authority (stored before the columns)", with(func(d *threads.DispatchInfo) { d.Authority = store.AuthorityUnknown }), false},
		{"a row with an authority the gate does not know", with(func(d *threads.DispatchInfo) { d.Authority = "admin" }), false},
		{"a caller's row without authority, current version", threads.DispatchInfo{Kind: "turn", Authority: store.AuthorityNone, Policy: cur, Login: "robin"}, true},
		{"a caller's row without authority, older version", threads.DispatchInfo{Kind: "turn", Authority: store.AuthorityNone, Policy: cur - 1, Login: "robin"}, false},
		{"the manager's own line", threads.DispatchInfo{Kind: "init", Authority: store.AuthorityNone}, true},
	} {
		if got := c.rowAuthority(ctx, tc.d); got != tc.want {
			t.Errorf("%s: admitted %v, want %v", tc.what, got, tc.want)
		}
	}
}

// A hub that starts raises the policy version (StartPolicyEpoch): the
// person sessions of the previous process ended with it, so an
// authority-bearing row it left pending in the outbox is refused at its
// dequeue, while a row of the manager's own still passes.
func TestStartPolicyEpochRefusesRowsFromBeforeTheStart(t *testing.T) {
	ctx := context.Background()
	mem := memstore.New()
	before, err := mem.PolicyVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const now = int64(1_800_000_000_000)
	c := NewChat(ChatOptions{Store: mem, Now: func() time.Time { return time.UnixMilli(now) }})
	defer c.Close()
	left := threads.DispatchInfo{Kind: "respond", Authority: store.AuthorityPerson, Policy: before, Login: "robin", Node: "n1", NotAfter: now + 1000}
	if !c.rowAuthority(ctx, left) {
		t.Fatal("the row was refused before the start")
	}
	if err := c.StartPolicyEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := mem.PolicyVersion(ctx)
	if err != nil || after <= before {
		t.Fatalf("the version after the start: %d (before %d), %v", after, before, err)
	}
	if c.rowAuthority(ctx, left) {
		t.Fatal("a row decided by a session of the previous process was admitted")
	}
	if !c.rowAuthority(ctx, threads.DispatchInfo{Kind: "init", Authority: store.AuthorityNone}) {
		t.Fatal("the manager's own line was refused")
	}
}
